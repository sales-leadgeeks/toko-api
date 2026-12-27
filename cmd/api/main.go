package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/extra/redisotel/v9"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/admin"
	"github.com/noah-isme/backend-toko/internal/alerts"
	"github.com/noah-isme/backend-toko/internal/analytics"
	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/auth"
	"github.com/noah-isme/backend-toko/internal/bundles"
	"github.com/noah-isme/backend-toko/internal/campaign"
	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/checkout"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/experiments"
	"github.com/noah-isme/backend-toko/internal/favorites"
	"github.com/noah-isme/backend-toko/internal/features"
	"github.com/noah-isme/backend-toko/internal/health"
	"github.com/noah-isme/backend-toko/internal/httpserver"
	"github.com/noah-isme/backend-toko/internal/invoice"
	"github.com/noah-isme/backend-toko/internal/lock"
	"github.com/noah-isme/backend-toko/internal/loyalty"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/newsletter"
	"github.com/noah-isme/backend-toko/internal/notifications"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/order"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/platform"
	"github.com/noah-isme/backend-toko/internal/privacy"
	"github.com/noah-isme/backend-toko/internal/push"
	"github.com/noah-isme/backend-toko/internal/qa"
	"github.com/noah-isme/backend-toko/internal/queue"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/recommendations"
	"github.com/noah-isme/backend-toko/internal/redisclient"
	"github.com/noah-isme/backend-toko/internal/resilience"
	"github.com/noah-isme/backend-toko/internal/reviews"
	"github.com/noah-isme/backend-toko/internal/search"
	"github.com/noah-isme/backend-toko/internal/security"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/storefront"
	"github.com/noah-isme/backend-toko/internal/stream"
	"github.com/noah-isme/backend-toko/internal/support"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/user"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		panic(err)
	}
	if err := cfg.ValidateAPI(); err != nil {
		panic(err)
	}

	logFormat := envOrDefault("OBS_LOG_FORMAT", "json")
	logLevel := envOrDefault("OBS_LOG_LEVEL", "info")
	logger := obs.NewLogger(logFormat, logLevel).With().Str("env", cfg.AppEnv).Logger()
	// Fallback for zerolog.Ctx outside HTTP requests (background jobs, startup).
	zerolog.DefaultContextLogger = &logger
	if strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "development") && cfg.ShippingProvider == "rajaongkir-mock" {
		logger.Warn().Msg("shipping provider is using deterministic mock rates in development")
	}
	if cfg.ShippingWebhookSecret == "" {
		// Logged in development too: APP_ENV defaults to development, so a
		// deploy that forgets APP_ENV would otherwise accept unauthenticated
		// courier calls silently.
		logger.Warn().Msg("SHIPPING_WEBHOOK_SECRET is not set: courier webhooks are rejected outside development")
	}

	metricsNamespace := envOrDefault("OBS_METRICS_NAMESPACE", "toko")
	metricsEnabled := envBool("OBS_ENABLE_PROMETHEUS", true)
	obs.MustRegisterDomainMetrics(metricsNamespace, nil)

	tracingEnabled := envBool("OBS_ENABLE_TRACING", true)
	if tracingEnabled {
		sampling := envFloat("OBS_TRACING_SAMPLING_RATIO", 1.0)
		shutdown, err := obs.InitTracer(context.Background(), obs.TracingConfig{
			ServiceName:   "toko-api",
			Endpoint:      envOrDefault("OBS_OTLP_ENDPOINT", ""),
			Exporter:      envOrDefault("OBS_TRACING_EXPORTER", "otlp"),
			SamplingRatio: sampling,
			Environment:   cfg.AppEnv,
		})
		if err != nil {
			logger.Error().Err(err).Msg("initialise tracing")
			tracingEnabled = false
		} else {
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := shutdown(ctx); err != nil {
					logger.Error().Err(err).Msg("shutdown tracer")
				}
			}()
		}
	}

	mailer := notify.NewMailer(cfg, logger)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		logger.Fatal().Err(err).Msg("parse database config")
	}
	poolConfig.ConnConfig.Tracer = obs.PGXTracer{}
	if poolConfig.ConnConfig.RuntimeParams == nil {
		poolConfig.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolConfig.ConnConfig.RuntimeParams["application_name"] = "toko-api"
	if cfg.DBStatementCacheCapacity >= 0 {
		poolConfig.ConnConfig.StatementCacheCapacity = cfg.DBStatementCacheCapacity
	}
	if cfg.DBMaxOpenConns > 0 {
		poolConfig.MaxConns = int32(cfg.DBMaxOpenConns)
	}
	if cfg.DBMaxIdleConns > 0 {
		idle := cfg.DBMaxIdleConns
		if cfg.DBMaxOpenConns > 0 && idle > cfg.DBMaxOpenConns {
			idle = cfg.DBMaxOpenConns
		}
		poolConfig.MinConns = int32(idle)
		poolConfig.MinIdleConns = int32(idle)
	}
	if cfg.DBConnMaxLifetime > 0 {
		poolConfig.MaxConnLifetime = cfg.DBConnMaxLifetime
		idle := cfg.DBConnMaxLifetime / 2
		if idle <= 0 {
			idle = cfg.DBConnMaxLifetime
		}
		poolConfig.MaxConnIdleTime = idle
	}
	if poolConfig.HealthCheckPeriod <= 0 {
		poolConfig.HealthCheckPeriod = time.Minute
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		logger.Fatal().Err(err).Msg("connect database")
	}
	defer func() {
		if !httpserver.CloseWithin(5*time.Second, pool.Close) {
			logger.Warn().Msg("database connections still in use at exit")
		}
	}()

	if err := pool.Ping(ctx); err != nil {
		logger.Fatal().Err(err).Msg("ping database")
	}

	if metricsEnabled {
		obs.RegisterDBPool(metricsNamespace, pool)
	}

	redisclient.LogTo(logger)
	redisClient, err := redisclient.New(cfg.RedisURL, redisclient.NewBreaker().WithLogger(logger))
	if err != nil {
		logger.Fatal().Err(err).Msg("parse redis url")
	}
	if err := redisotel.InstrumentTracing(redisClient); err != nil {
		logger.Error().Err(err).Msg("instrument redis tracing")
	}
	if metricsEnabled {
		if err := redisotel.InstrumentMetrics(redisClient); err != nil {
			logger.Error().Err(err).Msg("instrument redis metrics")
		}
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Error().Err(err).Msg("close redis")
		}
	}()
	// Redis must answer at start, so a wrong REDIS_URL fails the deploy. Losing
	// it later does not stop the API (docs/ops/RUNBOOK.md "Redis outage").
	if err := redisClient.Ping(ctx).Err(); err != nil {
		logger.Fatal().Err(err).Msg("ping redis")
	}

	app, err := newAPI(ctx, apiDeps{
		Config:           cfg,
		Logger:           logger,
		Pool:             pool,
		Redis:            redisClient,
		Mailer:           mailer,
		MetricsNamespace: metricsNamespace,
		MetricsEnabled:   metricsEnabled,
		TracingEnabled:   tracingEnabled,
	})
	if err != nil {
		logger.Fatal().Err(err).Msg("build api")
	}

	ln, err := net.Listen("tcp", cfg.HTTPAddr())
	if err != nil {
		logger.Fatal().Err(err).Msg("listen")
	}
	srv := httpserver.New(app.Router, httpserver.Timeouts{
		ReadHeader: cfg.HTTPReadHeaderTimeout,
		Read:       cfg.HTTPReadTimeout,
		Write:      cfg.HTTPWriteTimeout,
		Idle:       cfg.HTTPIdleTimeout,
	})

	app.Alerts.Start(context.Background())
	app.AlertsMail.Start(context.Background())

	runCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(runCtx, stop)
	// Emails the alert runners did not send within the grace period stay in
	// product_alert_deliveries (leased rows become due again when their lease
	// expires) and are sent by the next process.
	if err := httpserver.Serve(runCtx, srv, ln, httpserver.Options{
		SetReady: health.SetReady,
		Drain:    cfg.APIShutdownDrain,
		Grace:    cfg.APIMaxShutdownGrace,
		Stop:     []func(context.Context) error{app.Alerts.Stop, app.AlertsMail.Stop},
		Finish:   app.Background.Wait, // account mail
		Logger:   logger,
	}); err != nil {
		logger.Fatal().Err(err).Msg("server exited unexpectedly")
	}
}

// apiDeps are the connections and process-wide settings newAPI builds on. The
// caller owns the pool and the Redis client.
type apiDeps struct {
	Config           *config.Config
	Logger           zerolog.Logger
	Pool             *pgxpool.Pool
	Redis            *redis.Client
	Mailer           common.EmailSender
	MetricsNamespace string
	MetricsEnabled   bool
	TracingEnabled   bool
}

// api is the wired HTTP API: the router and the background runners that the
// caller starts and stops together with the server.
type api struct {
	Router     chi.Router
	Alerts     *alerts.Runner
	AlertsMail *alerts.Runner
	// Background is work requests have started and not waited for.
	Background *common.Background
}

// newAPI wires every service and handler and mounts all routes. It starts
// nothing: ctx only bounds the lookups made while wiring.
func newAPI(ctx context.Context, d apiDeps) (*api, error) {
	cfg, logger, pool, redisClient := d.Config, d.Logger, d.Pool, d.Redis
	metricsNamespace, metricsEnabled, tracingEnabled := d.MetricsNamespace, d.MetricsEnabled, d.TracingEnabled
	mailer, queries := d.Mailer, dbgen.New(pool)

	catalogCache := catalog.NewCache(redisClient, cfg.CatalogCacheTTL, cfg.RedisCachePrefix)
	catalogConfig := catalog.ServiceConfig{
		Queries:      queries,
		FuzzyRunner:  catalog.PoolFuzzyRunner{Pool: pool},
		Cache:        catalogCache,
		DefaultPage:  cfg.CatalogDefaultPage,
		DefaultLimit: cfg.CatalogDefaultLimit,
		MaxLimit:     cfg.CatalogMaxLimit,
	}
	if cfg.Features.QuantityPricing {
		catalogConfig.PriceTiers = queries
	}
	if cfg.Features.Bundles {
		catalogConfig.Bundles = queries
	}
	catalogService, err := catalog.NewService(catalogConfig)
	if err != nil {
		return nil, fmt.Errorf("initialise catalog service: %w", err)
	}
	catalogHandler := catalog.NewHandler(catalog.HandlerConfig{Service: catalogService})

	background := &common.Background{Logger: logger}
	requestMail := &mail.Mailer{Sender: mailer, Stores: queries, BaseURL: cfg.PublicBaseURL, Background: background.Go}
	twoFactorKey, _ := cfg.TwoFactorKey() // ValidateAPI refuses a wrong key
	authService, err := auth.NewService(auth.Config{
		Queries:         queries,
		Secret:          cfg.JWTSecret,
		AccessTokenTTL:  cfg.AccessTokenTTL,
		RefreshTokenTTL: cfg.RefreshTokenTTL,
		ResetTokenTTL:   cfg.PasswordResetTTL,
		Issuer:          cfg.JWTIssuer,
		Audience:        cfg.JWTAudience,
		ClockSkew:       cfg.JWTClockSkew,
		TwoFactor:       auth.TwoFactorConfig{Enabled: cfg.StaffTwoFactorEnabled, Key: twoFactorKey, Issuer: cfg.TwoFactorIssuer},
		Mail:            requestMail,
	})
	if err != nil {
		return nil, fmt.Errorf("initialise auth service: %w", err)
	}
	authHandler := &auth.Handler{
		Service:               authService,
		MembershipPool:        pool,
		RefreshCookieName:     cfg.RefreshCookieName,
		RefreshCookieDomain:   cfg.RefreshCookieDomain,
		RefreshCookieSecure:   cfg.RefreshCookieSecure,
		RefreshCookieSameSite: cfg.RefreshCookieSameSite,
	}
	authMiddleware := auth.Middleware{Service: authService}

	addressService := user.NewService(pool)
	addressHandler := &user.Handler{Service: addressService}

	idem := common.Idem{R: redisClient, TTL: cfg.IdempotencyTTL, Logger: &logger, OnFailOpen: obs.IncIdempotencyFailOpen}

	// The schema's source of truth for the default tenant is the row with
	// slug='default' (seeded by migration 000018 with a generated UUID), so
	// resolve it from the database instead of assuming a fixed UUID. An
	// explicit TENANT_DEFAULT_ID still wins for multi-tenant deployments.
	defaultTenantIDStr, err := resolveDefaultTenantID(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("resolve default tenant id: %w", err)
	}
	defaultTenantID, err := cart.ToUUID(defaultTenantIDStr)
	if err != nil {
		return nil, fmt.Errorf("parse default tenant id: %w", err)
	}

	baseURL, _ := url.Parse(cfg.PublicBaseURL)
	baseDomain := "localhost"
	if baseURL != nil && baseURL.Hostname() != "" {
		baseDomain = baseURL.Hostname()
	}
	tenantResolver := tenant.NewResolver("X-Tenant-ID", baseDomain, defaultTenantIDStr)
	tenantMembership := rbac.RequireMembership(queries)

	cartSvc := &cart.Service{
		Q:                          queries,
		Pool:                       pool,
		TTL:                        cfg.CartTTL,
		VoucherPerUserLimitDefault: cfg.VoucherPerUserLimit,
		DefaultTenantID:            defaultTenantID,
		Pricer:                     cart.Pricer{QuantityPricing: cfg.Features.QuantityPricing, Bundles: cfg.Features.Bundles},
	}
	voucherSvc := &voucher.Service{Q: queries, DefaultPerUserLimit: cfg.VoucherPerUserLimit}
	voucherHandler := &voucher.Handler{Q: queries, Svc: voucherSvc, Pool: pool, DefaultPriority: cfg.VoucherDefaultPriority, CatalogCache: catalogCache, Analytics: nil}
	campaignHandler := &campaign.Handler{Pool: pool}
	storefrontHandler := &storefront.Handler{Q: queries, Features: cfg.Features, Currency: cfg.CurrencyCode}
	// One Quoter prices shipping for the quote endpoint, the checkout draft
	// and the checkout; its client is chosen with the shipping provider below.
	shippingQuoter := &shipping.Quoter{
		Client:            shipping.MockClient{},
		Origin:            cfg.ShippingOriginCode,
		DefaultWeightGram: cfg.ShippingDefaultWeightGram,
		Couriers:          cfg.ShippingCouriers,
		Cache:             redisClient,
		CacheTTL:          cfg.ShippingQuoteCacheTTL,
	}
	cartHandler := &cart.Handler{
		Svc:      cartSvc,
		Quoter:   shippingQuoter,
		TaxBps:   cfg.PricingTaxRateBPS,
		Currency: cfg.CurrencyCode,
	}

	notifyStore := notify.NewStore(queries)
	taskQueue := queue.Enqueuer{R: redisClient, Prefix: cfg.QueueRedisPrefix, DedupTTL: cfg.IdempotencyTTL, MaxAttempts: cfg.QueueMaxAttempts}
	// Email/push tasks are keyed by event id and re-dispatched by the outbox
	// relay for up to OutboxRelayMaxAge, so their dedup key must outlive a
	// queued or retrying task for that long; with IdempotencyTTL (10 min) a
	// backlogged worker would let a re-dispatch queue a second copy.
	notifyQueue := taskQueue
	notifyQueue.DedupTTL = cfg.OutboxRelayMaxAge
	webhookHTTPClient := notify.HttpClient(cfg.WebhookRequestTimeout, cfg.WebhookAllowInsecureTLS, cfg.WebhookAllowPrivateTargets)
	dispatcher := &notify.Dispatcher{
		Store: notifyStore,
		HTTP: &resilience.HTTPClient{
			Client:      webhookHTTPClient,
			Breaker:     resilience.NewBreaker(cfg.CircuitWebhookMinReq, cfg.CircuitWebhookFailureRate, cfg.CircuitWebhookOpenFor),
			BaseBackoff: cfg.RetryBase,
			MaxAttempts: cfg.RetryMaxAttempts,
			Jitter:      cfg.RetryJitterPercent,
			Timeout:     cfg.OutboundTimeout,
			Target:      "webhook-delivery",
			Logger:      &logger,
		},
		Queue:              taskQueue,
		BackoffBaseSec:     cfg.WebhookBackoffBaseSec,
		DefaultMaxAttempts: cfg.WebhookDefaultMaxAttempts,
		Enabled:            cfg.WebhookDeliveryEnabled,
		Replay:             notify.RedisReplayProtector{Client: redisClient},
		ReplayTTL:          cfg.WebhookReplayTTL,
		Logger:             &logger,
	}
	// Transactional email is delivered by cmd/worker: the notifier only
	// enqueues an opaque {eventId, topic} task (see notify.EmailWorker).
	emailNotifier := notify.EmailNotifier{
		Queue:   &notify.EmailQueue{Queue: notifyQueue, MaxAttempts: cfg.QueueMaxAttempts},
		Enabled: cfg.NotifyEmailEnabled,
		From:    cfg.NotifyEmailFrom,
		TopicToggles: notify.MergeShipmentToggles(cfg.NotifyEmailTopics,
			cfg.NotifyOnShipped, cfg.NotifyOnOutForDelivery, cfg.NotifyOnDelivered),
	}
	notificationsSvc := &notifications.Service{Q: queries}
	notificationsHandler := &notifications.Handler{Svc: notificationsSvc}
	notificationsNotifier := &notifications.Notifier{
		Svc:    notificationsSvc,
		Orders: queries,
		OnError: func(err error) {
			if err != nil {
				logger.Error().Err(err).Msg("record in-app notification")
			}
		},
	}
	// Web push: real VAPID sending when both keys are configured; otherwise
	// the push routes answer 503 PUSH_DISABLED and nothing is enqueued.
	var pushSender push.Sender
	if cfg.PushEnabled() {
		pushSender = push.NewWebPushSender(cfg.PushVAPIDPublicKey, cfg.PushVAPIDPrivateKey, cfg.PushVAPIDSubject,
			int(cfg.PushTTL.Seconds()), common.NewOutboundHTTPClient(cfg.OutboundTimeout, false))
	} else {
		logger.Warn().Msg("PUSH_VAPID_PUBLIC_KEY/PUSH_VAPID_PRIVATE_KEY not set: web push disabled")
	}
	pushSvc := &push.Service{
		Q:                queries,
		Sender:           pushSender,
		PublicKey:        cfg.PushVAPIDPublicKey,
		AllowedHosts:     cfg.PushEndpointAllowedHosts,
		MaxSubscriptions: int32(cfg.PushMaxSubscriptionsPerUser),
	}
	pushHandler := &push.Handler{Svc: pushSvc}
	pushNotifier := &push.Notifier{
		Enqueue: &push.Enqueuer{Queue: notifyQueue, MaxAttempts: cfg.QueueMaxAttempts},
		Enabled: cfg.PushEnabled(),
	}

	bus := &events.Bus{
		Store:     queries,
		Scheduler: dispatcher,
		Notifiers: []events.Notifier{emailNotifier, notificationsNotifier, pushNotifier},
	}
	// Alerts get their own bus with NO Scheduler: alert payloads carry
	// customer PII and are not offered to webhook endpoints. The in-app row is
	// written by the dispatcher itself, so the notifications and push
	// notifiers are not attached either, and the outbox relay skips alert
	// topics (events.RelayTopics).
	alertsBus := &events.Bus{Store: queries, Notifiers: []events.Notifier{emailNotifier}}
	// Alert emails go through a durable outbox (product_alert_deliveries)
	// drained by its own runner, so claiming subscriptions never waits on
	// delivery. Delivering one now means enqueueing its email-delivery task
	// (cmd/worker sends it); the per-send bound stays sized for the SMTP
	// timeout so it is never the limiting factor.
	alertsMailer := &alerts.Mailer{
		Q:           queries,
		Events:      alertsBus,
		SendTimeout: 2*cfg.SMTPTimeout + 5*time.Second,
		OnError: func(err error) {
			logger.Error().Err(err).Msg("deliver product alert email")
		},
	}
	alertsMailRunner := &alerts.Runner{
		Name:    "product_alert_emails",
		Flusher: alertsMailer,
		OnError: func(err error) {
			logger.Error().Err(err).Msg("drain product alert emails")
		},
		Log: func(res alerts.Result) {
			logger.Debug().Int("attempted", res.Attempted).Int("delivered", res.Delivered).
				Bool("more", res.More).Msg("product alert emails sent")
		},
	}
	alertsDispatcher := &alerts.Dispatcher{
		Pool:     pool,
		Q:        queries,
		Mailer:   alertsMailRunner,
		Currency: cfg.CurrencyCode,
		PerWeek:  cfg.MarketingPerWeek(),
		OnError: func(err error) {
			logger.Error().Err(err).Msg("product alerts maintenance")
		},
	}
	alertsRunner := &alerts.Runner{
		Name:    "product_alerts",
		Flusher: alertsDispatcher,
		OnError: func(err error) {
			logger.Error().Err(err).Msg("drain product alerts")
		},
		Log: func(res alerts.Result) {
			logger.Debug().Int("events", res.Events).Int("claimed", res.Claimed).Int("notified", res.Notified).
				Int("queued", res.Queued).Bool("more", res.More).Msg("product alerts drained")
		},
	}
	alertsHandler := &alerts.Handler{Svc: &alerts.Service{Q: queries, Alerts: alertsRunner}}
	invoiceHandler := &invoice.Handler{Svc: &invoice.Service{Q: queries, Pool: pool, Renderer: invoice.NewRenderer()}}

	orderHandler := &order.Handler{Q: queries, Pool: pool, Alerts: alertsRunner, Events: bus}
	orderAdmin := &order.AdminHandler{Q: queries, Pool: pool, Events: bus}
	notifyAdmin := &notify.AdminHandler{Store: notifyStore, Disp: dispatcher}
	queueAdmin := &queue.AdminHandler{
		Store:             queue.NewStore(pool),
		Queue:             taskQueue,
		PageSize:          cfg.AdminDLQPageSize,
		Logger:            logger,
		VisibilityTimeout: cfg.QueueVisibilityTimeout,
	}

	var shipProvider shipping.Provider
	switch cfg.ShippingProvider {
	case "rajaongkir-mock", "mock":
		shipProvider = shipping.RajaOngkirMock{}
	case "rajaongkir", "":
		shipProvider = shipping.RajaOngkirTracker{APIKey: cfg.RajaOngkirAPIKey, BaseURL: cfg.RajaOngkirBaseURL}
	default:
		return nil, fmt.Errorf("unsupported shipping provider %q", cfg.ShippingProvider)
	}
	shipSvc := &shipping.Service{
		Q:        queries,
		Provider: shipProvider,
		// Mail stays nil: shipment emails come only from the event path
		// (EmailNotifier -> email-delivery queue), gated by NOTIFY_ON_* via
		// MergeShipmentToggles above. Setting it would send each one twice.
		Mail:                   nil,
		NotifyOnShipped:        cfg.NotifyOnShipped,
		NotifyOnOutForDelivery: cfg.NotifyOnOutForDelivery,
		NotifyOnDelivered:      cfg.NotifyOnDelivered,
		Events:                 bus,
	}
	shipHandler := &shipping.Handler{Svc: shipSvc, Q: queries}
	shipWebhook := shipping.Webhook{
		Svc:       shipSvc,
		Replay:    redisClient,
		ReplayTTL: cfg.ShippingTrackReplayTTL,
		Secret:    cfg.ShippingWebhookSecret,
		AppEnv:    cfg.AppEnv,
		Logger:    &logger,
	}
	switch cfg.ShippingProvider {
	case "rajaongkir", "":
		shippingQuoter.Client = shipping.RajaOngkirClient{APIKey: cfg.RajaOngkirAPIKey, BaseURL: cfg.RajaOngkirBaseURL,
			HTTPClient: shipping.NewRateHTTPClient(resilience.NewBreaker(cfg.CircuitShippingMinReq, cfg.CircuitShippingFailureRate, cfg.CircuitShippingOpenFor).
				WithTarget("shipping-rates").WithLogger(logger))}
	case "rajaongkir-mock", "mock":
		shippingQuoter.Client = shipping.MockClient{}
	}

	paymentClient := func(target string) *http.Client {
		return payment.NewHTTPClient(resilience.NewBreaker(cfg.CircuitPaymentMinReq, cfg.CircuitPaymentFailureRate, cfg.CircuitPaymentOpenFor).
			WithTarget(target).WithLogger(logger))
	}
	providers := map[string]payment.Provider{
		"midtrans": payment.Midtrans{
			ServerKey:  cfg.MidtransServerKey,
			BaseURL:    cfg.MidtransBaseURL,
			Sandbox:    cfg.PaymentSandbox,
			HTTPClient: paymentClient("payment-midtrans"),
		},
		"xendit": payment.Xendit{
			SecretKey:     cfg.XenditSecretKey,
			BaseURL:       cfg.XenditBaseURL,
			CallbackToken: cfg.XenditCallbackToken,
			HTTPClient:    paymentClient("payment-xendit"),
		},
		"stub": payment.Midtrans{Stub: true, Sandbox: true},
	}
	activeProvider := providers[cfg.PaymentProvider]
	providerKey := cfg.PaymentProvider
	fellBack := activeProvider == nil
	if fellBack {
		activeProvider = providers["midtrans"]
		providerKey = "midtrans"
	}
	// One startup warning when the active provider cannot create intents.
	switch {
	case fellBack:
		logger.Warn().Str("paymentProvider", cfg.PaymentProvider).
			Msg("unrecognised PAYMENT_PROVIDER, falling back to midtrans: set MIDTRANS_SERVER_KEY (or PAYMENT_PROVIDER=xendit with XENDIT_SECRET_KEY and XENDIT_CALLBACK_TOKEN), or PAYMENT_PROVIDER=stub for local development; without a key POST /checkout still creates orders but payment intents fail")
	case providerKey == "midtrans" && strings.TrimSpace(cfg.MidtransServerKey) == "":
		logger.Warn().Msg("payment provider midtrans has no MIDTRANS_SERVER_KEY: set MIDTRANS_SERVER_KEY, or PAYMENT_PROVIDER=stub for local development; without a key POST /checkout still creates orders but payment intents fail")
	case providerKey == "xendit" && strings.TrimSpace(cfg.XenditSecretKey) == "":
		logger.Warn().Msg("payment provider xendit has no XENDIT_SECRET_KEY: set XENDIT_SECRET_KEY, or PAYMENT_PROVIDER=stub for local development; without a key POST /checkout still creates orders but payment intents fail")
	}
	paymentSvc := &payment.Service{
		Q:               queries,
		Pool:            pool,
		Provider:        activeProvider,
		IntentTTL:       cfg.PaymentIntentTTL,
		CallbackBaseURL: cfg.PaymentCallbackBaseURL,
		Logger:          &logger,
		Locker:          &lock.Locker{R: redisClient, RetryBackoff: cfg.LockRetryBackoff},
		LockTTL:         cfg.LockTTL,
	}
	proofHandler := &payment.ProofHandler{Pool: pool, Q: queries}
	paymentHandler := &payment.Handler{Svc: paymentSvc, Q: queries, Pool: pool, BankName: cfg.PaymentBankName, BankAccountName: cfg.PaymentBankAccountName, BankAccountNumber: cfg.PaymentBankAccountNumber, QRURL: cfg.PaymentQRURL}

	checkoutSvc := &checkout.Service{
		Q:                       queries,
		Pool:                    pool,
		PaymentSvc:              paymentSvc,
		Shipping:                shippingQuoter,
		Vouchers:                voucherSvc,
		TaxBps:                  cfg.PricingTaxRateBPS,
		Currency:                cfg.CurrencyCode,
		Events:                  bus,
		InventoryReservationTTL: cfg.PaymentIntentTTL,
		ReserveVouchers:         cfg.VoucherReserveAtCheckout,
		Pricer:                  cartSvc.Pricer,
		RequireIdempotencyKey:   cfg.CheckoutRequireIdempotencyKey,
		Logger:                  &logger,
	}
	checkoutHandler := &checkout.Handler{Svc: checkoutSvc}

	webhookHandler := payment.Webhook{
		Q:            queries,
		Pool:         pool,
		Providers:    providers,
		Replay:       redisClient,
		ReplayTTL:    cfg.WebhookReplayTTL,
		Voucher:      voucherSvc,
		Events:       bus,
		CatalogCache: catalogCache,
		Analytics:    nil,
		Logger:       &logger,
	}
	platformHandler := &platform.Handler{Pool: pool, Providers: providers, Alerts: alertsRunner}

	// Open streams use the server's request slots, so they may take a quarter.
	streams := &stream.Gate{PerUser: 5, Total: max(cfg.HTTPMaxInFlight/4, 1)}
	orderEvents := &order.EventsHandler{Q: queries, Gate: streams, Orders: &stream.Watcher[order.State]{
		Load: order.LoadStates(queries), Interval: 2 * time.Second, Logger: logger,
	}}
	supportHandler := &support.Handler{Q: queries, Pool: pool, Gate: streams, Tickets: &stream.Watcher[support.State]{
		Load: support.LoadStates(queries), Interval: time.Second, Logger: logger,
	}}

	analyticsSvc := &analytics.Service{Q: queries, R: redisClient, TTL: cfg.AnalyticsCacheTTL, DefaultRange: cfg.AnalyticsDefaultRange, Prefix: cfg.RedisCachePrefix}
	voucherHandler.Analytics = analyticsSvc
	webhookHandler.Analytics = analyticsSvc
	analyticsHandler := &analytics.Handler{Svc: analyticsSvc}

	adminOrders := &admin.OrdersHandler{Q: queries, Pool: pool}
	adminAnalytics := &admin.AnalyticsHandler{Q: queries, Cache: catalogCache}
	adminReports := &admin.ReportsHandler{Q: queries}
	staffHandler := &rbac.StaffHandler{Pool: pool, Q: queries}

	mediaSvc := media.New(cfg, pool, queries)
	imageHandler := &admin.ImageHandler{Pool: pool, Q: queries, Media: mediaSvc, Cache: catalogCache}
	reviewsSvc := &reviews.Service{Q: queries, Pool: pool, Media: mediaSvc}
	reviewsHandler := &reviews.Handler{Svc: reviewsSvc}

	qaSvc := &qa.Service{Q: queries, Pool: pool}
	qaHandler := &qa.Handler{Svc: qaSvc}

	privacySvc := &privacy.Service{Pool: pool, Q: queries, Mail: requestMail}
	privacyHandler := &privacy.Handler{Svc: privacySvc}
	searchHandler := &search.Handler{Svc: &search.Service{Q: queries, VisitorKey: []byte("search-visitor:" + cfg.JWTSecret), Consent: privacySvc.AllowsAnalytics}}

	var recommender recommendations.Recommender = &recommendations.Signals{Q: queries, Consent: privacySvc.AllowsAnalytics}
	if !cfg.Features.RecommendationsV2 {
		recommender, err = recommendations.NewService(recommendations.ServiceConfig{Queries: queries, Consent: privacySvc.AllowsAnalytics})
		if err != nil {
			return nil, fmt.Errorf("initialise recommendations service: %w", err)
		}
	}
	recommendationsHandler := recommendations.NewHandler(recommendations.HandlerConfig{Service: recommender})
	productViews := &recommendations.Views{Q: queries, VisitorKey: []byte("product-view-visitor:" + cfg.JWTSecret), Consent: privacySvc.AllowsAnalytics}

	experimentsHandler := &experiments.Handler{Svc: &experiments.Service{
		Pool: pool, Q: queries, SubjectKey: []byte("experiment-subject:" + cfg.JWTSecret), Consent: privacySvc.AllowsAnalytics, Enabled: cfg.Features.Experiments,
	}}

	loyaltySvc := &loyalty.Service{Q: queries, Pool: pool, Features: cfg.Features, Stores: cfg.LoyaltyStores, StorefrontURL: cfg.PublicBaseURL}
	if cfg.Features.Referrals {
		authHandler.RecordReferral = loyaltySvc.RecordReferral
	}
	loyaltyHandler := &loyalty.Handler{Svc: loyaltySvc}

	favoritesSvc := &favorites.Service{Q: queries}
	favoritesHandler := &favorites.Handler{Svc: favoritesSvc}

	newsletterHandler := &newsletter.Handler{Svc: &newsletter.Service{
		Q:           queries,
		Mail:        requestMail,
		DoubleOptIn: cfg.NewsletterDoubleOptIn,
		Key:         newsletter.UnsubscribeKey(cfg.JWTSecret),
		APIBaseURL:  cfg.APIPublicBaseURL,
	}}

	auditSample := envFloat("AUDIT_SAMPLING_RATE", 1.0)
	if auditSample < 0 {
		auditSample = 0
	}
	if auditSample > 1 {
		auditSample = 1
	}
	auditEnabled := envBool("AUDIT_ENABLED", true) && auditSample > 0
	auditSvc := &audit.Service{Store: queries, Enabled: auditEnabled, SamplingRate: auditSample}
	// Catalog operations write explicit, unsampled audit rows inside their own
	// transactions (bulk updates, imports) when auditing is enabled at all.
	adminCatalog := &admin.CatalogHandler{
		Q:            queries,
		Cache:        catalogCache,
		Pool:         pool,
		Events:       bus,
		AuditEnabled: auditEnabled,
		Alerts:       alertsRunner,
	}
	platformHandler.Cache = catalogCache
	platformHandler.Events = bus
	auditHandler := audit.Handler{Store: auditSvc.Store}
	auditRecorder := audit.HTTPRecorder{
		Service: auditSvc,
		OnError: func(err error) {
			if err != nil {
				logger.Error().Err(err).Msg("record audit log")
			}
		},
	}

	securityHeaders := security.Headers{
		Enable:                envBool("SECURITY_ENABLE_HEADERS", true),
		EnableHSTS:            envBool("SECURITY_ENABLE_HSTS", true),
		HSTSMaxAge:            envInt("SECURITY_HSTS_MAX_AGE", 31536000),
		HSTSIncludeSubdomains: envBool("SECURITY_HSTS_INCLUDE_SUBDOMAINS", true),
	}
	corsOrigins := envOrDefault("SECURITY_ALLOWED_ORIGINS", strings.Join(cfg.CORSAllowedOrigins, ","))
	if strings.TrimSpace(corsOrigins) == "" && len(cfg.CORSAllowedOrigins) > 0 {
		corsOrigins = strings.Join(cfg.CORSAllowedOrigins, ",")
	}
	if strings.TrimSpace(corsOrigins) == "" {
		corsOrigins = "http://localhost:3000"
	}
	bodyLimitBytes := envInt("SECURITY_BODY_LIMIT_BYTES", 1_048_576)
	if bodyLimitBytes <= 0 {
		bodyLimitBytes = 1_048_576
	}
	csrfEnabled := envBool("SECURITY_CSRF_ENABLED", true)
	csrfHeader := envOrDefault("SECURITY_CSRF_HEADER", "X-CSRF-Token")
	csrfCookieSecure := envBool("SECURITY_CSRF_COOKIE_SECURE", !strings.EqualFold(cfg.AppEnv, "development"))
	csrfCookieSameSite := csrfCookieSameSiteFromEnv("SECURITY_CSRF_COOKIE_SAMESITE", http.SameSiteLaxMode)
	csrfCookieMaxAge := envInt("SECURITY_CSRF_COOKIE_MAX_AGE_SEC", 86400)
	if csrfCookieMaxAge <= 0 {
		csrfCookieMaxAge = 86400
	}

	rateLimitPrefix := envOrDefault("RATE_LIMIT_REDIS_PREFIX", "rl:")
	limiter := ratelimit.Limiter{Client: redisClient, Prefix: rateLimitPrefix}
	rateLimitErr := func(err error) {
		// The breaker logs that it opened; one more line per request adds nothing.
		if err != nil && !errors.Is(err, resilience.ErrOpenCircuit) {
			logger.Error().Err(err).Msg("rate limiter failure")
		}
	}
	globalLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key:    func(*http.Request) string { return "global" },
			Window: time.Duration(envInt("RATE_LIMIT_GLOBAL_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_GLOBAL_MAX", 1200),
		},
		OnError: rateLimitErr,
	}.Middleware
	ipLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				ip := common.ClientIP(r)
				if ip == "" {
					ip = "unknown"
				}
				return "ip:" + ip
			},
			Window: time.Duration(envInt("RATE_LIMIT_IP_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_IP_MAX", 240),
		},
		OnError: rateLimitErr,
	}.Middleware
	userLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				// This limiter runs before the routes check the token.
				if userID := authMiddleware.CallerID(r); userID != "" {
					return "user:" + userID
				}
				ip := common.ClientIP(r)
				if ip == "" {
					ip = "unknown"
				}
				return "anon:" + ip
			},
			Window: time.Duration(envInt("RATE_LIMIT_USER_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_USER_MAX", 120),
		},
		OnError: rateLimitErr,
	}.Middleware
	// send-test fans out one outbound POST per stored subscription, so it gets
	// its own tight per-user budget on top of userLimiter.
	pushTestLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				if userID, ok := common.UserID(r.Context()); ok && strings.TrimSpace(userID) != "" {
					return "push-test:user:" + userID
				}
				ip := common.ClientIP(r)
				if ip == "" {
					ip = "unknown"
				}
				return "push-test:anon:" + ip
			},
			Window: time.Duration(envInt("RATE_LIMIT_PUSH_TEST_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_PUSH_TEST_MAX", 5),
		},
		OnError: rateLimitErr,
	}.Middleware
	// Helpful votes on reviews and questions.
	voteLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				userID, _ := common.UserID(r.Context())
				return "vote:user:" + userID
			},
			Window: time.Duration(envInt("RATE_LIMIT_VOTE_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_VOTE_MAX", 30),
		},
		OnError: rateLimitErr,
	}.Middleware
	productViewLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key:    func(r *http.Request) string { return "product-view:" + customerOrAddress(r) },
			Window: time.Duration(envInt("RATE_LIMIT_PRODUCT_VIEW_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_PRODUCT_VIEW_MAX", 60),
		},
		OnError: rateLimitErr,
	}.Middleware
	exposureLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key:    func(r *http.Request) string { return "exposure:" + customerOrAddress(r) },
			Window: time.Duration(envInt("RATE_LIMIT_EXPOSURE_WINDOW_SEC", 60)) * time.Second,
			Max:    envInt("RATE_LIMIT_EXPOSURE_MAX", 60),
		},
		OnError: rateLimitErr,
	}.Middleware
	loginLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				ip := common.ClientIP(r)
				if ip == "" {
					ip = "unknown"
				}
				return "login:" + ip
			},
			Window: time.Duration(envInt("RATE_LIMIT_LOGIN_WINDOW_SEC", 300)) * time.Second,
			Max:    envInt("RATE_LIMIT_LOGIN_MAX", 10),
		},
		OnError: rateLimitErr,
	}.Middleware

	// Guessing one account's password from many addresses.
	accountLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Window: time.Duration(envInt("RATE_LIMIT_LOGIN_ACCOUNT_WINDOW_SEC", 900)) * time.Second,
			Max:    envInt("RATE_LIMIT_LOGIN_ACCOUNT_MAX", 20),
		},
		OnError: rateLimitErr,
	}
	authHandler.LoginAttempts = func(w http.ResponseWriter, r *http.Request, email string) bool {
		return accountLimiter.Allow(w, r, "login-account:"+common.Fingerprint(strings.ToLower(strings.TrimSpace(email))))
	}

	newsletterLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Key: func(r *http.Request) string {
				ip := common.ClientIP(r)
				if ip == "" {
					ip = "unknown"
				}
				return "newsletter:" + ip
			},
			Window: time.Duration(envInt("RATE_LIMIT_NEWSLETTER_WINDOW_SEC", 300)) * time.Second,
			Max:    envInt("RATE_LIMIT_NEWSLETTER_MAX", 30),
		},
		OnError: rateLimitErr,
	}.Middleware
	// Filling one person's inbox from many addresses.
	newsletterAddressLimiter := ratelimit.Handler{
		Limiter: limiter,
		Config: ratelimit.Config{
			Window: time.Duration(envInt("RATE_LIMIT_NEWSLETTER_ADDRESS_WINDOW_SEC", 3600)) * time.Second,
			Max:    envInt("RATE_LIMIT_NEWSLETTER_ADDRESS_MAX", 5),
		},
		OnError: rateLimitErr,
	}
	newsletterHandler.AddressAttempts = func(w http.ResponseWriter, r *http.Request, email string) bool {
		return newsletterAddressLimiter.Allow(w, r, "newsletter-address:"+common.Fingerprint(strings.ToLower(strings.TrimSpace(email))))
	}

	var httpMetrics *obs.HTTPMetrics
	if metricsEnabled {
		buckets := obs.ParseBucketsCSV(envOrDefault("OBS_METRICS_BUCKETS_MS", ""))
		httpMetrics = obs.NewHTTPMetrics(metricsNamespace, buckets, nil)
	}

	maxInFlight := cfg.HTTPMaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = 400
	}
	inflightSem := make(chan struct{}, maxInFlight)

	r := chi.NewRouter()
	// Set before any route is mounted, so subrouters answer the same way.
	r.NotFound(routeNotFound)
	r.MethodNotAllowed(methodNotAllowed)
	r.Use(obs.RequestID)
	r.Use(obs.Recoverer(logger))
	r.Use(security.TrustedProxies(cfg.TrustedProxies))
	r.Use(obs.RoutePatternMiddleware)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			select {
			case inflightSem <- struct{}{}:
				defer func() { <-inflightSem }()
				next.ServeHTTP(w, req)
			case <-req.Context().Done():
				common.JSONError(w, http.StatusRequestTimeout, "REQUEST_TIMEOUT", "the request was cancelled before it was served", nil)
			}
		})
	})
	if tracingEnabled {
		r.Use(obs.TracingMiddleware)
	}
	if metricsEnabled && httpMetrics != nil {
		r.Use(obs.HTTPObs{Metrics: httpMetrics}.Middleware)
	}
	r.Use(obs.RequestLogger{Logger: logger}.Middleware)
	// A second time, inside the metrics and the access log, so they see the 500.
	r.Use(obs.Recoverer(logger))
	r.Use(securityHeaders.Middleware)
	if strings.TrimSpace(corsOrigins) != "" {
		r.Use(security.AllowCORS(corsOrigins))
	}
	// File uploads have a limit of their own; every other route keeps bodyLimitBytes.
	bodyLimits := append(admin.BodyLimitOverrides(), payment.ProofBodyLimit(), admin.ImageBodyLimit(), reviews.BodyLimit())
	r.Use(security.BodyLimit{Max: int64(bodyLimitBytes), Overrides: bodyLimits}.Middleware)
	if csrfEnabled {
		r.Use(security.CSRF{
			Header:         csrfHeader,
			CookieDomain:   envOrDefault("SECURITY_CSRF_COOKIE_DOMAIN", ""),
			CookiePath:     envOrDefault("SECURITY_CSRF_COOKIE_PATH", "/"),
			CookieSecure:   csrfCookieSecure,
			CookieSameSite: csrfCookieSameSite,
			CookieMaxAge:   csrfCookieMaxAge,
		}.Middleware)
	}

	if metricsEnabled {
		r.Handle("/metrics", security.BearerToken(cfg.MetricsToken, promhttp.Handler()))
	}
	pprofEnabled := envBool("OBS_ENABLE_PPROF", false)
	if pprofEnabled {
		user := envOrDefault("SECURE_PPROF_BASIC_AUTH_USER", "")
		pass := envOrDefault("SECURE_PPROF_BASIC_AUTH_PASS", "")
		r.Mount("/debug/pprof", protectPprof(newPprofMux(), user, pass))
	}

	healthHandler := health.Handler{
		Checker:      readinessChecker{db: pool, redis: redisClient},
		DBTimeout:    envDurationMillis("HEALTH_READY_DB_TIMEOUT_MS", 500),
		RedisTimeout: envDurationMillis("HEALTH_READY_REDIS_TIMEOUT_MS", 300),
	}
	r.Get("/health/live", healthHandler.Live)
	r.Get("/health/ready", healthHandler.Ready)

	r.Route("/api/v1", func(v chi.Router) {
		v.Use(globalLimiter)
		v.Use(ipLimiter)
		v.Use(userLimiter)
		v.Use(tenantResolver.Middleware)

		v.Get("/categories", catalogHandler.Categories)
		v.Get("/brands", catalogHandler.Brands)
		v.Get("/products", catalogHandler.Products)
		v.Get("/products/{slug}", catalogHandler.ProductDetail)
		v.Get("/products/{slug}/related", catalogHandler.Related)
		v.Get("/vouchers", voucherHandler.PublicList)
		v.Get("/flash-sales", campaignHandler.Public)
		v.Get("/storefront/config", storefrontHandler.Config)
		v.Group(func(n chi.Router) {
			n.Use(newsletterLimiter)
			n.Post("/newsletter/subscribe", newsletterHandler.Subscribe)
			n.Post("/newsletter/confirm", newsletterHandler.Confirm)
			n.Post("/newsletter/unsubscribe", newsletterHandler.Unsubscribe)
		})

		// Recommendations
		v.With(authMiddleware.Authenticate).Get("/recommendations/personalized", recommendationsHandler.Personalized)
		v.Get("/recommendations/trending", recommendationsHandler.Trending)
		v.Get("/products/{id}/frequently-bought-together", recommendationsHandler.FrequentlyBoughtTogether)
		v.Get("/products/{id}/also-viewed", recommendationsHandler.CustomersAlsoViewed)
		v.With(features.Require(cfg.Features.RecommendationsV2), authMiddleware.Authenticate, productViewLimiter).Post("/events/product-view", productViews.Record)

		// Feature flags and experiments
		v.Group(func(e chi.Router) {
			e.Use(features.Require(cfg.Features.Experiments), authMiddleware.Authenticate)
			e.Get("/features", experimentsHandler.Features)
			e.With(exposureLimiter).Post("/experiments/{key}/exposure", experimentsHandler.Expose)
		})

		// Reviews
		v.With(authMiddleware.Authenticate).Get("/products/{id}/reviews", reviewsHandler.List)
		v.Get("/products/{id}/reviews/stats", reviewsHandler.Stats)
		v.With(authMiddleware.RequireAuth, tenantMembership).Post("/products/{id}/reviews", reviewsHandler.Create)
		v.With(authMiddleware.RequireAuth, tenantMembership).Delete("/products/{id}/reviews", reviewsHandler.Delete)
		v.With(authMiddleware.RequireAuth, tenantMembership, voteLimiter).Post("/reviews/{id}/vote", reviewsHandler.Vote)

		// Product Q&A
		v.With(authMiddleware.Authenticate).Get("/products/{id}/questions", qaHandler.List)
		v.With(authMiddleware.RequireAuth, tenantMembership).Post("/products/{id}/questions", qaHandler.Create)
		v.With(authMiddleware.RequireAuth, tenantMembership).Post("/products/{id}/questions/{questionId}/answer",
			rbac.RequireAny(qaHandler.Answer, rbac.PermSupportWrite, rbac.PermCatalogWrite))
		v.With(authMiddleware.RequireAuth, tenantMembership, voteLimiter).Post("/products/{id}/questions/{questionId}/vote", qaHandler.Vote)

		// Loyalty
		v.Route("/search", func(s chi.Router) {
			searchHandler.MountPublic(s, authMiddleware.Authenticate)
			s.Group(func(c chi.Router) {
				c.Use(authMiddleware.RequireAuth, tenantMembership)
				searchHandler.MountCustomer(c)
			})
		})

		v.Route("/loyalty", func(l chi.Router) {
			l.With(features.Require(cfg.Features.LoyaltyProgram)).Get("/program", loyaltyHandler.GetProgram)
			l.Group(func(m chi.Router) {
				m.Use(authMiddleware.RequireAuth, tenantMembership)
				m.Get("/profile", loyaltyHandler.GetProfile)
				m.Get("/transactions", loyaltyHandler.GetTransactions)
				m.Post("/redeem", loyaltyHandler.RedeemReward)
				m.With(features.Require(cfg.Features.Referrals)).Get("/referral", loyaltyHandler.GetReferral)
			})
		})

		// Web Push
		v.Route("/push", func(p chi.Router) {
			p.Use(authMiddleware.RequireAuth)
			p.Use(tenantMembership)
			pushHandler.Mount(p, pushTestLimiter)
		})

		// Favorites
		v.Route("/favorites", func(f chi.Router) {
			f.Use(authMiddleware.RequireAuth)
			f.Use(tenantMembership)
			f.Get("/", favoritesHandler.List)
			f.Post("/", favoritesHandler.Toggle)
			f.Get("/{id}", favoritesHandler.Check)
		})

		// Back-in-stock / price-drop alert subscriptions
		v.Route("/alerts", func(al chi.Router) {
			al.Use(authMiddleware.RequireAuth)
			al.Use(tenantMembership)
			al.Get("/", alertsHandler.List)
			al.Post("/", alertsHandler.Subscribe)
			al.Delete("/{id}", alertsHandler.Unsubscribe)
		})

		v.Route("/auth", func(a chi.Router) {
			a.Use(auditRecorder.Middleware(audit.HTTPConfig{ResourceType: "auth"}))
			a.Post("/register", authHandler.Register)
			a.With(loginLimiter).Post("/login", authHandler.Login)
			a.Post("/refresh", authHandler.Refresh)
			a.Post("/logout", authHandler.Logout)
			a.With(loginLimiter).Post("/password/forgot", authHandler.Forgot)
			a.With(loginLimiter).Post("/password/reset", authHandler.Reset)
			a.Post("/email/verify", authHandler.VerifyEmail)
			a.With(loginLimiter).Post("/email/resend", authHandler.ResendVerification)
			a.With(loginLimiter).Post("/2fa/verify", authHandler.VerifyTwoFactor)

			a.Group(func(protected chi.Router) {
				protected.Use(authMiddleware.RequireAuth)
				protected.Use(tenantMembership)
				protected.Get("/me", authHandler.Me)
				protected.Get("/sessions", authHandler.ListSessions)
				protected.Post("/logout/all", authHandler.LogoutAll)
				protected.Get("/2fa", authHandler.TwoFactorStatus)
				protected.With(loginLimiter).Post("/2fa/setup", authHandler.SetupTwoFactor)
				protected.With(loginLimiter).Post("/2fa/enable", authHandler.EnableTwoFactor)
				protected.With(loginLimiter).Post("/2fa/recovery-codes", authHandler.RenewRecoveryCodes)
				protected.With(loginLimiter).Post("/2fa/disable", authHandler.DisableTwoFactor)
			})
		})

		// Registered directly rather than via Route("/users/me") so it does not
		// mount a subrouter that would collide with /users/me/addresses below.
		v.With(authMiddleware.RequireAuth, tenantMembership).Patch("/users/me", authHandler.UpdateProfile)

		v.Route("/users/me/addresses", func(a chi.Router) {
			a.Use(authMiddleware.RequireAuth)
			a.Use(tenantMembership)
			a.Get("/", addressHandler.List)
			a.Post("/", addressHandler.Create)
			a.Route("/{addressID}", func(child chi.Router) {
				child.Patch("/", addressHandler.Update)
				child.Delete("/", addressHandler.Delete)
			})
		})

		v.Route("/carts", func(c chi.Router) {
			// Guests use carts too, so a token is read when there is one: it
			// decides which customer's cart the request may use.
			c.Use(authMiddleware.Authenticate)
			c.Get("/", cartHandler.GetActive)
			c.Get("/{id}", cartHandler.Get)
			c.Group(func(g chi.Router) {
				g.Use(idem.Middleware)
				g.Post("/", cartHandler.Create)
				g.Post("/{id}/items", cartHandler.AddItem)
				g.Patch("/{id}/items/{itemId}", cartHandler.UpdateItem)
				g.Delete("/{id}/items/{itemId}", cartHandler.RemoveItem)
				g.Post("/{id}/bundles", features.Only(cfg.Features.Bundles, cartHandler.AddBundle))
				g.Post("/{id}/apply-voucher", cartHandler.ApplyVoucher)
				g.Delete("/{id}/voucher", cartHandler.RemoveVoucher)
				g.Post("/{id}/quote/shipping", cartHandler.QuoteShipping)
				g.Post("/{id}/quote/tax", cartHandler.QuoteTax)
			})
			c.With(authMiddleware.RequireAuth, tenantMembership, idem.Middleware).Post("/merge", cartHandler.Merge)
		})

		// No idem.Middleware: checkout keeps the Idempotency-Key on the order itself.
		v.With(authMiddleware.RequireAuth, tenantMembership).Post("/checkout", checkoutHandler.Checkout)

		v.With(authMiddleware.RequireAuth, tenantMembership, idem.Middleware).Post("/checkout/draft", checkoutHandler.CreateDraft)
		v.Group(func(authR chi.Router) {
			authR.Use(authMiddleware.RequireAuth)
			authR.Use(tenantMembership)
			authR.Get("/tenant", platformHandler.Tenant)
			authR.Get("/users/me/privacy", privacyHandler.Get)
			authR.Put("/users/me/privacy", privacyHandler.Update)
			// Both are recorded: who took a copy of an account, and which accounts to
			// delete again after a backup is restored.
			account := authR.With(auditRecorder.Middleware(audit.HTTPConfig{ResourceType: "account"}))
			account.Get("/users/me/data-export", privacyHandler.Export)
			account.Delete("/users/me", privacyHandler.Delete)
			authR.Post("/onboarding", platformHandler.CreateTenant)
			authR.Get("/orders", orderHandler.List)
			authR.Get("/orders/{orderId}", orderHandler.Get)
			authR.With(features.Require(cfg.Features.OrderEvents)).Get("/orders/{orderId}/events", orderEvents.Events)
			authR.Get("/orders/{orderId}/shipment", shipHandler.GetByOrder)
			authR.Get("/orders/{orderId}/invoice", invoiceHandler.UserInvoice)
			authR.With(idem.Middleware).Post("/orders/{orderId}/cancel", orderHandler.Cancel)
			authR.With(idem.Middleware).Post("/orders/{orderId}/returns", platformHandler.ReturnCreate)
			authR.Get("/returns", platformHandler.ReturnList)
			authR.Get("/returns/{returnId}", platformHandler.ReturnGet)
			authR.Post("/support/tickets", supportHandler.Create)
			authR.Get("/support/tickets", supportHandler.List)
			authR.Get("/support/tickets/{ticketId}/messages", supportHandler.Messages)
			authR.Post("/support/tickets/{ticketId}/messages", supportHandler.Write)
			chat := authR.With(features.Require(cfg.Features.SupportChat))
			chat.Get("/support/tickets/{ticketId}/events", supportHandler.Events)
			chat.Post("/support/tickets/{ticketId}/read", supportHandler.Read)

			authR.Get("/notifications", notificationsHandler.List)
			authR.Get("/notifications/unread-count", notificationsHandler.UnreadCount)
			authR.Post("/notifications/read-all", notificationsHandler.MarkAllRead)
			authR.Post("/notifications/{id}/read", notificationsHandler.MarkRead)
		})

		adminRoutes := adminDeps{
			RequireAuth:    authMiddleware.RequireAuth,
			Membership:     tenantMembership,
			PlatformAdmin:  rbac.RequirePlatformAdmin(queries),
			Audit:          auditRecorder.Middleware(audit.HTTPConfig{ResourceType: "admin"}),
			AnalyticsAudit: auditRecorder.Middleware(audit.HTTPConfig{ResourceType: "analytics"}),
			Idempotency:    idem.Middleware,
			// The carrier lets the route's own audit entry carry the tenant,
			// order and amount (audit_logs has no tenant_id column).
			MarkRefundedAudit: chi.Chain(admin.RefundAuditCarrier, auditRecorder.Middleware(audit.HTTPConfig{
				Action:          "payment.mark_refunded",
				ResourceType:    "payment",
				ResourceIDParam: "id",
				MetadataFunc:    admin.MarkRefundedAuditMetadata,
			})).Handler,
			Vouchers:       voucherHandler,
			Campaigns:      campaignHandler,
			Shipping:       shipHandler,
			Orders:         orderAdmin,
			Notify:         notifyAdmin,
			Queue:          queueAdmin,
			AuditLogs:      auditHandler,
			Platform:       platformHandler,
			Support:        supportHandler,
			Bundles:        &bundles.Handler{Q: queries, Pool: pool},
			Experiments:    experimentsHandler,
			Features:       cfg.Features,
			Catalog:        adminCatalog,
			AdminOrders:    adminOrders,
			AdminAnalytics: adminAnalytics,
			AdminReports:   adminReports,
			Invoices:       invoiceHandler,
			Payments:       webhookHandler,
			Proofs:         proofHandler,
			Images:         imageHandler,
			Reviews:        reviewsHandler,
			ListExports:    &admin.ListExporter{Pool: pool, Q: queries},
			Newsletter:     newsletterHandler,
			Loyalty:        loyaltyHandler,
			Analytics:      analyticsHandler,
			Staff:          staffHandler,
		}
		v.Route("/admin", func(a chi.Router) { registerAdminRoutes(a, adminRoutes) })
		v.Route("/analytics", func(an chi.Router) { registerAnalyticsRoutes(an, adminRoutes) })

		v.Route("/payments", func(p chi.Router) {
			p.Use(authMiddleware.RequireAuth)
			p.Use(tenantMembership)
			p.Group(func(g chi.Router) {
				g.Use(idem.Middleware)
				g.Post("/intent", paymentHandler.Intent)
			})
			p.Get("/{orderId}/status", paymentHandler.Status)
			p.Get("/{orderId}/instructions", paymentHandler.Instructions)
			p.Post("/{orderId}/proof", proofHandler.Upload)
		})

		v.Post("/webhooks/shipping/{courier}", shipWebhook.Handle)
		v.Post("/webhooks/payment/{provider}", webhookHandler.Handle)
	})

	// Fail fast if a body-limit override no longer names a mounted route
	// (e.g. the admin prefix moved): CSV imports would silently get 413.
	if err := checkBodyLimitOverrides(r, bodyLimits); err != nil {
		return nil, fmt.Errorf("body limit overrides: %w", err)
	}

	return &api{Router: r, Alerts: alertsRunner, AlertsMail: alertsMailRunner, Background: background}, nil
}

// customerOrAddress names who sends a request, for rate limits behind Authenticate.
func customerOrAddress(r *http.Request) string {
	if userID, ok := common.UserID(r.Context()); ok && userID != "" {
		return "user:" + userID
	}
	return "ip:" + common.ClientIP(r)
}

func routeNotFound(w http.ResponseWriter, _ *http.Request) {
	common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "no such endpoint", nil)
}

func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if rctx := chi.RouteContext(r.Context()); rctx != nil && rctx.Routes != nil {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if rctx.Routes.Match(chi.NewRouteContext(), method, r.URL.Path) {
				w.Header().Add("Allow", method)
			}
		}
	}
	common.JSONError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "the endpoint does not support this method", nil)
}

type readinessChecker struct {
	db    *pgxpool.Pool
	redis *redis.Client
}

func (c readinessChecker) PingDB(ctx context.Context, timeout time.Duration) error {
	if c.db == nil {
		return errors.New("db not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.db.Ping(ctx)
}

func (c readinessChecker) PingRedis(ctx context.Context, timeout time.Duration) error {
	if c.redis == nil {
		return errors.New("redis not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.redis.Ping(ctx).Err()
}

func envOrDefault(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok {
		trimmed := strings.TrimSpace(val)
		if trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

// resolveDefaultTenantID returns the tenant every unscoped request falls back to.
// An explicit TENANT_DEFAULT_ID wins; otherwise it reads the seeded 'default'
// tenant so the value always references a row that actually exists.
func resolveDefaultTenantID(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	if configured := envOrDefault("TENANT_DEFAULT_ID", ""); configured != "" {
		return configured, nil
	}
	var id string
	err := pool.QueryRow(ctx, `SELECT id::text FROM tenants WHERE slug = 'default'`).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("look up default tenant (slug='default'): %w", err)
	}
	return id, nil
}

func envBool(key string, fallback bool) bool {
	if val, ok := os.LookupEnv(key); ok {
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "1", "t", "true", "yes", "on":
			return true
		case "0", "f", "false", "no", "off":
			return false
		}
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if val, ok := os.LookupEnv(key); ok {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if val, ok := os.LookupEnv(key); ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			return parsed
		}
	}
	return fallback
}

func csrfCookieSameSiteFromEnv(key string, fallback http.SameSite) http.SameSite {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	case "lax":
		return http.SameSiteLaxMode
	default:
		return fallback
	}
}

func envDurationMillis(key string, fallback int) time.Duration {
	return time.Duration(envInt(key, fallback)) * time.Millisecond
}

func newPprofMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", pprof.Index)
	mux.HandleFunc("/cmdline", pprof.Cmdline)
	mux.HandleFunc("/profile", pprof.Profile)
	mux.HandleFunc("/symbol", pprof.Symbol)
	mux.HandleFunc("/trace", pprof.Trace)
	mux.Handle("/allocs", pprof.Handler("allocs"))
	mux.Handle("/block", pprof.Handler("block"))
	mux.Handle("/goroutine", pprof.Handler("goroutine"))
	mux.Handle("/heap", pprof.Handler("heap"))
	mux.Handle("/mutex", pprof.Handler("mutex"))
	mux.Handle("/threadcreate", pprof.Handler("threadcreate"))
	return mux
}

func protectPprof(handler http.Handler, user, pass string) http.Handler {
	user = strings.TrimSpace(user)
	pass = strings.TrimSpace(pass)
	if user == "" {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 || subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", "Basic realm=restricted")
			common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
			return
		}
		handler.ServeHTTP(w, r)
	})
}
