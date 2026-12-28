package app

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/notifications"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/push"
	"github.com/noah-isme/backend-toko/internal/queue"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

// Delivery brings domain events to webhook endpoints and customers. The API dispatches
// an event after its change; the worker sends what is queued, and its outbox relay
// dispatches again what failed. So both use the same handlers.
type Delivery struct {
	Bus           *events.Bus
	Tasks         queue.Enqueuer
	NotifyStore   notify.Store
	Webhooks      *notify.Dispatcher
	Email         notify.EmailNotifier
	Notifications *notifications.Service
	Push          *push.Service
}

// NewDelivery wires the event bus and everything behind it.
func NewDelivery(cfg *config.Config, queries *dbgen.Queries, redisClient *redis.Client, logger zerolog.Logger) *Delivery {
	d := &Delivery{
		Tasks:         queue.Enqueuer{R: redisClient, Prefix: cfg.QueueRedisPrefix, DedupTTL: cfg.IdempotencyTTL, MaxAttempts: cfg.QueueMaxAttempts},
		NotifyStore:   notify.NewStore(queries),
		Notifications: &notifications.Service{Q: queries},
	}
	d.Webhooks = &notify.Dispatcher{
		Store: d.NotifyStore,
		HTTP: &resilience.HTTPClient{
			Client:      notify.HttpClient(cfg.WebhookRequestTimeout, cfg.WebhookAllowInsecureTLS, cfg.WebhookAllowPrivateTargets),
			BaseBackoff: cfg.RetryBase,
			MaxAttempts: cfg.RetryMaxAttempts,
			Jitter:      cfg.RetryJitterPercent,
			Timeout:     cfg.OutboundTimeout,
			Target:      "webhook-delivery",
			Logger:      &logger,
		},
		NewBreaker: func() *resilience.Breaker {
			return resilience.NewBreaker(cfg.CircuitWebhookMinReq, cfg.CircuitWebhookFailureRate, cfg.CircuitWebhookOpenFor)
		},
		Queue:              d.Tasks,
		BackoffBaseSec:     cfg.WebhookBackoffBaseSec,
		DefaultMaxAttempts: cfg.WebhookDefaultMaxAttempts,
		Enabled:            cfg.WebhookDeliveryEnabled,
		Replay:             notify.RedisReplayProtector{Client: redisClient},
		ReplayTTL:          cfg.WebhookReplayTTL,
		Logger:             &logger,
	}

	// Email and push tasks are keyed by event id and dispatched again by the outbox
	// relay for up to OutboxRelayMaxAge, so their dedup key must outlive a queued or
	// retrying task for that long; with IdempotencyTTL (10 min) a backlogged worker
	// would let a second dispatch queue a second copy.
	messages := d.Tasks
	messages.DedupTTL = cfg.OutboxRelayMaxAge
	// The worker sends the mail; the notifier only queues an opaque {eventId, topic}
	// task (notify.EmailWorker).
	d.Email = notify.EmailNotifier{
		Queue:        &notify.EmailQueue{Queue: messages, MaxAttempts: cfg.QueueMaxAttempts},
		Enabled:      cfg.NotifyEmailEnabled,
		From:         cfg.NotifyEmailFrom,
		TopicToggles: emailTopics(cfg),
	}
	// Web push needs both VAPID keys. Without them its routes answer 503
	// PUSH_DISABLED and nothing is queued.
	var sender push.Sender
	if cfg.PushEnabled() {
		sender = push.NewWebPushSender(cfg.PushVAPIDPublicKey, cfg.PushVAPIDPrivateKey, cfg.PushVAPIDSubject,
			int(cfg.PushTTL.Seconds()), common.NewOutboundHTTPClient(cfg.OutboundTimeout, false))
	} else {
		logger.Warn().Msg("PUSH_VAPID_PUBLIC_KEY/PUSH_VAPID_PRIVATE_KEY not set: web push disabled")
	}
	d.Push = &push.Service{
		Q:                queries,
		Sender:           sender,
		PublicKey:        cfg.PushVAPIDPublicKey,
		AllowedHosts:     cfg.PushEndpointAllowedHosts,
		MaxSubscriptions: int32(cfg.PushMaxSubscriptionsPerUser),
	}
	d.Bus = &events.Bus{Store: queries, Scheduler: d.Webhooks, Notifiers: []events.Notifier{
		d.Email,
		&notifications.Notifier{Svc: d.Notifications, Orders: queries, OnError: func(err error) {
			logger.Warn().Err(err).Msg("in-app notification skipped")
		}},
		&push.Notifier{Enqueue: &push.Enqueuer{Queue: messages, MaxAttempts: cfg.QueueMaxAttempts}, Enabled: cfg.PushEnabled()},
	}}
	return d
}

// emailTopics are the events a customer gets a mail for.
func emailTopics(cfg *config.Config) map[string]bool {
	return notify.MergeShipmentToggles(cfg.NotifyEmailTopics, cfg.NotifyOnShipped, cfg.NotifyOnOutForDelivery, cfg.NotifyOnDelivered)
}

// EmailWorker writes and sends the queued mail. home is the operator's own store.
func (d *Delivery) EmailWorker(cfg *config.Config, queries *dbgen.Queries, home pgtype.UUID, logger zerolog.Logger) *notify.EmailWorker {
	return &notify.EmailWorker{
		Events:       queries,
		Content:      notify.EmailContent{Q: queries, BaseURL: cfg.PublicBaseURL, Home: home},
		Mail:         notify.NewMailer(cfg, logger),
		Enabled:      cfg.NotifyEmailEnabled,
		TopicToggles: d.Email.TopicToggles,
		RelayHost:    cfg.SMTPHost,
		MayMail:      mayMail(queries, d.Tasks.R),
		Logger:       &logger,
	}
}

// mayMail limits the mail about orders and alerts to addresses that nobody has confirmed, all
// together: with many accounts somebody could have it sent to strangers, and the mail
// provider would block the shop. Alerts have a limit of their own, since anybody can cause
// many of them.
func mayMail(queries *dbgen.Queries, client *redis.Client) func(context.Context, string, string) (notify.Verdict, func(), error) {
	limiter := ratelimit.Limiter{Client: client, Prefix: env("RATE_LIMIT_REDIS_PREFIX", "rl:")}
	window := time.Duration(envInt("RATE_LIMIT_UNCONFIRMED_MAIL_WINDOW_SEC", 3600)) * time.Second
	orders, alerts := envInt("RATE_LIMIT_UNCONFIRMED_MAIL_MAX", 1000), envInt("RATE_LIMIT_UNCONFIRMED_ALERT_MAIL_MAX", 300)
	disguised := inboxes{limiter: limiter, perDay: envInt("RATE_LIMIT_INBOX_MAX", 20)}
	return func(ctx context.Context, topic, to string) (notify.Verdict, func(), error) {
		confirmed, err := queries.IsAddressConfirmed(ctx, to)
		if err != nil || confirmed {
			return notify.MailNow, func() {}, err
		}
		key, most := "unconfirmed-mail", orders
		if topic == events.TopicAlertBackInStock || topic == events.TopicAlertPriceDrop {
			key, most = "unconfirmed-alert-mail", alerts
		}
		// Counted after it was sent: one that is tried again counts once. Without Redis
		// nothing is limited.
		if n, err := limiter.Count(ctx, key, window); err == nil && most > 0 && n >= int64(most) {
			return notify.MailLater, nil, nil
		}
		if disguised.full(ctx, "event", to) {
			return notify.MailNever, nil, nil
		}
		return notify.MailNow, func() {
			_, _, _, _ = limiter.Allow(ctx, key, window, most)
			disguised.count(ctx, "event", to)
		}, nil
	}
}
