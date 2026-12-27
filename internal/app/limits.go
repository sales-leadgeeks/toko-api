package app

import (
	"errors"
	"net/http"
	"net/netip"
	"slices"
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

	callback    middleware // of payment providers and couriers, per address
	login       middleware
	register    middleware
	newsletter  middleware
	pushTest    middleware // one request sends a push to every device of the user
	vote        middleware // helpful votes on reviews and questions
	productView middleware
	exposure    middleware
	writing     middleware // support messages and product questions of one customer
	quote       middleware // shipping quotes, which the courier service counts

	// Guessing one account's password from many addresses. More than one address may
	// try, so that nobody can lock an account from a single one.
	loginFailures ratelimit.Handler
	// Links to reset a password or confirm an address, per address.
	accountMail ratelimit.Handler
	// Filling one person's inbox from many addresses.
	newsletterAddress ratelimit.Handler
	// Mail to addresses nobody has confirmed, all together: a flood of it must not use up
	// the mail account, which also sends the mail about orders.
	strangerMail ratelimit.Handler
}

func (l limits) mayMailStranger(r *http.Request) bool {
	return l.strangerMail.Count(r, "stranger-mail")
}

// newLimits builds the limits. The addresses in exempt have none of the first three as
// guests: the server of the storefront asks for everybody from one address.
func newLimits(client *redis.Client, caller auth.Middleware, exempt []netip.Prefix, logger zerolog.Logger) limits {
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
	known := func(r *http.Request) bool {
		from, err := netip.ParseAddr(common.ClientIP(r))
		return err == nil && slices.ContainsFunc(exempt, func(p netip.Prefix) bool { return p.Contains(from.Unmap()) })
	}
	return limits{
		// Guests only: many addresses together must not lock customers and staff out, who
		// have their own limits, nor keep them from signing in.
		global: limit("RATE_LIMIT_GLOBAL", 12000, 60, func(r *http.Request) string {
			if strings.HasPrefix(r.URL.Path, "/api/v1/auth/") || known(r) || caller.CallerID(r) != "" {
				return ""
			}
			return "global"
		}).Middleware,
		ip: limit("RATE_LIMIT_IP", 240, 60, func(r *http.Request) string {
			if known(r) {
				return ""
			}
			return "ip:" + address(r)
		}).Middleware,
		user: limit("RATE_LIMIT_USER", 120, 60, func(r *http.Request) string {
			// This limiter runs before the routes check the token.
			if userID := caller.CallerID(r); userID != "" {
				return "user:" + userID
			}
			if known(r) {
				return ""
			}
			return "anon:" + address(r)
		}).Middleware,

		callback:   limit("RATE_LIMIT_CALLBACK", 3000, 60, func(r *http.Request) string { return "callback:" + address(r) }).Middleware,
		login:      limit("RATE_LIMIT_LOGIN", 10, 300, func(r *http.Request) string { return "login:" + address(r) }).Middleware,
		register:   limit("RATE_LIMIT_REGISTER", 60, 300, func(r *http.Request) string { return "register:" + address(r) }).Middleware,
		newsletter: limit("RATE_LIMIT_NEWSLETTER", 30, 300, func(r *http.Request) string { return "newsletter:" + address(r) }).Middleware,
		pushTest: limit("RATE_LIMIT_PUSH_TEST", 5, 60, func(r *http.Request) string {
			return "push-test:" + customerOrAddress(r)
		}).Middleware,
		vote: limit("RATE_LIMIT_VOTE", 30, 60, func(r *http.Request) string {
			userID, _ := common.UserID(r.Context())
			return "vote:user:" + userID
		}).Middleware,
		productView: limit("RATE_LIMIT_PRODUCT_VIEW", 60, 60, func(r *http.Request) string { return "product-view:" + customerOrAddress(r) }).Middleware,
		quote:       limit("RATE_LIMIT_SHIPPING_QUOTE", 30, 60, func(r *http.Request) string { return "shipping-quote:" + customerOrAddress(r) }).Middleware,
		writing:     limit("RATE_LIMIT_WRITING", 60, 3600, func(r *http.Request) string { return "writing:" + customerOrAddress(r) }).Middleware,
		exposure:    limit("RATE_LIMIT_EXPOSURE", 60, 60, func(r *http.Request) string { return "exposure:" + customerOrAddress(r) }).Middleware,

		loginFailures:     limit("RATE_LIMIT_LOGIN_ACCOUNT", 50, 900, nil),
		accountMail:       limit("RATE_LIMIT_ACCOUNT_MAIL", 5, 3600, nil),
		newsletterAddress: limit("RATE_LIMIT_NEWSLETTER_ADDRESS", 5, 3600, nil),
		strangerMail:      limit("RATE_LIMIT_STRANGER_MAIL", 500, 3600, nil),
	}
}

func address(r *http.Request) string { return ratelimit.AddressKey(common.ClientIP(r)) }

// customerOrAddress names who sends a request, behind Authenticate.
func customerOrAddress(r *http.Request) string {
	if userID, ok := common.UserID(r.Context()); ok && userID != "" {
		return "user:" + userID
	}
	return "ip:" + address(r)
}
