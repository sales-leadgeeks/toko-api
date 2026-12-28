package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/v2"

	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/features"
)

// Config holds application configuration loaded from the environment.
type Config struct {
	AppEnv                   string
	Port                     string
	DatabaseURL              string
	RedisURL                 string
	RedisCachePrefix         string
	QueueRedisPrefix         string
	DBMaxOpenConns           int
	DBMaxIdleConns           int
	WorkerDBMaxOpenConns     int
	WorkerDBMaxIdleConns     int
	DBConnMaxLifetime        time.Duration
	DBStatementCacheCapacity int
	// Ignored are the names of settings whose value could not be read.
	Ignored         []string
	HTTPMaxInFlight int
	// HTTPMaxPerAddress is how many requests of one address run at once; 0 is no limit. It is
	// below DBMaxOpenConns, so that one address never has all connections.
	HTTPMaxPerAddress     int
	HTTPReadHeaderTimeout time.Duration // HTTP_READ_HEADER_TIMEOUT_SEC, default 10
	HTTPReadTimeout       time.Duration // HTTP_READ_TIMEOUT_SEC, default 60
	HTTPWriteTimeout      time.Duration // HTTP_WRITE_TIMEOUT_SEC, default 90; longer than the slowest handler (a refund: 45 s)
	HTTPIdleTimeout       time.Duration // HTTP_IDLE_TIMEOUT_SEC, default 120
	JWTSecret             string
	JWTIssuer             string
	JWTAudience           string
	JWTClockSkew          time.Duration
	CORSAllowedOrigins    []string
	// TrustedProxies are the addresses that may name the client in
	// X-Forwarded-For (TRUSTED_PROXIES, comma-separated IPs or CIDRs).
	TrustedProxies []netip.Prefix
	// RateLimitExempt are addresses of own servers, such as that of the storefront, that
	// the limits for guests do not count (RATE_LIMIT_EXEMPT_ADDRESSES).
	RateLimitExempt []netip.Prefix
	// MediaStorageEnabled lets staff and customers upload images
	// (MEDIA_STORAGE_ENABLED); it needs the bucket below.
	MediaStorageEnabled bool
	MediaS3Endpoint     string // MEDIA_S3_ENDPOINT
	MediaS3Region       string // MEDIA_S3_REGION, default "auto"
	MediaS3Bucket       string // MEDIA_S3_BUCKET
	MediaS3AccessKeyID  string // MEDIA_S3_ACCESS_KEY_ID
	MediaS3SecretKey    string // MEDIA_S3_SECRET_ACCESS_KEY
	MediaPublicBaseURL  string // MEDIA_PUBLIC_BASE_URL, where browsers load the images
	// MetricsToken protects GET /metrics (METRICS_TOKEN); empty leaves it open.
	MetricsToken string
	// StaffTwoFactorEnabled lets staff protect their account with an
	// authenticator app (STAFF_2FA_ENABLED); it needs TwoFactorEncryptionKey.
	StaffTwoFactorEnabled  bool
	TwoFactorEncryptionKey string       // TWO_FACTOR_ENCRYPTION_KEY: 32 random bytes in base64
	TwoFactorIssuer        string       // TWO_FACTOR_ISSUER: the name an authenticator app shows
	Features               features.Set // the *_ENABLED switches of optional features
	// LoyaltyStores are the stores that may run a loyalty program
	// (LOYALTY_PROGRAM_STORES, comma-separated tenant ids). Empty means the default
	// store.
	LoyaltyStores             []uuid.UUID
	MarketingMaxPerWeek       int // MARKETING_MAX_PER_WEEK, see MarketingPerWeek
	MidtransServerKey         string
	MidtransBaseURL           string
	XenditSecretKey           string
	XenditCallbackToken       string
	XenditBaseURL             string
	PaymentBankName           string
	PaymentBankAccountName    string
	PaymentBankAccountNumber  string
	PaymentQRURL              string
	PaymentProvider           string
	PaymentSandbox            bool
	PaymentIntentTTL          time.Duration
	PaymentCallbackBaseURL    string
	RajaOngkirAPIKey          string
	RajaOngkirBaseURL         string
	ShippingOriginCode        string
	ShippingTrackReplayTTL    time.Duration
	ShippingProvider          string
	ShippingWebhookSecret     string        // X-Webhook-Secret for courier webhooks; unset = accepted only in development
	ShippingDefaultWeightGram int           // SHIPPING_DEFAULT_WEIGHT_GRAM, default 1000
	ShippingCouriers          []string      // SHIPPING_COURIERS, default "jne"
	ShippingQuoteCacheTTL     time.Duration // SHIPPING_QUOTE_CACHE_TTL, default 15m; 0 disables
	NotifyOnShipped           bool
	NotifyOnOutForDelivery    bool
	NotifyOnDelivered         bool
	AccessTokenTTL            time.Duration
	RefreshTokenTTL           time.Duration
	PasswordResetTTL          time.Duration
	RefreshCookieName         string
	RefreshCookieDomain       string
	RefreshCookieSecure       bool
	RefreshCookieSameSite     http.SameSite
	PublicBaseURL             string
	APIPublicBaseURL          string // API_PUBLIC_BASE_URL, where mail programs reach this API
	NewsletterDoubleOptIn     bool   // NEWSLETTER_DOUBLE_OPT_IN, new subscribers confirm their address
	CatalogDefaultPage        int
	CatalogDefaultLimit       int
	CatalogMaxLimit           int
	CatalogCacheTTL           time.Duration
	CartTTL                   time.Duration
	PricingTaxRateBPS         int
	CurrencyCode              string
	IdempotencyTTL            time.Duration
	VoucherDefaultPriority    int
	VoucherPerUserLimit       int
	// VoucherReserveAtCheckout counts a voucher use when the order is created
	// instead of when it is paid.
	VoucherReserveAtCheckout bool
	// CheckoutRequireIdempotencyKey refuses POST /checkout without an
	// Idempotency-Key header.
	CheckoutRequireIdempotencyKey bool
	// StoreSignup lets every customer open a store. Otherwise platform administrators do.
	StoreSignup bool
	// CheckoutMaxUnpaidOrders limits the orders of one customer that hold stock; 0 is no limit.
	CheckoutMaxUnpaidOrders int
	// CheckoutMaxOrdersPerDay limits the orders of one customer in 24 hours; 0 is no limit.
	CheckoutMaxOrdersPerDay   int
	AnalyticsCacheTTL         time.Duration
	AnalyticsDefaultRange     int
	NotifyEmailEnabled        bool
	NotifyEmailFrom           string
	NotifyEmailTopics         map[string]bool
	SMTPHost                  string
	SMTPPort                  int
	SMTPUsername              string
	SMTPPassword              string
	SMTPFrom                  string
	SMTPImplicitTLS           bool
	SMTPAllowInsecureTLS      bool
	SMTPTimeout               time.Duration
	WebhookDeliveryEnabled    bool
	WebhookDefaultMaxAttempts int
	WebhookBackoffBaseSec     int
	WebhookRequestTimeout     time.Duration
	WebhookAllowInsecureTLS   bool
	// WebhookAllowPrivateTargets lets webhooks reach loopback and private
	// addresses (WEBHOOK_ALLOW_PRIVATE_TARGETS); on in development only.
	WebhookAllowPrivateTargets bool
	WebhookReplayTTL           time.Duration
	CircuitPaymentMinReq       int
	CircuitPaymentFailureRate  float64
	CircuitPaymentOpenFor      time.Duration
	CircuitShippingMinReq      int
	CircuitShippingFailureRate float64
	CircuitShippingOpenFor     time.Duration
	CircuitWebhookMinReq       int
	CircuitWebhookFailureRate  float64
	CircuitWebhookOpenFor      time.Duration
	RetryBase                  time.Duration
	RetryMaxAttempts           int
	RetryJitterPercent         float64
	OutboundTimeout            time.Duration
	QueueVisibilityTimeout     time.Duration
	QueueMaxAttempts           int
	QueueBackoffBase           time.Duration
	QueueBackoffJitter         float64
	// QueueDLQRetention keeps failed tasks this long; zero keeps them.
	QueueDLQRetention       time.Duration
	QueueConcurrencyWebhook int
	QueueConcurrencyEmail   int
	LockTTL                 time.Duration
	LockRetryBackoff        time.Duration
	WorkerShutdownGrace     time.Duration
	WorkerHeartbeatInterval time.Duration
	WorkerJobSoftDeadline   time.Duration
	WorkerMetricsAddr       string        // WORKER_METRICS_ADDR, default 127.0.0.1:8081; "off" disables the listener
	APIMaxShutdownGrace     time.Duration // API_MAX_SHUTDOWN_GRACE_SEC, default 30: longer than one payment provider call (15 s)
	APIShutdownDrain        time.Duration // API_SHUTDOWN_DRAIN_SEC, default 5 (0 in development)
	AdminDLQPageSize        int
	ProductSalesRefresh     time.Duration // worker recompute interval for product_sales (popularity sort); 0 disables

	// JobsConfig holds the worker's periodic job settings (internal/jobs).
	JobsConfig

	// Web push (VAPID). Push is disabled unless both keys are set.
	PushVAPIDPublicKey          string
	PushVAPIDPrivateKey         string
	PushVAPIDSubject            string
	PushTTL                     time.Duration
	PushEndpointAllowedHosts    []string
	PushMaxSubscriptionsPerUser int
	QueueConcurrencyPush        int

	// Outbox relay (cmd/worker) re-dispatching undelivered domain events.
	OutboxRelayInterval    time.Duration
	OutboxRelayMinAge      time.Duration
	OutboxRelayMaxAge      time.Duration
	OutboxRelayMaxAttempts int
}

// DefaultPushEndpointAllowedHosts lists the push services browsers use today.
// Entries starting with "." match any subdomain.
var DefaultPushEndpointAllowedHosts = []string{
	"fcm.googleapis.com",
	".push.services.mozilla.com",
	".notify.windows.com",
	"web.push.apple.com",
	".push.apple.com",
}

// Load reads configuration from environment variables and optional .env files.
func Load() (*Config, error) {
	fileErr := LoadFile()
	cfg, err := load()
	if fileErr != nil {
		if err != nil {
			return nil, fmt.Errorf("%w; %w", err, fileErr)
		}
		cfg.Ignored = append(cfg.Ignored, ".env")
	}
	return cfg, err
}

// LoadFile puts the settings of the file .env into the environment, if there is one. The
// error does not repeat the line, which can hold a password.
func LoadFile() error {
	if err := godotenv.Load(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("the file .env cannot be read and is ignored as a whole: look for an unclosed quote or a line without =")
	}
	return nil
}

func load() (*Config, error) {
	k := &source{Koanf: koanf.New(".")}
	if err := k.Load(env.Provider("", ".", func(s string) string { return s }), nil); err != nil {
		return nil, fmt.Errorf("load env: %w", err)
	}

	catalogTTL := parsePositiveIntAllowZero(k, "REDIS_CACHE_TTL_CATALOG_SEC", 0)
	if catalogTTL <= 0 {
		catalogTTL = parsePositiveInt(k, "CATALOG_CACHE_TTL_SEC", 120)
	}
	analyticsTTL := parsePositiveIntAllowZero(k, "REDIS_CACHE_TTL_ANALYTICS_SEC", 0)
	if analyticsTTL <= 0 {
		analyticsTTL = parsePositiveIntAllowZero(k, "ANALYTICS_CACHE_TTL_SEC", 120)
	}

	retryBaseMs := parsePositiveIntAllowZero(k, "RETRY_BASE_MS", 200)
	queueBackoffBaseMs := parsePositiveIntAllowZero(k, "QUEUE_BACKOFF_BASE_MS", 0)
	if queueBackoffBaseMs <= 0 {
		queueBackoffBaseMs = retryBaseMs
	}
	queueJitter := parseFloatAllowZero(k, "QUEUE_BACKOFF_JITTER_PCT", 0)
	if queueJitter <= 0 {
		queueJitter = parseFloatAllowZero(k, "RETRY_JITTER_PCT", 0.2)
	}

	cfg := &Config{
		AppEnv:                   valueOrDefault(k.String("APP_ENV"), "development"),
		Port:                     valueOrDefault(k.String("PORT"), "8080"),
		DatabaseURL:              k.String("DATABASE_URL"),
		RedisURL:                 k.String("REDIS_URL"),
		RedisCachePrefix:         strings.TrimSpace(valueOrDefault(k.String("REDIS_CACHE_PREFIX"), "cache")),
		QueueRedisPrefix:         strings.TrimSpace(valueOrDefault(k.String("QUEUE_REDIS_PREFIX"), "q")),
		DBMaxOpenConns:           parsePositiveIntAllowZero(k, "DB_MAX_OPEN_CONNS", 5),
		DBMaxIdleConns:           parsePositiveIntAllowZero(k, "DB_MAX_IDLE_CONNS", 1),
		WorkerDBMaxOpenConns:     parsePositiveIntAllowZero(k, "WORKER_DB_MAX_OPEN_CONNS", 2),
		WorkerDBMaxIdleConns:     parsePositiveIntAllowZero(k, "WORKER_DB_MAX_IDLE_CONNS", 1),
		DBConnMaxLifetime:        time.Duration(parsePositiveIntAllowZero(k, "DB_CONN_MAX_LIFETIME_MIN", 30)) * time.Minute,
		DBStatementCacheCapacity: parsePositiveIntAllowZero(k, "DB_STATEMENT_CACHE_CAPACITY", 256),
		HTTPMaxInFlight:          parsePositiveIntAllowZero(k, "HTTP_MAX_INFLIGHT", 400),
		HTTPMaxPerAddress:        parsePositiveIntAllowZero(k, "HTTP_MAX_PER_ADDRESS", 4),
		HTTPReadHeaderTimeout:    time.Duration(parsePositiveIntAllowZero(k, "HTTP_READ_HEADER_TIMEOUT_SEC", 10)) * time.Second,
		HTTPReadTimeout:          time.Duration(parsePositiveIntAllowZero(k, "HTTP_READ_TIMEOUT_SEC", 60)) * time.Second,
		HTTPWriteTimeout:         time.Duration(parsePositiveIntAllowZero(k, "HTTP_WRITE_TIMEOUT_SEC", 90)) * time.Second,
		HTTPIdleTimeout:          time.Duration(parsePositiveIntAllowZero(k, "HTTP_IDLE_TIMEOUT_SEC", 120)) * time.Second,
		JWTSecret:                k.String("JWT_SECRET"),
		JWTIssuer:                strings.TrimSpace(valueOrDefault(k.String("JWT_ISSUER"), "backend-toko")),
		JWTAudience:              strings.TrimSpace(valueOrDefault(k.String("JWT_AUDIENCE"), "toko-frontend")),
		JWTClockSkew:             time.Duration(parsePositiveIntAllowZero(k, "JWT_CLOCK_SKEW_SEC", 60)) * time.Second,
		CORSAllowedOrigins:       splitAndTrim(k.String("CORS_ALLOWED_ORIGINS")),
		MediaStorageEnabled:      parseBool(k, "MEDIA_STORAGE_ENABLED"),
		MediaS3Endpoint:          strings.TrimSpace(k.String("MEDIA_S3_ENDPOINT")),
		MediaS3Region:            strings.TrimSpace(valueOrDefault(k.String("MEDIA_S3_REGION"), "auto")),
		MediaS3Bucket:            strings.TrimSpace(k.String("MEDIA_S3_BUCKET")),
		MediaS3AccessKeyID:       strings.TrimSpace(k.String("MEDIA_S3_ACCESS_KEY_ID")),
		MediaS3SecretKey:         strings.TrimSpace(k.String("MEDIA_S3_SECRET_ACCESS_KEY")),
		MediaPublicBaseURL:       strings.TrimSpace(k.String("MEDIA_PUBLIC_BASE_URL")),
		MetricsToken:             strings.TrimSpace(k.String("METRICS_TOKEN")),
		StaffTwoFactorEnabled:    parseBool(k, "STAFF_2FA_ENABLED"),
		TwoFactorEncryptionKey:   strings.TrimSpace(k.String("TWO_FACTOR_ENCRYPTION_KEY")),
		TwoFactorIssuer:          strings.TrimSpace(valueOrDefault(k.String("TWO_FACTOR_ISSUER"), "Toko")),
		MarketingMaxPerWeek:      max(parsePositiveInt(k, "MARKETING_MAX_PER_WEEK", 3), 1),
		Features: features.Set{
			MediaUploads:      parseBool(k, "MEDIA_STORAGE_ENABLED"),
			OrderEvents:       parseBool(k, "ORDER_EVENTS_ENABLED"),
			SupportChat:       parseBool(k, "SUPPORT_CHAT_ENABLED"),
			RecommendationsV2: parseBool(k, "RECOMMENDATIONS_V2_ENABLED"),
			Experiments:       parseBool(k, "EXPERIMENTS_ENABLED"),
			CartReminders:     parseBool(k, "CART_REMINDERS_ENABLED"),
			LoyaltyProgram:    parseBool(k, "LOYALTY_PROGRAM_ENABLED"),
			Referrals:         parseBool(k, "REFERRALS_ENABLED") && parseBool(k, "LOYALTY_PROGRAM_ENABLED"),
			Bundles:           parseBool(k, "BUNDLES_ENABLED"),
			QuantityPricing:   parseBool(k, "QUANTITY_PRICING_ENABLED"),
			StaffTwoFactor:    parseBool(k, "STAFF_2FA_ENABLED"),

			NewsletterDoubleOptIn: parseBool(k, "NEWSLETTER_DOUBLE_OPT_IN"),
		},
		MidtransServerKey:        k.String("MIDTRANS_SERVER_KEY"),
		MidtransBaseURL:          strings.TrimSpace(k.String("MIDTRANS_BASE_URL")),
		XenditSecretKey:          k.String("XENDIT_SECRET_KEY"),
		XenditCallbackToken:      k.String("XENDIT_CALLBACK_TOKEN"),
		XenditBaseURL:            strings.TrimSpace(k.String("XENDIT_BASE_URL")),
		PaymentBankName:          strings.TrimSpace(k.String("PAYMENT_BANK_NAME")),
		PaymentBankAccountName:   strings.TrimSpace(k.String("PAYMENT_BANK_ACCOUNT_NAME")),
		PaymentBankAccountNumber: strings.TrimSpace(k.String("PAYMENT_BANK_ACCOUNT_NUMBER")),
		PaymentQRURL:             strings.TrimSpace(k.String("PAYMENT_QR_URL")),
		PaymentProvider:          strings.ToLower(valueOrDefault(k.String("PAYMENT_PROVIDER"), "midtrans")),
		PaymentSandbox:           parseBool(k, "PAYMENT_SANDBOX"),
		PaymentIntentTTL:         time.Duration(parsePositiveInt(k, "PAYMENT_INTENT_EXPIRES_MIN", 15)) * time.Minute,
		PaymentCallbackBaseURL:   strings.TrimSpace(k.String("PAYMENT_CALLBACK_BASE_URL")),
		RajaOngkirAPIKey:         k.String("RAJAONGKIR_API_KEY"),
		RajaOngkirBaseURL:        strings.TrimSpace(k.String("RAJAONGKIR_BASE_URL")),
		ShippingOriginCode:       valueOrDefault(k.String("SHIPPING_ORIGIN_CODE"), ""),
		ShippingTrackReplayTTL:   time.Duration(parsePositiveInt(k, "SHIPPING_TRACK_REPLAY_TTL_SEC", 600)) * time.Second,
		ShippingProvider:         strings.ToLower(valueOrDefault(k.String("SHIPPING_PROVIDER"), "rajaongkir")),
		ShippingWebhookSecret:    strings.TrimSpace(k.String("SHIPPING_WEBHOOK_SECRET")),
		NotifyOnShipped:          parseBoolWithDefault(k, "NOTIFY_ON_SHIPPED", true),
		NotifyOnOutForDelivery:   parseBoolWithDefault(k, "NOTIFY_ON_OUT_FOR_DELIVERY", true),
		NotifyOnDelivered:        parseBoolWithDefault(k, "NOTIFY_ON_DELIVERED", true),
		AccessTokenTTL:           parseDuration(k, "ACCESS_TOKEN_TTL", "15m"),
		RefreshTokenTTL:          parseDuration(k, "REFRESH_TOKEN_TTL", "720h"),
		PasswordResetTTL:         parseDuration(k, "PASSWORD_RESET_TTL", "1h"),
		RefreshCookieName:        valueOrDefault(k.String("REFRESH_COOKIE_NAME"), "rt"),
		RefreshCookieDomain:      strings.TrimSpace(k.String("REFRESH_COOKIE_DOMAIN")),
		RefreshCookieSecure:      parseBool(k, "REFRESH_COOKIE_SECURE"),
		RefreshCookieSameSite:    parseSameSite(k.String("REFRESH_COOKIE_SAMESITE")),
		PublicBaseURL:            strings.TrimSpace(k.String("PUBLIC_BASE_URL")),
		APIPublicBaseURL:         strings.TrimRight(strings.TrimSpace(k.String("API_PUBLIC_BASE_URL")), "/"),
		NewsletterDoubleOptIn:    parseBoolWithDefault(k, "NEWSLETTER_DOUBLE_OPT_IN", false),
		CatalogDefaultPage:       parsePositiveInt(k, "CATALOG_DEFAULT_PAGE", 1),
		CatalogDefaultLimit:      parsePositiveInt(k, "CATALOG_DEFAULT_LIMIT", 20),
		CatalogMaxLimit:          parsePositiveInt(k, "CATALOG_MAX_LIMIT", 100),
		CatalogCacheTTL:          time.Duration(catalogTTL) * time.Second,
		CartTTL:                  time.Duration(parsePositiveInt(k, "CART_TTL_HOURS", 168)) * time.Hour,
		PricingTaxRateBPS:        parsePositiveIntAllowZero(k, "PRICING_TAX_RATE_BPS", 1100),
		CurrencyCode:             valueOrDefault(k.String("CURRENCY_CODE"), "IDR"),
		IdempotencyTTL:           time.Duration(parsePositiveInt(k, "IDEMPOTENCY_TTL_SEC", 600)) * time.Second,
		VoucherDefaultPriority:   parsePositiveIntAllowZero(k, "VOUCHER_DEFAULT_PRIORITY", 100),
		VoucherPerUserLimit:      parsePositiveIntAllowZero(k, "VOUCHER_PER_USER_LIMIT_DEFAULT", 1),

		VoucherReserveAtCheckout:      parseBool(k, "VOUCHER_RESERVE_AT_CHECKOUT"),
		CheckoutRequireIdempotencyKey: parseBool(k, "CHECKOUT_REQUIRE_IDEMPOTENCY_KEY"),
		StoreSignup:                   parseBool(k, "STORE_SIGNUP_ENABLED"),
		CheckoutMaxOrdersPerDay:       parsePositiveIntAllowZero(k, "CHECKOUT_MAX_ORDERS_PER_DAY", 20),
		CheckoutMaxUnpaidOrders:       parsePositiveIntAllowZero(k, "CHECKOUT_MAX_UNPAID_ORDERS", 5),
		AnalyticsCacheTTL:             time.Duration(analyticsTTL) * time.Second,
		AnalyticsDefaultRange:         parsePositiveIntAllowZero(k, "ANALYTICS_DEFAULT_RANGE_DAYS", 30),
		NotifyEmailEnabled:            parseBoolWithDefault(k, "NOTIFY_EMAIL_ENABLED", true),
		NotifyEmailFrom:               valueOrDefault(k.String("NOTIFY_FROM_EMAIL"), "no-reply@toko.local"),
		NotifyEmailTopics:             parseTopicToggles(k, "NOTIFY_EMAIL_TOPIC_", true),
		SMTPHost:                      strings.TrimSpace(k.String("SMTP_HOST")),
		SMTPPort:                      parsePositiveInt(k, "SMTP_PORT", 587),
		SMTPUsername:                  k.String("SMTP_USERNAME"),
		SMTPPassword:                  k.String("SMTP_PASSWORD"),
		// Falls back to NOTIFY_FROM_EMAIL so a deployment only has to set the
		// sender address once.
		SMTPFrom:                   valueOrDefault(k.String("SMTP_FROM"), valueOrDefault(k.String("NOTIFY_FROM_EMAIL"), "no-reply@toko.local")),
		SMTPImplicitTLS:            parseBool(k, "SMTP_IMPLICIT_TLS"),
		SMTPAllowInsecureTLS:       parseBool(k, "SMTP_ALLOW_INSECURE_TLS"),
		SMTPTimeout:                time.Duration(parsePositiveInt(k, "SMTP_TIMEOUT_SEC", 10)) * time.Second,
		WebhookDeliveryEnabled:     parseBoolWithDefault(k, "WEBHOOK_DELIVERY_ENABLED", true),
		WebhookDefaultMaxAttempts:  parsePositiveIntAllowZero(k, "WEBHOOK_DEFAULT_MAX_ATTEMPTS", 6),
		WebhookBackoffBaseSec:      parsePositiveIntAllowZero(k, "WEBHOOK_BACKOFF_BASE_SEC", 5),
		WebhookRequestTimeout:      time.Duration(parsePositiveIntAllowZero(k, "WEBHOOK_REQUEST_TIMEOUT_MS", 5000)) * time.Millisecond,
		WebhookAllowInsecureTLS:    parseBool(k, "WEBHOOK_ALLOW_INSECURE_TLS"),
		WebhookAllowPrivateTargets: parseBoolWithDefault(k, "WEBHOOK_ALLOW_PRIVATE_TARGETS", strings.EqualFold(strings.TrimSpace(valueOrDefault(k.String("APP_ENV"), "development")), "development")),
		WebhookReplayTTL:           time.Duration(parsePositiveIntAllowZero(k, "WEBHOOK_REPLAY_TTL_SEC", 600)) * time.Second,
		CircuitPaymentMinReq:       parsePositiveIntAllowZero(k, "CB_PAYMENT_MIN_REQUESTS", 20),
		CircuitPaymentFailureRate:  parseFloatAllowZero(k, "CB_PAYMENT_FAILURE_RATE_THRESHOLD", 0.5),
		CircuitPaymentOpenFor:      time.Duration(parsePositiveIntAllowZero(k, "CB_PAYMENT_OPEN_SEC", 30)) * time.Second,
		CircuitShippingMinReq:      parsePositiveIntAllowZero(k, "CB_SHIPPING_MIN_REQUESTS", 20),
		CircuitShippingFailureRate: parseFloatAllowZero(k, "CB_SHIPPING_FAILURE_RATE_THRESHOLD", 0.5),
		CircuitShippingOpenFor:     time.Duration(parsePositiveIntAllowZero(k, "CB_SHIPPING_OPEN_SEC", 30)) * time.Second,
		CircuitWebhookMinReq:       parsePositiveIntAllowZero(k, "CB_WEBHOOK_MIN_REQUESTS", 5),
		CircuitWebhookFailureRate:  parseFloatAllowZero(k, "CB_WEBHOOK_FAILURE_RATE_THRESHOLD", 0.5),
		CircuitWebhookOpenFor:      time.Duration(parsePositiveIntAllowZero(k, "CB_WEBHOOK_OPEN_SEC", 30)) * time.Second,
		RetryBase:                  time.Duration(retryBaseMs) * time.Millisecond,
		RetryMaxAttempts:           parsePositiveIntAllowZero(k, "RETRY_MAX_ATTEMPTS", 5),
		RetryJitterPercent:         parseFloatAllowZero(k, "RETRY_JITTER_PCT", 0.2),
		OutboundTimeout:            time.Duration(parsePositiveIntAllowZero(k, "OUTBOUND_TIMEOUT_MS", 5000)) * time.Millisecond,
		QueueVisibilityTimeout:     time.Duration(parsePositiveIntAllowZero(k, "QUEUE_VISIBILITY_TIMEOUT_SEC", 60)) * time.Second,
		QueueMaxAttempts:           parsePositiveIntAllowZero(k, "QUEUE_MAX_ATTEMPTS", 8),
		QueueBackoffBase:           time.Duration(queueBackoffBaseMs) * time.Millisecond,
		QueueBackoffJitter:         queueJitter,
		QueueDLQRetention:          time.Duration(parsePositiveIntAllowZero(k, "QUEUE_DLQ_RETENTION_DAYS", 90)) * 24 * time.Hour,
		QueueConcurrencyWebhook:    parsePositiveIntAllowZero(k, "QUEUE_CONCURRENCY_WEBHOOK", 16),
		QueueConcurrencyEmail:      parsePositiveIntAllowZero(k, "QUEUE_CONCURRENCY_EMAIL", 8),
		LockTTL:                    time.Duration(parsePositiveIntAllowZero(k, "LOCK_TTL_SEC", 45)) * time.Second,
		LockRetryBackoff:           time.Duration(parsePositiveIntAllowZero(k, "LOCK_RETRY_MS", 80)) * time.Millisecond,
		WorkerShutdownGrace:        time.Duration(parsePositiveIntAllowZero(k, "WORKER_SHUTDOWN_GRACE_SEC", 25)) * time.Second,
		WorkerHeartbeatInterval:    time.Duration(parsePositiveIntAllowZero(k, "WORKER_HEARTBEAT_SEC", 5)) * time.Second,
		WorkerJobSoftDeadline:      time.Duration(parsePositiveIntAllowZero(k, "WORKER_JOB_SOFT_DEADLINE_SEC", 20)) * time.Second,
		WorkerMetricsAddr:          strings.TrimSpace(valueOrDefault(k.String("WORKER_METRICS_ADDR"), "127.0.0.1:8081")),
		APIMaxShutdownGrace:        time.Duration(parsePositiveIntAllowZero(k, "API_MAX_SHUTDOWN_GRACE_SEC", 30)) * time.Second,
		AdminDLQPageSize:           parsePositiveIntAllowZero(k, "ADMIN_DLQ_PAGE_SIZE", 50),
		ProductSalesRefresh:        time.Duration(parsePositiveIntAllowZero(k, "PRODUCT_SALES_REFRESH_SEC", 300)) * time.Second,

		PushVAPIDPublicKey:          strings.TrimSpace(k.String("PUSH_VAPID_PUBLIC_KEY")),
		PushVAPIDPrivateKey:         strings.TrimSpace(k.String("PUSH_VAPID_PRIVATE_KEY")),
		PushTTL:                     time.Duration(parsePositiveIntAllowZero(k, "PUSH_TTL_SEC", 86400)) * time.Second,
		PushEndpointAllowedHosts:    splitAndTrim(strings.ToLower(k.String("PUSH_ENDPOINT_ALLOWED_HOSTS"))),
		PushMaxSubscriptionsPerUser: parsePositiveIntAllowZero(k, "PUSH_MAX_SUBSCRIPTIONS_PER_USER", 10),
		QueueConcurrencyPush:        parsePositiveIntAllowZero(k, "QUEUE_CONCURRENCY_PUSH", 4),
		OutboxRelayInterval:         time.Duration(parsePositiveIntAllowZero(k, "OUTBOX_RELAY_INTERVAL_SEC", 15)) * time.Second,
		OutboxRelayMinAge:           time.Duration(parsePositiveIntAllowZero(k, "OUTBOX_RELAY_MIN_AGE_SEC", 30)) * time.Second,
		OutboxRelayMaxAge:           time.Duration(parsePositiveIntAllowZero(k, "OUTBOX_RELAY_MAX_AGE_SEC", 86400)) * time.Second,
		OutboxRelayMaxAttempts:      parsePositiveIntAllowZero(k, "OUTBOX_RELAY_MAX_ATTEMPTS", 10),

		// Server-side shipping quotes (shipping.Quoter), shared by the quote
		// endpoint, the checkout draft and the checkout. The client's
		// weightGram is ignored; goods without a weight use SHIPPING_DEFAULT_WEIGHT_GRAM.
		// SHIPPING_COURIERS is the comma-separated courier allow-list.
		// SHIPPING_QUOTE_CACHE_TTL is a Go duration ("0" disables the cache).
		ShippingDefaultWeightGram: parsePositiveInt(k, "SHIPPING_DEFAULT_WEIGHT_GRAM", 1000),
		ShippingCouriers:          parseCouriers(k.String("SHIPPING_COURIERS")),
		ShippingQuoteCacheTTL:     parseDuration(k, "SHIPPING_QUOTE_CACHE_TTL", "15m"),
	}
	if cfg.APIMaxShutdownGrace <= 0 {
		cfg.APIMaxShutdownGrace = 30 * time.Second
	}
	drain := 5
	if strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "development") {
		drain = 0 // no load balancer, and restarts should be quick
	}
	cfg.APIShutdownDrain = time.Duration(parsePositiveIntAllowZero(k, "API_SHUTDOWN_DRAIN_SEC", drain)) * time.Second
	cfg.ShippingProvider = resolveShippingProvider(cfg.AppEnv, cfg.ShippingProvider, cfg.RajaOngkirAPIKey)
	cfg.JobsConfig = loadJobsConfig(k)
	exempt, err := parseAddresses("RATE_LIMIT_EXEMPT_ADDRESSES", k.String("RATE_LIMIT_EXEMPT_ADDRESSES"))
	if err != nil {
		return nil, err
	}
	cfg.RateLimitExempt = exempt
	trusted, err := parseAddresses("TRUSTED_PROXIES", valueOrDefault(k.String("TRUSTED_PROXIES"), DefaultTrustedProxies))
	if err != nil {
		return nil, err
	}
	cfg.TrustedProxies = trusted
	for _, id := range splitAndTrim(valueOrDefault(k.String("LOYALTY_PROGRAM_STORES"), k.String("TENANT_DEFAULT_ID"))) {
		store, err := uuid.Parse(id)
		if err != nil {
			return nil, fmt.Errorf("LOYALTY_PROGRAM_STORES: %q is not a tenant id", id)
		}
		cfg.LoyaltyStores = append(cfg.LoyaltyStores, store)
	}

	// LOCK_TTL_SEC=0 parses as 0, which Locker treats as "pick a default";
	// keep the documented 45 s instead of a silent 30 s.
	if cfg.LockTTL <= 0 {
		cfg.LockTTL = 45 * time.Second
	}
	if cfg.VoucherDefaultPriority <= 0 {
		cfg.VoucherDefaultPriority = 100
	}
	if cfg.VoucherPerUserLimit < 0 {
		cfg.VoucherPerUserLimit = 0
	}
	if cfg.AnalyticsDefaultRange <= 0 {
		cfg.AnalyticsDefaultRange = 30
	}

	if cfg.WebhookDefaultMaxAttempts <= 0 {
		cfg.WebhookDefaultMaxAttempts = 6
	}
	if cfg.WebhookBackoffBaseSec <= 0 {
		cfg.WebhookBackoffBaseSec = 5
	}
	if cfg.CircuitWebhookMinReq <= 0 {
		cfg.CircuitWebhookMinReq = 5
	}
	if cfg.CircuitWebhookFailureRate <= 0 {
		cfg.CircuitWebhookFailureRate = 0.5
	}
	if cfg.CircuitWebhookOpenFor <= 0 {
		cfg.CircuitWebhookOpenFor = 30 * time.Second
	}
	if cfg.CircuitPaymentFailureRate <= 0 {
		cfg.CircuitPaymentFailureRate = 0.5
	}
	if cfg.CircuitPaymentMinReq <= 0 {
		cfg.CircuitPaymentMinReq = 20
	}
	if cfg.CircuitPaymentOpenFor <= 0 {
		cfg.CircuitPaymentOpenFor = 30 * time.Second
	}
	if cfg.CircuitShippingFailureRate <= 0 {
		cfg.CircuitShippingFailureRate = 0.5
	}
	if cfg.CircuitShippingMinReq <= 0 {
		cfg.CircuitShippingMinReq = 20
	}
	if cfg.CircuitShippingOpenFor <= 0 {
		cfg.CircuitShippingOpenFor = 30 * time.Second
	}
	if cfg.QueueConcurrencyWebhook <= 0 {
		cfg.QueueConcurrencyWebhook = 1
	}
	if cfg.QueueConcurrencyEmail <= 0 {
		cfg.QueueConcurrencyEmail = 1
	}
	if cfg.QueueMaxAttempts <= 0 {
		cfg.QueueMaxAttempts = 8
	}
	if cfg.QueueBackoffBase <= 0 {
		cfg.QueueBackoffBase = cfg.RetryBase
	}
	if cfg.QueueBackoffJitter <= 0 {
		cfg.QueueBackoffJitter = cfg.RetryJitterPercent
	}
	if cfg.WorkerHeartbeatInterval <= 0 {
		cfg.WorkerHeartbeatInterval = 5 * time.Second
	}
	if cfg.WorkerJobSoftDeadline <= 0 {
		cfg.WorkerJobSoftDeadline = cfg.QueueVisibilityTimeout / 2
		if cfg.WorkerJobSoftDeadline <= 0 {
			cfg.WorkerJobSoftDeadline = 20 * time.Second
		}
	}
	if cfg.AdminDLQPageSize <= 0 {
		cfg.AdminDLQPageSize = 50
	}
	if cfg.NotifyEmailTopics == nil {
		cfg.NotifyEmailTopics = parseTopicToggles(k, "NOTIFY_EMAIL_TOPIC_", true)
	}

	if cfg.ShippingOriginCode == "" {
		cfg.ShippingOriginCode = "KOTA_KEDIRI"
	}

	if cfg.CatalogDefaultPage < 1 {
		cfg.CatalogDefaultPage = 1
	}
	if cfg.CatalogMaxLimit < 1 {
		cfg.CatalogMaxLimit = 100
	}
	if cfg.CatalogDefaultLimit < 1 {
		cfg.CatalogDefaultLimit = 20
	}
	if cfg.CatalogDefaultLimit > cfg.CatalogMaxLimit {
		cfg.CatalogDefaultLimit = cfg.CatalogMaxLimit
	}

	if cfg.RefreshCookieSameSite == http.SameSiteDefaultMode {
		cfg.RefreshCookieSameSite = http.SameSiteLaxMode
	}
	if strings.TrimSpace(cfg.RefreshCookieName) == "" {
		cfg.RefreshCookieName = "rt"
	}
	if cfg.PublicBaseURL != "" {
		cfg.PublicBaseURL = strings.TrimRight(cfg.PublicBaseURL, "/")
	}
	if cfg.PaymentCallbackBaseURL != "" {
		cfg.PaymentCallbackBaseURL = strings.TrimRight(cfg.PaymentCallbackBaseURL, "/")
	}
	if cfg.MidtransBaseURL == "" {
		if cfg.PaymentSandbox {
			cfg.MidtransBaseURL = "https://app.sandbox.midtrans.com"
		} else {
			cfg.MidtransBaseURL = "https://app.midtrans.com"
		}
	}
	if cfg.XenditBaseURL == "" {
		cfg.XenditBaseURL = "https://api.xendit.co"
	}

	if cfg.CurrencyCode == "" {
		cfg.CurrencyCode = "IDR"
	}

	if cfg.DBMaxOpenConns <= 0 {
		cfg.DBMaxOpenConns = 5
	}
	if cfg.DBMaxIdleConns <= 0 {
		cfg.DBMaxIdleConns = 1
	}
	if cfg.DBMaxIdleConns > cfg.DBMaxOpenConns {
		cfg.DBMaxIdleConns = cfg.DBMaxOpenConns
	}

	if cfg.WorkerDBMaxOpenConns <= 0 {
		cfg.WorkerDBMaxOpenConns = 2
	}
	if cfg.WorkerDBMaxIdleConns <= 0 {
		cfg.WorkerDBMaxIdleConns = 1
	}
	if cfg.WorkerDBMaxIdleConns > cfg.WorkerDBMaxOpenConns {
		cfg.WorkerDBMaxIdleConns = cfg.WorkerDBMaxOpenConns
	}
	if cfg.DBConnMaxLifetime <= 0 {
		cfg.DBConnMaxLifetime = 30 * time.Minute
	}
	if cfg.DBStatementCacheCapacity < 0 {
		cfg.DBStatementCacheCapacity = 0
	}
	if cfg.HTTPMaxInFlight <= 0 {
		cfg.HTTPMaxInFlight = 400
	}
	if cfg.RedisCachePrefix == "" {
		cfg.RedisCachePrefix = "cache"
	}
	if cfg.CatalogCacheTTL <= 0 {
		cfg.CatalogCacheTTL = 120 * time.Second
	}
	if cfg.AnalyticsCacheTTL <= 0 {
		cfg.AnalyticsCacheTTL = 120 * time.Second
	}

	if err := applyPushDefaults(cfg, k.String("PUSH_VAPID_SUBJECT")); err != nil {
		return nil, err
	}

	if cfg.DatabaseURL == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	if cfg.RedisURL == "" {
		return nil, errors.New("REDIS_URL is required")
	}
	if cfg.JWTSecret == "" {
		return nil, errors.New("JWT_SECRET is required")
	}
	if err := validateMedia(cfg); err != nil {
		return nil, err
	}
	if err := validateProduction(cfg); err != nil {
		return nil, err
	}

	cfg.Ignored = k.ignored
	return cfg, nil
}

// ValidateAPI checks settings only the HTTP API needs. cmd/api calls it after
// Load and refuses to start on an error. It is separate from Load because
// cmd/worker and the tools share the environment but receive no provider
// callbacks: a missing callback token must not stop order expiry or email.
func (c *Config) ValidateAPI() error {
	if c.PaymentProvider == "xendit" && strings.TrimSpace(c.XenditCallbackToken) == "" {
		return errors.New("XENDIT_CALLBACK_TOKEN is required when PAYMENT_PROVIDER=xendit: set it to the callback verification token of the Xendit dashboard (docs/OPERATOR_TODO.md OP-03)")
	}
	if _, err := c.TwoFactorKey(); err != nil && (c.StaffTwoFactorEnabled || c.TwoFactorEncryptionKey != "") {
		return err
	}
	return nil
}

// TwoFactorKey decodes TWO_FACTOR_ENCRYPTION_KEY.
func (c *Config) TwoFactorKey() ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(c.TwoFactorEncryptionKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("TWO_FACTOR_ENCRYPTION_KEY must be 32 random bytes in base64: openssl rand -base64 32 (docs/OPERATOR_TODO.md OP-09)")
	}
	return key, nil
}

// DefaultTrustedProxies covers a reverse proxy or tunnel on the same machine.
const DefaultTrustedProxies = "127.0.0.0/8,::1/128"

func parseAddresses(name, value string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, item := range splitAndTrim(value) {
		if strings.EqualFold(item, "none") {
			return nil, nil
		}
		if addr, err := netip.ParseAddr(item); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not an IP address or CIDR", name, item)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

// PushEnabled reports whether web push is configured (both VAPID keys set).
func (c *Config) PushEnabled() bool {
	return c != nil && c.PushVAPIDPublicKey != "" && c.PushVAPIDPrivateKey != ""
}

// applyPushDefaults validates the web push and outbox relay settings and fills
// in defaults. Missing VAPID keys are not an error (push is simply disabled);
// exactly one key is, because it can only be a mistake.
func applyPushDefaults(cfg *Config, rawSubject string) error {
	if (cfg.PushVAPIDPublicKey == "") != (cfg.PushVAPIDPrivateKey == "") {
		return errors.New("PUSH_VAPID_PUBLIC_KEY and PUSH_VAPID_PRIVATE_KEY must be set together (or both left empty to disable web push)")
	}
	if cfg.PushEnabled() {
		if err := validateVAPIDKeys(cfg.PushVAPIDPublicKey, cfg.PushVAPIDPrivateKey); err != nil {
			return err
		}
	}
	if strings.TrimSpace(rawSubject) == "" {
		rawSubject = cfg.NotifyEmailFrom
	}
	subject, err := normalizeVAPIDSubject(rawSubject)
	if err != nil {
		if cfg.PushEnabled() {
			return err
		}
		// Push is disabled; a bad default (e.g. NOTIFY_FROM_EMAIL) must not
		// stop the app from booting.
		subject = ""
	}
	cfg.PushVAPIDSubject = subject
	if cfg.PushTTL <= 0 {
		cfg.PushTTL = 24 * time.Hour
	}
	if len(cfg.PushEndpointAllowedHosts) == 0 {
		cfg.PushEndpointAllowedHosts = append([]string(nil), DefaultPushEndpointAllowedHosts...)
	}
	if cfg.PushMaxSubscriptionsPerUser <= 0 {
		cfg.PushMaxSubscriptionsPerUser = 1
	}
	if cfg.QueueConcurrencyPush <= 0 {
		cfg.QueueConcurrencyPush = 1
	}
	if cfg.OutboxRelayInterval <= 0 {
		cfg.OutboxRelayInterval = 15 * time.Second
	}
	if cfg.OutboxRelayMinAge <= 0 {
		cfg.OutboxRelayMinAge = 30 * time.Second
	}
	if cfg.OutboxRelayMaxAge <= 0 {
		cfg.OutboxRelayMaxAge = 24 * time.Hour
	}
	if cfg.OutboxRelayMaxAttempts <= 0 {
		cfg.OutboxRelayMaxAttempts = 10
	}
	return nil
}

// normalizeVAPIDSubject returns the VAPID "sub" claim as exactly one of
// "mailto:<addr>" or "https://...". Accepted inputs: "addr", "mailto:addr" (any
// case) and "https://...".
func normalizeVAPIDSubject(raw string) (string, error) {
	errInvalid := errors.New("PUSH_VAPID_SUBJECT must be an email address, mailto: URL or https URL")
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errInvalid
	}
	if isHTTPSURL(value) {
		return value, nil
	}
	if len(value) >= len("mailto:") && strings.EqualFold(value[:len("mailto:")], "mailto:") {
		value = value[len("mailto:"):]
	}
	if strings.ContainsAny(value, " \t:/") {
		return "", errInvalid
	}
	at := strings.Index(value, "@")
	if at <= 0 || at == len(value)-1 || strings.Count(value, "@") != 1 {
		return "", errInvalid
	}
	return "mailto:" + value, nil
}

// resolveShippingProvider keeps local development independent of external
// shipping credentials. The fallback is intentionally limited to development;
// production validation rejects mock providers instead of silently using one.
func resolveShippingProvider(appEnv, provider, apiKey string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		provider = "rajaongkir"
	}
	if strings.EqualFold(strings.TrimSpace(appEnv), "development") && provider == "rajaongkir" && strings.TrimSpace(apiKey) == "" {
		return "rajaongkir-mock"
	}
	return provider
}

func validateMedia(cfg *Config) error {
	if !cfg.MediaStorageEnabled {
		return nil
	}
	for _, setting := range []struct {
		name string
		ok   bool
	}{
		{"MEDIA_S3_ENDPOINT", isHTTPURL(cfg.MediaS3Endpoint)},
		{"MEDIA_S3_BUCKET", cfg.MediaS3Bucket != ""},
		{"MEDIA_S3_ACCESS_KEY_ID", cfg.MediaS3AccessKeyID != ""},
		{"MEDIA_S3_SECRET_ACCESS_KEY", cfg.MediaS3SecretKey != ""},
		{"MEDIA_PUBLIC_BASE_URL", isHTTPURL(cfg.MediaPublicBaseURL)},
	} {
		if !setting.ok {
			return fmt.Errorf("MEDIA_STORAGE_ENABLED=true needs a valid %s (docs/OPERATOR_TODO.md OP-14)", setting.name)
		}
	}
	return nil
}

func isHTTPURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Hostname() != ""
}

func validateProduction(cfg *Config) error {
	if !strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "production") {
		return nil
	}

	if len([]byte(cfg.JWTSecret)) < 32 || strings.EqualFold(strings.TrimSpace(cfg.JWTSecret), "change-me") {
		return errors.New("production JWT_SECRET must be a random value of at least 32 bytes")
	}
	if !cfg.RefreshCookieSecure {
		return errors.New("production REFRESH_COOKIE_SECURE must be true")
	}
	if cfg.PaymentSandbox {
		return errors.New("production PAYMENT_SANDBOX must be false")
	}
	if cfg.SMTPAllowInsecureTLS {
		return errors.New("production SMTP_ALLOW_INSECURE_TLS must be false")
	}
	if on, _ := Switch(os.Getenv("OBS_ENABLE_PPROF")); on && (strings.TrimSpace(os.Getenv("SECURE_PPROF_BASIC_AUTH_USER")) == "" || strings.TrimSpace(os.Getenv("SECURE_PPROF_BASIC_AUTH_PASS")) == "") {
		return errors.New("production pprof requires SECURE_PPROF_BASIC_AUTH_USER and SECURE_PPROF_BASIC_AUTH_PASS")
	}
	if cfg.NotifyEmailEnabled && strings.TrimSpace(cfg.SMTPHost) == "" {
		return errors.New("production SMTP_HOST is required when transactional email is enabled")
	}
	if !isHTTPSURL(cfg.PublicBaseURL) {
		return errors.New("production PUBLIC_BASE_URL must be an https URL")
	}

	origins := cfg.CORSAllowedOrigins
	if override := splitAndTrim(os.Getenv("SECURITY_ALLOWED_ORIGINS")); len(override) > 0 {
		origins = override
	}
	if len(origins) == 0 {
		return errors.New("production CORS_ALLOWED_ORIGINS or SECURITY_ALLOWED_ORIGINS is required")
	}
	for _, origin := range origins {
		if origin == "*" || !isHTTPSOrigin(origin) {
			return fmt.Errorf("production CORS origin must be an https origin, got %q", origin)
		}
	}

	switch cfg.PaymentProvider {
	case "midtrans":
		if strings.TrimSpace(cfg.MidtransServerKey) == "" {
			return errors.New("production MIDTRANS_SERVER_KEY is required for the midtrans provider")
		}
	case "xendit":
		if strings.TrimSpace(cfg.XenditSecretKey) == "" {
			return errors.New("production XENDIT_SECRET_KEY is required for the xendit provider")
		}
	default:
		return fmt.Errorf("unsupported production payment provider %q", cfg.PaymentProvider)
	}

	if cfg.ShippingProvider != "rajaongkir" {
		return fmt.Errorf("unsupported production shipping provider %q", cfg.ShippingProvider)
	}
	if strings.TrimSpace(cfg.RajaOngkirAPIKey) == "" {
		return errors.New("production RAJAONGKIR_API_KEY is required")
	}
	return nil
}

func isHTTPSURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != ""
}

func isHTTPSOrigin(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == ""
}

// HTTPAddr returns the address the HTTP server should bind to.
func (c *Config) HTTPAddr() string {
	port := strings.TrimSpace(c.Port)
	if port == "" {
		port = "8080"
	}
	if strings.HasPrefix(port, ":") {
		return port
	}
	return ":" + port
}

func splitAndTrim(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func parseTopicToggles(k *source, prefix string, fallback bool) map[string]bool {
	topics := events.DefaultTopics()
	toggles := make(map[string]bool, len(topics))
	for _, topic := range topics {
		key := prefix + strings.ToUpper(strings.ReplaceAll(topic, ".", "_"))
		toggles[topic] = parseBoolWithDefault(k, key, fallback)
	}
	return toggles
}

// parseCouriers lower-cases a comma-separated courier list; empty means "jne".
func parseCouriers(value string) []string {
	var out []string
	for _, c := range splitAndTrim(value) {
		out = append(out, strings.ToLower(c))
	}
	if len(out) == 0 {
		return []string{"jne"}
	}
	return out
}

func valueOrDefault(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

// source is the environment. ignored are the settings whose value could not be read, so
// that the default is used.
type source struct {
	*koanf.Koanf
	ignored []string
}

// read returns what parse makes of a setting, or fallback when it is not set or parse
// does not accept it.
func read[T any](k *source, key string, fallback T, parse func(string) (T, bool)) T {
	value := strings.TrimSpace(k.String(key))
	if value == "" {
		return fallback
	}
	parsed, ok := parse(value)
	if !ok {
		k.ignored = append(k.ignored, key)
		return fallback
	}
	return parsed
}

func parseDuration(k *source, key, fallback string) time.Duration {
	base, _ := time.ParseDuration(fallback)
	return read(k, key, base, func(value string) (time.Duration, bool) {
		d, err := time.ParseDuration(value)
		return d, err == nil
	})
}

func parsePositiveInt(k *source, key string, fallback int) int {
	return read(k, key, fallback, func(value string) (int, bool) {
		n, err := strconv.Atoi(value)
		return n, err == nil && n > 0
	})
}

func parsePositiveIntAllowZero(k *source, key string, fallback int) int {
	return read(k, key, fallback, func(value string) (int, bool) {
		n, err := strconv.Atoi(value)
		return n, err == nil && n >= 0
	})
}

func parseBool(k *source, key string) bool { return parseBoolWithDefault(k, key, false) }

// parseBoolWithDefault takes what it does not know as off, also when the default is on.
func parseBoolWithDefault(k *source, key string, fallback bool) bool {
	return read(k, key, fallback, func(value string) (bool, bool) {
		on, known := Switch(value)
		if !known {
			k.ignored = append(k.ignored, key)
		}
		return on, true
	})
}

// Switch reads the value of a setting that is on or off.
func Switch(value string) (on, known bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "true", "yes", "on":
		return true, true
	case "0", "f", "false", "no", "off":
		return false, true
	}
	return false, false
}

func parseFloatAllowZero(k *source, key string, fallback float64) float64 {
	return read(k, key, fallback, func(value string) (float64, bool) {
		f, err := strconv.ParseFloat(value, 64)
		return f, err == nil && f >= 0
	})
}

func parseSameSite(value string) http.SameSite {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	case "lax":
		return http.SameSiteLaxMode
	default:
		return http.SameSiteDefaultMode
	}
}

// LoadForTests allows tests to override environment variables without touching the real environment.
func LoadForTests(env map[string]string) (*Config, error) {
	original := make(map[string]string, len(env))
	for key := range env {
		original[key] = os.Getenv(key)
		if err := setEnvVar(key, env[key]); err != nil {
			return nil, err
		}
	}
	cfg, err := Load()
	restoreErr := restoreEnv(original)
	if err != nil {
		return nil, err
	}
	return cfg, restoreErr
}

func setEnvVar(key, value string) error {
	if value == "" {
		return os.Unsetenv(key)
	}
	return os.Setenv(key, value)
}

func restoreEnv(values map[string]string) error {
	var errs []string
	for key, value := range values {
		if err := setEnvVar(key, value); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", key, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("restore env: %s", strings.Join(errs, "; "))
	}
	return nil
}

// alertMailsPerWeek is how many alert mails a customer gets in seven days without cart
// reminders. A customer can make goods come back by cancelling an order.
const alertMailsPerWeek = 10

// MarketingPerWeek is how many cart reminders and alert mails a customer gets in
// seven days.
func (c *Config) MarketingPerWeek() int {
	if !c.Features.CartReminders {
		return max(c.MarketingMaxPerWeek, alertMailsPerWeek)
	}
	return c.MarketingMaxPerWeek
}
