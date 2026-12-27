package jobs

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/lock"
	"github.com/noah-isme/backend-toko/internal/loyalty"
	"github.com/noah-isme/backend-toko/internal/marketing"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/recommendations"
	"github.com/noah-isme/backend-toko/internal/resilience"
	"github.com/noah-isme/backend-toko/internal/search"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/stockalert"
)

// Deps are the worker's shared dependencies.
type Deps struct {
	Cfg     *config.Config
	Pool    *pgxpool.Pool
	Queries *dbgen.Queries
	Redis   *redis.Client
	Logger  *zerolog.Logger
	// Events is the worker's domain event bus (cmd/worker builds the same one
	// the outbox relay uses), so job events reach email, push and in-app
	// notifications through the queues like every other emitter.
	Events *events.Bus
}

// trackingJitter is the error-backoff jitter for carrier calls.
const trackingJitter = 0.2

// Names lists the jobs New schedules.
func Names() []string {
	return []string{CheckoutExpiryJobName, ShipmentTrackingJobName, SearchAlertsJobName, LowStockJobName, CartRemindersJobName, LoyaltyJobName, RecommendationPairsJobName, HousekeepingJobName}
}

// New builds the periodic job runner with the jobs of Names.
func New(d Deps) (*Runner, error) {
	if d.Cfg == nil || d.Pool == nil || d.Queries == nil || d.Redis == nil {
		return nil, fmt.Errorf("jobs: config, pool, queries and redis are required")
	}
	cfg := d.Cfg
	logger := d.Logger
	if logger == nil {
		nop := zerolog.Nop()
		logger = &nop
	}
	provider, err := trackingProvider(cfg)
	if err != nil {
		return nil, err
	}
	breaker := resilience.NewBreaker(cfg.CircuitShippingMinReq, cfg.CircuitShippingFailureRate, cfg.CircuitShippingOpenFor).
		WithTarget("shipping-track").
		WithLogger(*logger)
	shipSvc := &shipping.Service{
		Q:        d.Queries,
		Provider: provider,
		// Mail stays nil: shipment emails come only from the event path
		// (EmailNotifier -> email-delivery queue), as in cmd/api. Setting it
		// would send each one twice.
		Mail:                   nil,
		NotifyOnShipped:        cfg.NotifyOnShipped,
		NotifyOnOutForDelivery: cfg.NotifyOnOutForDelivery,
		NotifyOnDelivered:      cfg.NotifyOnDelivered,
		Events:                 d.Events,
	}
	expiry := &CheckoutExpiryJob{
		Pool:        d.Pool,
		Q:           d.Queries,
		Events:      d.Events,
		FallbackTTL: cfg.PaymentIntentTTL,
		Grace:       cfg.JobCheckoutExpiryGrace,
		SilentAfter: cfg.JobCheckoutExpirySilentAfter,
		ProofHold:   cfg.JobCheckoutProofHold,
		BatchSize:   cfg.JobBatchSize,
		Logger:      logger,
	}
	tracking := &ShipmentTrackingJob{
		Q:               d.Queries,
		Svc:             shipSvc,
		Provider:        BreakerProvider{Inner: provider, Breaker: breaker},
		BatchSize:       cfg.JobBatchSize,
		MaxCallsPerTick: cfg.ShipmentTrackMaxCallsPerTick,
		MaxAttempts:     cfg.ShipmentTrackMaxAttempts,
		MaxAgeDays:      cfg.ShipmentTrackMaxAgeDays,
		BackoffBase:     cfg.ShipmentTrackBackoffBase,
		BackoffMax:      cfg.ShipmentTrackBackoffMax,
		SilentAfter:     cfg.ShipmentTrackSilentAfter,
		Jitter:          trackingJitter,
		Logger:          logger,
	}
	searchAlerts := &SearchAlertsJob{Alerts: &search.Alerts{
		Pool: d.Pool, Q: d.Queries, CheckEvery: cfg.JobSearchAlertsInterval / 2, BatchSize: cfg.JobBatchSize, Logger: logger,
	}}
	return &Runner{
		Locker:    lock.Locker{R: d.Redis, RetryBackoff: cfg.LockRetryBackoff},
		LockTTL:   cfg.JobLockTTL,
		Heartbeat: cfg.WorkerHeartbeatInterval,
		Logger:    logger,
		Jobs: []Spec{
			{Job: expiry, Interval: cfg.JobCheckoutExpiryInterval},
			{Job: tracking, Interval: cfg.JobShipmentTrackingInterval},
			{Job: searchAlerts, Interval: cfg.JobSearchAlertsInterval},
			{Job: &LowStockJob{Alerts: &stockalert.Alerts{Pool: d.Pool, Q: d.Queries}}, Interval: cfg.JobLowStockInterval},
			{Job: &CartRemindersJob{Enabled: cfg.Features.CartReminders, Reminders: &marketing.Reminders{
				Pool: d.Pool, Q: d.Queries, Events: d.Events, After: cfg.CartReminderAfter, PerWeek: cfg.MarketingPerWeek(),
			}}, Interval: cfg.JobCartRemindersInterval},
			{Job: &LoyaltyJob{Points: &loyalty.Service{Pool: d.Pool, Q: d.Queries, Features: cfg.Features, Stores: cfg.LoyaltyStores}}, Interval: cfg.JobLoyaltyInterval},
			{Job: &RecommendationPairsJob{
				Pairs: &recommendations.Pairs{Pool: d.Pool, Q: d.Queries}, Enabled: cfg.Features.RecommendationsV2,
			}, Interval: cfg.JobRecommendationsInterval},
			{Job: &HousekeepingJob{Q: d.Queries, AuditRetention: cfg.AuditLogRetention, Media: media.New(cfg, d.Pool, d.Queries)}, Interval: cfg.JobHousekeepingInterval},
		},
	}, nil
}

// trackingProvider mirrors the shipping provider selection in cmd/api.
func trackingProvider(cfg *config.Config) (shipping.Provider, error) {
	switch cfg.ShippingProvider {
	case "rajaongkir-mock", "mock":
		return shipping.RajaOngkirMock{}, nil
	case "rajaongkir", "":
		return shipping.RajaOngkirTracker{APIKey: cfg.RajaOngkirAPIKey, BaseURL: cfg.RajaOngkirBaseURL}, nil
	default:
		return nil, fmt.Errorf("jobs: unsupported shipping provider %q", cfg.ShippingProvider)
	}
}
