package app

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/noah-isme/backend-toko/internal/admin"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/health"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/reviews"
	"github.com/noah-isme/backend-toko/internal/security"
)

const defaultBodyLimit = 1 << 20

// router mounts the routes behind the middlewares every request passes.
func (w *wiring) router(h *handlers) (chi.Router, error) {
	r := chi.NewRouter()
	// Set before any route is mounted, so subrouters answer the same way.
	r.NotFound(routeNotFound)
	r.MethodNotAllowed(methodNotAllowed)

	// File uploads have a limit of their own; every other route keeps the general one.
	bodyLimits := append(admin.BodyLimitOverrides(), payment.ProofBodyLimit(), admin.ImageBodyLimit(), reviews.BodyLimit())
	w.edge(r, bodyLimits)
	w.operatorRoutes(r)

	// Outside the limits for shoppers: a burst of callbacks must not be refused, nor
	// callbacks because of a burst of visitors.
	r.Group(func(c chi.Router) {
		c.Use(w.limits.callback, w.tenant)
		w.callbackRoutes(c, h)
	})
	r.Route("/api/v1", func(v chi.Router) {
		// The global limit comes last: what one address may not send does not use it up.
		v.Use(w.limits.ip, w.limits.user, w.limits.global, w.tenant)
		w.storeRoutes(v, h)
		w.accountRoutes(v, h)
		w.buyingRoutes(v, h)
		staff := w.adminDeps(h)
		v.Route("/admin", func(a chi.Router) { registerAdminRoutes(a, staff) })
		v.Route("/analytics", func(an chi.Router) { registerAnalyticsRoutes(an, staff) })
	})

	// Fail fast if a body-limit override no longer names a mounted route
	// (e.g. the admin prefix moved): CSV imports would silently get 413.
	if err := checkBodyLimitOverrides(r, bodyLimits); err != nil {
		return nil, fmt.Errorf("body limit overrides: %w", err)
	}
	return r, nil
}

// edge installs what happens to every request before its route.
func (w *wiring) edge(r chi.Router, bodyLimits []security.BodyLimitOverride) {
	cfg := w.Config
	r.Use(obs.RequestID)
	r.Use(obs.Recoverer(w.Logger))
	r.Use(security.TrustedProxies(cfg.TrustedProxies))
	r.Use(obs.RoutePatternMiddleware)
	if w.TracingEnabled {
		r.Use(obs.TracingMiddleware)
	}
	if w.MetricsEnabled {
		buckets := obs.ParseBucketsCSV(env("OBS_METRICS_BUCKETS_MS", ""))
		r.Use(obs.HTTPObs{Metrics: obs.NewHTTPMetrics(MetricsNamespace(), buckets, nil)}.Middleware)
	}
	r.Use(obs.RequestLogger{Logger: w.Logger}.Middleware)
	// A second time, inside the metrics and the access log, so they see the 500.
	r.Use(obs.Recoverer(w.Logger))
	r.Use(security.Headers{
		Enable:                envBool("SECURITY_ENABLE_HEADERS", true),
		EnableHSTS:            envBool("SECURITY_ENABLE_HSTS", true),
		HSTSMaxAge:            envInt("SECURITY_HSTS_MAX_AGE", 31536000),
		HSTSIncludeSubdomains: envBool("SECURITY_HSTS_INCLUDE_SUBDOMAINS", true),
	}.Middleware)
	origins := strings.Join(cfg.CORSAllowedOrigins, ",")
	if strings.TrimSpace(origins) == "" {
		origins = "http://localhost:3000"
	}
	r.Use(security.AllowCORS(env("SECURITY_ALLOWED_ORIGINS", origins)))
	r.Use(security.BodyLimit{Max: int64(envPositive("SECURITY_BODY_LIMIT_BYTES", defaultBodyLimit)), Overrides: bodyLimits}.Middleware)
	// After the body was read: a client that sends it slowly holds no slot.
	r.Use(inFlight(cfg.HTTPMaxInFlight))
	if envBool("SECURITY_CSRF_ENABLED", true) {
		r.Use(security.CSRF{
			Header:         env("SECURITY_CSRF_HEADER", "X-CSRF-Token"),
			CookieDomain:   env("SECURITY_CSRF_COOKIE_DOMAIN", ""),
			CookiePath:     env("SECURITY_CSRF_COOKIE_PATH", "/"),
			CookieSecure:   envBool("SECURITY_CSRF_COOKIE_SECURE", !development(cfg)),
			CookieSameSite: envSameSite("SECURITY_CSRF_COOKIE_SAMESITE", http.SameSiteLaxMode),
			CookieMaxAge:   envPositive("SECURITY_CSRF_COOKIE_MAX_AGE_SEC", 86400),
		}.Middleware)
	}
}

// inFlight lets at most limit requests run at once. The others wait.
func inFlight(limit int) middleware {
	if limit <= 0 {
		limit = 400
	}
	slots := make(chan struct{}, limit)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				next.ServeHTTP(w, r)
			case <-r.Context().Done():
				common.JSONError(w, http.StatusRequestTimeout, "REQUEST_TIMEOUT", "the request was cancelled before it was served", nil)
			}
		})
	}
}

func (w *wiring) operatorRoutes(r chi.Router) {
	if w.MetricsEnabled {
		r.Handle("/metrics", security.BearerToken(w.Config.MetricsToken, promhttp.Handler()))
	}
	if envBool("OBS_ENABLE_PPROF", false) {
		r.Mount("/debug/pprof", protectPprof(newPprofMux(), env("SECURE_PPROF_BASIC_AUTH_USER", ""), env("SECURE_PPROF_BASIC_AUTH_PASS", "")))
	}
	ready := health.Handler{
		Checker:      readinessChecker{db: w.Pool, redis: w.Redis},
		DBTimeout:    envMillis("HEALTH_READY_DB_TIMEOUT_MS", 500),
		RedisTimeout: envMillis("HEALTH_READY_REDIS_TIMEOUT_MS", 300),
	}
	r.Get("/health/live", ready.Live)
	r.Get("/health/ready", ready.Ready)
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
