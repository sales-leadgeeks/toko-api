package app

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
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
		v.Use(w.limits.ip, w.limits.user, w.limits.staff, w.limits.global, w.tenant)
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
	var busy prometheus.Gauge
	if w.MetricsEnabled {
		buckets := obs.ParseBucketsCSV(env("OBS_METRICS_BUCKETS_MS", ""))
		metrics := obs.NewHTTPMetrics(MetricsNamespace(), buckets, nil)
		busy = metrics.InFlight
		r.Use(obs.HTTPObs{Metrics: metrics}.Middleware)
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
	body := security.BodyLimit{Max: int64(envPositive("SECURITY_BODY_LIMIT_BYTES", defaultBodyLimit)), Overrides: bodyLimits}
	r.Use(body.Middleware)
	// After the body was read: a client that sends it slowly holds no slot.
	r.Use(inFlight(cfg.HTTPMaxInFlight, cfg.HTTPMaxPerAddress, busy, body.Streams, w.limits.own))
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

// maxTransfersPerAddress keeps one client from taking all slots for transfers.
const maxTransfersPerAddress = 8

// inFlight lets at most limit requests run at once. The others wait. How long uploads and
// large answers take is up to the client, so they have slots of their own, a quarter of the
// others, and never hold up the shop. Health checks need no slot. Other answers are sent
// after the slot was given back. Of one address, perAddress requests run at once.
// busy counts the slots in use, without those for transfers.
func inFlight(limit, perAddress int, busy prometheus.Gauge, upload, own func(*http.Request) bool) middleware {
	if limit <= 0 {
		limit = 400
	}
	slots, transfers := make(chan struct{}, limit), make(chan struct{}, max(limit/4, 1))
	if busy == nil {
		busy = prometheus.NewGauge(prometheus.GaugeOpts{})
	}
	open := counter{open: map[string]int{}}
	lines := turns{most: perAddress, lines: map[string]*line{}}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/health/") {
				next.ServeHTTP(w, r)
				return
			}
			slots, from, transfer, most := slots, address(r), upload(r), maxTransfersPerAddress
			if own(r) {
				most = cap(transfers)
			}
			if transfer {
				if !open.add(from, most) {
					tooManyTransfers(w)
					return
				}
				slots = transfers
			}
			defer func() {
				if transfer {
					open.done(from)
				}
			}()
			leave := func() {}
			if perAddress > 0 && !transfer && !own(r) && !takesNoTurn(r) {
				var ok bool
				if leave, ok = lines.take(r.Context(), from); !ok {
					tooManyAtOnce(w, "too many requests at once, please try again later")
					return
				}
				defer func() { leave() }()
				r = r.WithContext(common.WithTurn(r.Context(), leave))
			}
			select {
			case slots <- struct{}{}:
				if !transfer {
					busy.Inc()
				}
				held := &heldAnswer{ResponseWriter: w, large: func() bool {
					// Only a request that changes nothing can be refused after its work is done.
					harmless := r.Method == http.MethodGet || r.Method == http.MethodHead
					if transfer {
						return true
					}
					if !open.add(from, most) {
						return !harmless
					}
					select {
					case transfers <- struct{}{}:
						<-slots
						busy.Dec()
						slots, transfer = transfers, true
						leave()
						return true
					default:
						open.done(from)
						return !harmless
					}
				}}
				func() {
					defer func() {
						<-slots
						if !transfer {
							busy.Dec()
						}
					}()
					next.ServeHTTP(held, r)
				}()
				leave()
				_ = held.send() // the client is gone when this fails
			case <-r.Context().Done():
				common.JSONError(w, http.StatusRequestTimeout, "REQUEST_TIMEOUT", "the request was cancelled before it was served", nil)
			}
		})
	}
}

func tooManyTransfers(w http.ResponseWriter) {
	tooManyAtOnce(w, "too many uploads or downloads at once, please try again later")
}

// counter counts what is open per key.
type counter struct {
	mu   sync.Mutex
	open map[string]int
}

func (c *counter) add(key string, limit int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open[key] >= limit {
		return false
	}
	c.open[key]++
	return true
}

func (c *counter) done(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open[key]--; c.open[key] <= 0 {
		delete(c.open, key)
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
