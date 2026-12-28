package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/alerts"
	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/auth"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/mail"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// Deps are the connections and process-wide settings New builds on. The caller owns
// the pool and the Redis client.
type Deps struct {
	Config         *config.Config
	Logger         zerolog.Logger
	Pool           *pgxpool.Pool
	Redis          *redis.Client
	Mailer         common.EmailSender
	MetricsEnabled bool
	TracingEnabled bool
}

// API is the wired HTTP API: the router and the background runners that the
// caller starts and stops together with the server.
type API struct {
	Router     chi.Router
	Alerts     *alerts.Runner
	AlertsMail *alerts.Runner
	// Background is work requests have started and not waited for.
	Background *common.Background
}

// wiring is what the modules of the API share.
type wiring struct {
	Deps
	queries       *dbgen.Queries
	cache         *catalog.Cache
	background    *common.Background
	mail          *mail.Mailer
	delivery      *Delivery
	alerts        *alerts.Runner
	alertsMail    *alerts.Runner
	audit         *audit.Service
	defaultTenant pgtype.UUID

	authn  auth.Middleware
	limits limits
	idem   common.Idem
	// tenant finds the store of a request, membership checks that the signed-in
	// user belongs to it.
	tenant     middleware
	membership middleware
}

// New wires every service and handler and mounts all routes. It starts nothing: ctx
// only bounds the lookups made while wiring.
func New(ctx context.Context, d Deps) (*API, error) {
	w, err := newWiring(ctx, d)
	if err != nil {
		return nil, err
	}
	h, err := w.handlers()
	if err != nil {
		return nil, err
	}
	router, err := w.router(h)
	if err != nil {
		return nil, err
	}
	return &API{Router: router, Alerts: w.alerts, AlertsMail: w.alertsMail, Background: w.background}, nil
}

func newWiring(ctx context.Context, d Deps) (*wiring, error) {
	cfg, queries := d.Config, dbgen.New(d.Pool)
	background := &common.Background{Logger: d.Logger}
	w := &wiring{
		Deps:       d,
		queries:    queries,
		cache:      catalog.NewCache(d.Redis, cfg.CatalogCacheTTL, cfg.RedisCachePrefix),
		background: background,
		delivery:   NewDelivery(cfg, queries, d.Redis, d.Logger),
		idem:       common.Idem{R: d.Redis, TTL: cfg.IdempotencyTTL, Logger: &d.Logger, OnFailOpen: obs.IncIdempotencyFailOpen},
		membership: rbac.RequireMembership(queries),
	}
	id, err := DefaultTenant(ctx, d.Pool)
	if err != nil {
		return nil, err
	}
	w.defaultTenant = id
	w.mail = &mail.Mailer{Sender: d.Mailer, Stores: queries, Home: id, BaseURL: cfg.PublicBaseURL, Background: background.Go}
	w.alerts, w.alertsMail = w.alertRunners()

	sampling := min(max(envFloat("AUDIT_SAMPLING_RATE", 1.0), 0), 1)
	w.audit = &audit.Service{Store: queries, Enabled: envBool("AUDIT_ENABLED", true) && sampling > 0, SamplingRate: sampling}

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
		Mail:            w.mail,
		MayMail:         func(ctx context.Context, template, to string) bool { return w.limits.mayMailLink(ctx, template, to) },

		RefuseSamplePassword: !development(cfg),
	})
	if err != nil {
		return nil, fmt.Errorf("initialise auth service: %w", err)
	}
	if !development(cfg) {
		if n, err := auth.EndSampleSessions(ctx, d.Pool); err != nil {
			return nil, fmt.Errorf("end sample sessions: %w", err)
		} else if n > 0 {
			d.Logger.Error().Int("accounts", n).Msg("accounts of the sample data cannot sign in here; replace them with your own (docs/OPERATOR_TODO.md OP-30)")
		}
	}
	w.authn = auth.Middleware{Service: authService}
	w.limits = newLimits(d.Redis, w.authn, cfg.RateLimitExempt, d.Logger)

	baseDomain := "localhost"
	if base, err := url.Parse(cfg.PublicBaseURL); err == nil && base.Hostname() != "" {
		baseDomain = base.Hostname()
	}
	stores := tenant.NewResolver("X-Tenant-ID", baseDomain, id.String())
	stores.Lookup = storeBySlug(d.Pool)
	stores.Failed = func(w http.ResponseWriter, r *http.Request, err error) {
		common.WriteError(w, r, err, "find the store")
	}
	w.tenant = stores.Middleware
	return w, nil
}

// DefaultTenant is the store of a request that names none: TENANT_DEFAULT_ID, or the
// row with the slug "default", which migration 000018 creates with a random id.
func DefaultTenant(ctx context.Context, pool *pgxpool.Pool) (id pgtype.UUID, err error) {
	if configured := env("TENANT_DEFAULT_ID", ""); configured != "" {
		id, ok := common.ParseUUID(configured)
		if !ok {
			return id, fmt.Errorf("TENANT_DEFAULT_ID %q is not a UUID", configured)
		}
		return id, nil
	}
	row, err := pool.Query(ctx, `SELECT id FROM tenants WHERE slug = 'default'`)
	if err == nil {
		id, err = pgx.CollectExactlyOneRow(row, pgx.RowTo[pgtype.UUID])
	}
	if err != nil {
		return id, fmt.Errorf("look up default tenant (slug='default'): %w", err)
	}
	return id, nil
}

func storeBySlug(pool *pgxpool.Pool) tenant.Lookup {
	return func(ctx context.Context, slug string) (string, error) {
		var id string
		err := pool.QueryRow(ctx, `SELECT id::text FROM tenants WHERE slug = $1`, slug).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("look up store by slug: %w", err)
		}
		return id, nil
	}
}
