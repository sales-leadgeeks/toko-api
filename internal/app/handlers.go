package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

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
	"github.com/noah-isme/backend-toko/internal/experiments"
	"github.com/noah-isme/backend-toko/internal/favorites"
	"github.com/noah-isme/backend-toko/internal/invoice"
	"github.com/noah-isme/backend-toko/internal/lock"
	"github.com/noah-isme/backend-toko/internal/loyalty"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/newsletter"
	"github.com/noah-isme/backend-toko/internal/notifications"
	"github.com/noah-isme/backend-toko/internal/notify"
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
	"github.com/noah-isme/backend-toko/internal/resilience"
	"github.com/noah-isme/backend-toko/internal/reviews"
	"github.com/noah-isme/backend-toko/internal/search"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/storefront"
	"github.com/noah-isme/backend-toko/internal/stream"
	"github.com/noah-isme/backend-toko/internal/support"
	"github.com/noah-isme/backend-toko/internal/user"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// handlers are the handlers of every route.
type handlers struct {
	// Account.
	Auth          *auth.Handler
	Addresses     *user.Handler
	Privacy       *privacy.Handler
	Favorites     *favorites.Handler
	Alerts        *alerts.Handler
	Notifications *notifications.Handler
	Push          *push.Handler
	Loyalty       *loyalty.Handler
	Newsletter    *newsletter.Handler
	Support       *support.Handler

	// Store.
	Storefront      *storefront.Handler
	Products        *catalog.Handler
	Campaigns       *campaign.Handler
	Reviews         *reviews.Handler
	Questions       *qa.Handler
	Search          *search.Handler
	Recommendations *recommendations.Handler
	ProductViews    *recommendations.Views
	Experiments     *experiments.Handler

	// Buying.
	Carts           *cart.Handler
	Vouchers        *voucher.Handler
	Checkout        *checkout.Handler
	CustomerOrders  *order.Handler
	OrderEvents     *order.EventsHandler
	Invoices        *invoice.Handler
	PaymentIntents  *payment.Handler
	Proofs          *payment.ProofHandler
	Payments        payment.Webhook
	Shipping        *shipping.Handler
	ShippingWebhook shipping.Webhook

	// Administration.
	Platform       *platform.Handler // returns, customers, inventory and settings
	Catalog        *admin.CatalogHandler
	Images         *admin.ImageHandler
	Bundles        *bundles.Handler
	Orders         *order.AdminHandler
	AdminOrders    *admin.OrdersHandler
	AdminAnalytics *admin.AnalyticsHandler
	AdminReports   *admin.ReportsHandler
	ListExports    *admin.ListExporter
	Analytics      *analytics.Handler
	Staff          *rbac.StaffHandler
	Notify         *notify.AdminHandler
	Queue          *queue.AdminHandler
	AuditLogs      audit.Handler
}

func (w *wiring) handlers() (*handlers, error) {
	h := &handlers{}
	images := media.New(w.Config, w.Pool, w.queries)
	personal := &privacy.Service{Pool: w.Pool, Q: w.queries, Mail: w.mail}
	h.Privacy = &privacy.Handler{Svc: personal}

	w.account(h)
	w.administration(h, images)
	for _, wire := range []func() error{
		func() error { return w.store(h, images, personal) },
		func() error { return w.buying(h) },
	} {
		if err := wire(); err != nil {
			return nil, err
		}
	}
	return h, nil
}

func (w *wiring) account(h *handlers) {
	cfg := w.Config
	points := &loyalty.Service{Q: w.queries, Pool: w.Pool, Features: cfg.Features, Stores: cfg.LoyaltyStores, StorefrontURL: cfg.PublicBaseURL}
	h.Loyalty = &loyalty.Handler{Svc: points}
	h.Auth = &auth.Handler{
		Service:               w.authn.Service,
		RefreshCookieName:     cfg.RefreshCookieName,
		RefreshCookieDomain:   cfg.RefreshCookieDomain,
		RefreshCookieSecure:   cfg.RefreshCookieSecure,
		RefreshCookieSameSite: cfg.RefreshCookieSameSite,
		LoginFailures:         &w.limits.loginFailures,
		AccountMail:           &w.limits.accountMail,
		WrongPassword:         func(r *http.Request) { w.limits.wrongPasswords.Count(r, w.limits.wrongPasswords.Config.Key(r)) },
	}
	if cfg.Features.Referrals {
		h.Auth.RecordReferral = points.RecordReferral
	}
	h.Addresses = &user.Handler{Service: user.NewService(w.Pool)}
	h.Favorites = &favorites.Handler{Svc: &favorites.Service{Q: w.queries}}
	h.Alerts = &alerts.Handler{Svc: &alerts.Service{Q: w.queries, Alerts: w.alerts}}
	h.Notifications = &notifications.Handler{Svc: w.delivery.Notifications}
	h.Push = &push.Handler{Svc: w.delivery.Push}
	h.Newsletter = &newsletter.Handler{
		Svc: &newsletter.Service{
			Q:           w.queries,
			Mail:        w.mail,
			DoubleOptIn: cfg.NewsletterDoubleOptIn,
			Key:         newsletter.UnsubscribeKey(cfg.JWTSecret),
			APIBaseURL:  cfg.APIPublicBaseURL,
		},
		AddressAttempts: func(rw http.ResponseWriter, r *http.Request, email string) bool {
			if !w.limits.newsletterAddress.Allow(rw, r, "newsletter-address:"+ratelimit.EmailKey(common.Inbox(email))) {
				return false
			}
			if !w.limits.mayMailStranger(r.Context()) {
				w.limits.strangerMail.Refuse(rw, time.Now().Add(w.limits.strangerMail.Config.Window))
				return false
			}
			return true
		},
	}

	// Open streams use the server's request slots, so they may take a quarter.
	streams := &stream.Gate{PerUser: 5, PerAddress: max(cfg.HTTPMaxInFlight/16, 1), Total: max(cfg.HTTPMaxInFlight/4, 1)}
	h.OrderEvents = &order.EventsHandler{Q: w.queries, Gate: streams, Orders: &stream.Watcher[order.State]{
		Load: order.LoadStates(w.queries), Interval: 2 * time.Second, Logger: w.Logger,
	}}
	h.Support = &support.Handler{Q: w.queries, Pool: w.Pool, Gate: streams, Tickets: &stream.Watcher[support.State]{
		Load: support.LoadStates(w.queries), Interval: time.Second, Logger: w.Logger,
	}}
}

func (w *wiring) store(h *handlers, images *media.Service, personal *privacy.Service) error {
	cfg := w.Config
	settings := catalog.ServiceConfig{
		Queries:      w.queries,
		FuzzyRunner:  catalog.PoolFuzzyRunner{Pool: w.Pool},
		Cache:        w.cache,
		DefaultPage:  cfg.CatalogDefaultPage,
		DefaultLimit: cfg.CatalogDefaultLimit,
		MaxLimit:     cfg.CatalogMaxLimit,
	}
	if cfg.Features.QuantityPricing {
		settings.PriceTiers = w.queries
	}
	if cfg.Features.Bundles {
		settings.Bundles = w.queries
	}
	products, err := catalog.NewService(settings)
	if err != nil {
		return fmt.Errorf("initialise catalog service: %w", err)
	}
	h.Products = catalog.NewHandler(catalog.HandlerConfig{Service: products})
	h.Storefront = &storefront.Handler{Q: w.queries, Features: cfg.Features, Currency: cfg.CurrencyCode}
	h.Campaigns = &campaign.Handler{Pool: w.Pool}
	h.Reviews = &reviews.Handler{
		Svc: &reviews.Service{Q: w.queries, Pool: w.Pool, Media: images},
		PhotoLimit: func(rw http.ResponseWriter, r *http.Request) error {
			err := w.limits.photos.Try(rw, r, "review-photos:"+customerOrAddress(r))
			all := w.limits.photosOfAddress
			if key := all.Config.Key(r); err == nil && key != "" {
				err = all.Try(rw, r, key)
			}
			var refused *common.AppError
			if errors.As(err, &refused) {
				refused.Message = "batas ulasan dengan foto untuk hari ini sudah tercapai; kirim ulasan tanpa foto, atau coba lagi besok"
			}
			return err
		},
	}
	h.Questions = &qa.Handler{Svc: &qa.Service{Q: w.queries, Pool: w.Pool}}

	// What visitors do is counted under a keyed hash, and only with their consent.
	consent := personal.AllowsAnalytics
	h.Search = &search.Handler{
		Limit: func(r *http.Request) bool {
			all := w.limits.searchesOfAddress
			key := all.Config.Key(r)
			return w.limits.searches.Count(r, "search-event:"+customerOrAddress(r)) && (key == "" || all.Count(r, key))
		},
		Svc: &search.Service{
			Q: w.queries, VisitorKey: []byte("search-visitor:" + cfg.JWTSecret), Consent: consent,
			TrendingFor: time.Duration(envInt("SEARCH_TRENDING_CACHE_SEC", 60)) * time.Second,
		},
	}
	h.ProductViews = &recommendations.Views{Q: w.queries, VisitorKey: []byte("product-view-visitor:" + cfg.JWTSecret), Consent: consent}
	h.Experiments = &experiments.Handler{Svc: &experiments.Service{
		Pool: w.Pool, Q: w.queries, SubjectKey: []byte("experiment-subject:" + cfg.JWTSecret), Consent: consent, Enabled: cfg.Features.Experiments,
	}}
	var recommender recommendations.Recommender = &recommendations.Signals{Q: w.queries, Consent: consent}
	if !cfg.Features.RecommendationsV2 {
		recommender, err = recommendations.NewService(recommendations.ServiceConfig{Queries: w.queries, Consent: consent})
		if err != nil {
			return fmt.Errorf("initialise recommendations service: %w", err)
		}
	}
	h.Recommendations = recommendations.NewHandler(recommendations.HandlerConfig{Service: recommender})
	return nil
}

func (w *wiring) buying(h *handlers) error {
	cfg := w.Config
	quoter, tracker, err := w.shipping()
	if err != nil {
		return err
	}
	pricer := cart.Pricer{QuantityPricing: cfg.Features.QuantityPricing, Bundles: cfg.Features.Bundles}
	h.Carts = &cart.Handler{
		Svc: &cart.Service{
			Q:                          w.queries,
			Pool:                       w.Pool,
			TTL:                        cfg.CartTTL,
			VoucherPerUserLimitDefault: cfg.VoucherPerUserLimit,
			DefaultTenantID:            w.defaultTenant,
			Pricer:                     pricer,
		},
		Quoter:   quoter,
		TaxBps:   cfg.PricingTaxRateBPS,
		Currency: cfg.CurrencyCode,
	}
	reports := &analytics.Service{Q: w.queries, R: w.Redis, TTL: cfg.AnalyticsCacheTTL, DefaultRange: cfg.AnalyticsDefaultRange, Prefix: cfg.RedisCachePrefix}
	h.Analytics = &analytics.Handler{Svc: reports}
	vouchers := &voucher.Service{Q: w.queries, DefaultPerUserLimit: cfg.VoucherPerUserLimit}
	h.Vouchers = &voucher.Handler{Q: w.queries, Svc: vouchers, Pool: w.Pool, DefaultPriority: cfg.VoucherDefaultPriority, CatalogCache: w.cache, Analytics: reports}

	providers, active := w.paymentProviders()
	intents := &payment.Service{
		Q:               w.queries,
		Pool:            w.Pool,
		Provider:        active,
		IntentTTL:       cfg.PaymentIntentTTL,
		CallbackBaseURL: cfg.PaymentCallbackBaseURL,
		Logger:          &w.Logger,
		Locker:          &lock.Locker{R: w.Redis, RetryBackoff: cfg.LockRetryBackoff},
		LockTTL:         cfg.LockTTL,
	}
	h.PaymentIntents = &payment.Handler{
		Svc: intents, Q: w.queries, Pool: w.Pool,
		BankName: cfg.PaymentBankName, BankAccountName: cfg.PaymentBankAccountName, BankAccountNumber: cfg.PaymentBankAccountNumber, QRURL: cfg.PaymentQRURL,
	}
	h.Proofs = &payment.ProofHandler{Pool: w.Pool, Q: w.queries}
	h.Payments = payment.Webhook{
		Q:            w.queries,
		Pool:         w.Pool,
		Providers:    providers,
		Replay:       w.Redis,
		ReplayTTL:    cfg.WebhookReplayTTL,
		Voucher:      vouchers,
		Events:       w.delivery.Bus,
		CatalogCache: w.cache,
		Analytics:    reports,
		Logger:       &w.Logger,
	}
	h.Platform = &platform.Handler{Pool: w.Pool, Providers: providers, Alerts: w.alerts, Cache: w.cache, Events: w.delivery.Bus}

	h.Checkout = &checkout.Handler{Svc: &checkout.Service{
		Q:                       w.queries,
		Pool:                    w.Pool,
		PaymentSvc:              intents,
		Shipping:                quoter,
		Vouchers:                vouchers,
		TaxBps:                  cfg.PricingTaxRateBPS,
		Currency:                cfg.CurrencyCode,
		Events:                  w.delivery.Bus,
		InventoryReservationTTL: cfg.PaymentIntentTTL,
		ReserveVouchers:         cfg.VoucherReserveAtCheckout,
		Pricer:                  pricer,
		RequireIdempotencyKey:   cfg.CheckoutRequireIdempotencyKey,
		MaxUnpaidOrders:         cfg.CheckoutMaxUnpaidOrders,
		MaxOrdersPerDay:         cfg.CheckoutMaxOrdersPerDay,
		Logger:                  &w.Logger,
	}}
	h.CustomerOrders = &order.Handler{Q: w.queries, Pool: w.Pool, Alerts: w.alerts, Events: w.delivery.Bus}
	h.Invoices = &invoice.Handler{Svc: &invoice.Service{Q: w.queries, Pool: w.Pool, Renderer: invoice.NewRenderer()}}

	shipments := &shipping.Service{Q: w.queries, Pool: w.Pool, Provider: tracker, Events: w.delivery.Bus}
	h.Shipping = &shipping.Handler{Svc: shipments, Q: w.queries}
	h.Orders.Shipments = shipments
	h.ShippingWebhook = shipping.Webhook{
		Svc:       shipments,
		Replay:    w.Redis,
		ReplayTTL: cfg.ShippingTrackReplayTTL,
		Secret:    cfg.ShippingWebhookSecret,
		AppEnv:    cfg.AppEnv,
		Logger:    &w.Logger,
	}
	return nil
}

// shipping picks the courier service. One Quoter prices shipping for the quote
// endpoint, the checkout draft and the checkout.
func (w *wiring) shipping() (*shipping.Quoter, shipping.Provider, error) {
	cfg := w.Config
	quoter := &shipping.Quoter{
		Origin:            cfg.ShippingOriginCode,
		DefaultWeightGram: cfg.ShippingDefaultWeightGram,
		Couriers:          cfg.ShippingCouriers,
		Cache:             w.Redis,
		CacheTTL:          cfg.ShippingQuoteCacheTTL,
	}
	switch cfg.ShippingProvider {
	case "rajaongkir-mock", "mock":
		quoter.Client = shipping.MockClient{}
		return quoter, shipping.RajaOngkirMock{}, nil
	case "rajaongkir", "":
		breaker := resilience.NewBreaker(cfg.CircuitShippingMinReq, cfg.CircuitShippingFailureRate, cfg.CircuitShippingOpenFor).
			WithTarget("shipping-rates").WithLogger(w.Logger)
		quoter.Client = shipping.RajaOngkirClient{APIKey: cfg.RajaOngkirAPIKey, BaseURL: cfg.RajaOngkirBaseURL, HTTPClient: shipping.NewRateHTTPClient(breaker)}
		return quoter, shipping.RajaOngkirTracker{APIKey: cfg.RajaOngkirAPIKey, BaseURL: cfg.RajaOngkirBaseURL}, nil
	}
	return nil, nil, fmt.Errorf("unsupported shipping provider %q", cfg.ShippingProvider)
}

// paymentProviders are all payment gateways, whose callbacks and refunds are always
// served, and the one that takes new payments. It warns when that one has no key:
// checkouts still create orders then, but no payment link.
func (w *wiring) paymentProviders() (map[string]payment.Provider, payment.Provider) {
	cfg := w.Config
	providers := payment.NewProviders(cfg, w.Logger)
	name := cfg.PaymentProvider
	if providers[name] == nil {
		w.Logger.Warn().Str("paymentProvider", name).Msg("unrecognised PAYMENT_PROVIDER, falling back to midtrans")
		name = "midtrans"
	}
	keys := map[string]string{"midtrans": cfg.MidtransServerKey, "xendit": cfg.XenditSecretKey, "stub": "none needed"}
	if strings.TrimSpace(keys[name]) == "" {
		w.Logger.Warn().Msgf("payment provider %s has no key: set %s_KEY, or PAYMENT_PROVIDER=stub for local development; "+
			"without a key POST /checkout still creates orders but payment intents fail", name,
			map[string]string{"midtrans": "MIDTRANS_SERVER", "xendit": "XENDIT_SECRET"}[name])
	}
	return providers, providers[name]
}

func (w *wiring) administration(h *handlers, images *media.Service) {
	cfg := w.Config
	h.Catalog = &admin.CatalogHandler{
		Q:      w.queries,
		Cache:  w.cache,
		Pool:   w.Pool,
		Events: w.delivery.Bus,
		// Bulk updates and imports write explicit, unsampled audit rows inside their
		// own transactions when auditing is enabled at all.
		AuditEnabled: w.audit.Enabled,
		Alerts:       w.alerts,
	}
	h.Images = &admin.ImageHandler{Pool: w.Pool, Q: w.queries, Media: images, Cache: w.cache}
	h.Bundles = &bundles.Handler{Q: w.queries, Pool: w.Pool}
	h.Orders = &order.AdminHandler{Q: w.queries, Pool: w.Pool, Events: w.delivery.Bus}
	h.AdminOrders = &admin.OrdersHandler{Q: w.queries, Pool: w.Pool}
	h.AdminAnalytics = &admin.AnalyticsHandler{Q: w.queries, Cache: w.cache}
	h.AdminReports = &admin.ReportsHandler{Q: w.queries}
	h.ListExports = &admin.ListExporter{Pool: w.Pool, Q: w.queries}
	h.Staff = &rbac.StaffHandler{Pool: w.Pool, Q: w.queries}
	if strings.TrimSpace(cfg.SMTPHost) != "" { // both need mail
		h.Staff.VerifiedOnly, h.Staff.Invite = true, h.Auth.Service.InviteStaff
	}
	h.Notify = &notify.AdminHandler{Store: w.delivery.NotifyStore, Disp: w.delivery.Webhooks}
	h.Queue = &queue.AdminHandler{
		Store:             queue.NewStore(w.Pool),
		Queue:             w.delivery.Tasks,
		PageSize:          cfg.AdminDLQPageSize,
		Logger:            w.Logger,
		VisibilityTimeout: cfg.QueueVisibilityTimeout,
	}
	h.AuditLogs = audit.Handler{Store: w.audit.Store}
}
