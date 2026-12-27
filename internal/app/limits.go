package app

import (
	"errors"
	"net/http"
	"strings"
	"time"

	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/auth"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

type middleware = func(http.Handler) http.Handler

// limits are the rate limits of the API. Each is set by RATE_LIMIT_<NAME>_MAX and
// RATE_LIMIT_<NAME>_WINDOW_SEC.
type limits struct {
	global, ip, user middleware // every request passes these three

	login       middleware
	newsletter  middleware
	pushTest    middleware // one request sends a push to every device of the user
	vote        middleware // helpful votes on reviews and questions
	productView middleware
	exposure    middleware

	// Guessing one account's password from many addresses.
	loginAccount ratelimit.Handler
	// Filling one person's inbox from many addresses.
	newsletterAddress ratelimit.Handler
}

func newLimits(client *redis.Client, caller auth.Middleware, logger zerolog.Logger) limits {
	limiter := ratelimit.Limiter{Client: client, Prefix: env("RATE_LIMIT_REDIS_PREFIX", "rl:")}
	limit := func(name string, limitMax, windowSec int, key func(*http.Request) string) ratelimit.Handler {
		return ratelimit.Handler{
			Limiter: limiter,
			Config: ratelimit.Config{
				Key:    key,
				Window: time.Duration(envInt(name+"_WINDOW_SEC", windowSec)) * time.Second,
				Max:    envInt(name+"_MAX", limitMax),
			},
			OnError: func(err error) {
				// The breaker logs that it opened; one more line per request adds nothing.
				if err != nil && !errors.Is(err, resilience.ErrOpenCircuit) {
					logger.Error().Err(err).Msg("rate limiter failure")
				}
			},
		}
	}
	return limits{
		global: limit("RATE_LIMIT_GLOBAL", 1200, 60, func(*http.Request) string { return "global" }).Middleware,
		ip:     limit("RATE_LIMIT_IP", 240, 60, func(r *http.Request) string { return "ip:" + address(r) }).Middleware,
		user: limit("RATE_LIMIT_USER", 120, 60, func(r *http.Request) string {
			// This limiter runs before the routes check the token.
			if userID := caller.CallerID(r); userID != "" {
				return "user:" + userID
			}
			return "anon:" + address(r)
		}).Middleware,

		login:      limit("RATE_LIMIT_LOGIN", 10, 300, func(r *http.Request) string { return "login:" + address(r) }).Middleware,
		newsletter: limit("RATE_LIMIT_NEWSLETTER", 30, 300, func(r *http.Request) string { return "newsletter:" + address(r) }).Middleware,
		pushTest: limit("RATE_LIMIT_PUSH_TEST", 5, 60, func(r *http.Request) string {
			return "push-test:" + customerOrAddress(r)
		}).Middleware,
		vote: limit("RATE_LIMIT_VOTE", 30, 60, func(r *http.Request) string {
			userID, _ := common.UserID(r.Context())
			return "vote:user:" + userID
		}).Middleware,
		productView: limit("RATE_LIMIT_PRODUCT_VIEW", 60, 60, func(r *http.Request) string { return "product-view:" + customerOrAddress(r) }).Middleware,
		exposure:    limit("RATE_LIMIT_EXPOSURE", 60, 60, func(r *http.Request) string { return "exposure:" + customerOrAddress(r) }).Middleware,

		loginAccount:      limit("RATE_LIMIT_LOGIN_ACCOUNT", 20, 900, nil),
		newsletterAddress: limit("RATE_LIMIT_NEWSLETTER_ADDRESS", 5, 3600, nil),
	}
}

// byEmail limits what one request may do to an email address. The address is stored
// as a fingerprint.
func byEmail(limit ratelimit.Handler, prefix string) func(http.ResponseWriter, *http.Request, string) bool {
	return func(w http.ResponseWriter, r *http.Request, email string) bool {
		return limit.Allow(w, r, prefix+common.Fingerprint(strings.ToLower(strings.TrimSpace(email))))
	}
}

func address(r *http.Request) string {
	if ip := common.ClientIP(r); ip != "" {
		return ip
	}
	return "unknown"
}

// customerOrAddress names who sends a request, behind Authenticate.
func customerOrAddress(r *http.Request) string {
	if userID, ok := common.UserID(r.Context()); ok && userID != "" {
		return "user:" + userID
	}
	return "ip:" + address(r)
}
