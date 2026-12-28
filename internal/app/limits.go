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
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
	"github.com/noah-isme/backend-toko/internal/resilience"
	"github.com/noah-isme/backend-toko/internal/shipping"
)

type middleware = func(http.Handler) http.Handler

// limits are the rate limits of the API. Each is set by RATE_LIMIT_<NAME>_MAX and
// RATE_LIMIT_<NAME>_WINDOW_SEC.
type limits struct {
	global, ip, user middleware // every request passes these three
	// own tells the servers of the shop itself, which send requests for many.
	own func(*http.Request) bool

	callback    middleware // of payment providers and couriers, per address
	login       middleware
	signIn      middleware // signing in with a password
	register    middleware
	newsletter  middleware
	pushTest    middleware // one request sends a push to every device of the user
	vote        middleware // helpful votes on reviews and questions
	productView middleware
	exposure    middleware
	writing     middleware // support messages, reviews and product questions of one customer
	export      middleware // of everything stored about a customer
	quote       middleware // shipping quotes, and what they may ask the courier service
	// One address can have many accounts, each with limits of its own.
	orders middleware // checkouts
	proofs middleware // transfer proofs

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
	// Searches of one visitor that are remembered. They are added up for suggestions.
	searches ratelimit.Handler
}

func chain(first, second middleware) middleware {
	return func(next http.Handler) http.Handler { return first(second(next)) }
}

// askCourier limits the calls to the courier service, which counts them, for one customer or
// guest, for all of one address, and for all guests together. Quotes from the cache are free,
// and so are calls without an answer.
func askCourier(each, addresses, guests ratelimit.Handler, own func(*http.Request) bool) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			from := customerOrAddress(r)
			type counted struct {
				ratelimit.Handler
				key string
			}
			limits := []counted{{each, "courier:" + from}}
			if !own(r) {
				limits = append(limits, counted{addresses, "courier-address:" + address(r)})
			}
			if !strings.HasPrefix(from, "user:") {
				limits = append(limits, counted{guests, "courier-guests"})
			}
			next.ServeHTTP(w, r.WithContext(shipping.WithAsker(r.Context(), shipping.Asker{
				May: func() error {
					for _, l := range limits {
						if _, full := l.Reached(r, l.key); full {
							return l.Try(w, r, l.key) // refuses, and counts nothing
						}
					}
					return nil
				},
				Answered: func() {
					for _, l := range limits {
						l.Count(r, l.key)
					}
				},
			})))
		})
	}
}

// failures counts only requests that were refused: people who share an address sign in one
// after the other.
func failures(h ratelimit.Handler) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := h.Config.Key(r)
			if _, full := h.Reached(r, key); full && !h.Allow(w, r, key) {
				return
			}
			answer := obs.NewStatusRecorder(w)
			next.ServeHTTP(answer, r)
			if status := answer.Status(); status >= 400 && status < 500 {
				h.Count(r, key)
			}
		})
	}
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
	ofAddress := func(what string) func(*http.Request) string {
		return func(r *http.Request) string {
			if known(r) {
				return ""
			}
			return what + "-address:" + address(r)
		}
	}
	loginOf := func(r *http.Request) string { return "login:" + address(r) }
	return limits{
		own: known,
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

		callback: limit("RATE_LIMIT_CALLBACK", 3000, 60, func(r *http.Request) string { return "callback:" + address(r) }).Middleware,
		login:    limit("RATE_LIMIT_LOGIN", 10, 300, loginOf).Middleware,
		signIn: chain(
			// Whoever raised the limit for failures wants at least as many sign-ins.
			limit("RATE_LIMIT_SIGN_IN", max(60, envInt("RATE_LIMIT_LOGIN_MAX", 10)), 300, func(r *http.Request) string { return "sign-in:" + address(r) }).Middleware,
			failures(limit("RATE_LIMIT_LOGIN", 10, 300, loginOf)),
		),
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
		quote: chain(
			limit("RATE_LIMIT_SHIPPING_QUOTE", 30, 60, func(r *http.Request) string { return "shipping-quote:" + customerOrAddress(r) }).Middleware,
			askCourier(limit("RATE_LIMIT_COURIER", 200, 86400, nil), limit("RATE_LIMIT_COURIER_ADDRESS", 600, 86400, nil), limit("RATE_LIMIT_COURIER_GUESTS", 600, 3600, nil), known),
		),
		export:   limit("RATE_LIMIT_DATA_EXPORT", 5, 3600, func(r *http.Request) string { return "data-export:" + customerOrAddress(r) }).Middleware,
		writing:  limit("RATE_LIMIT_WRITING", 60, 3600, func(r *http.Request) string { return "writing:" + customerOrAddress(r) }).Middleware,
		exposure: limit("RATE_LIMIT_EXPOSURE", 60, 60, func(r *http.Request) string { return "exposure:" + customerOrAddress(r) }).Middleware,

		loginFailures:     limit("RATE_LIMIT_LOGIN_ACCOUNT", 50, 900, nil),
		accountMail:       limit("RATE_LIMIT_ACCOUNT_MAIL", 5, 3600, nil),
		newsletterAddress: limit("RATE_LIMIT_NEWSLETTER_ADDRESS", 5, 3600, nil),
		strangerMail:      limit("RATE_LIMIT_STRANGER_MAIL", 500, 3600, nil),
		orders:            limit("RATE_LIMIT_ORDER_ADDRESS", 400, 86400, ofAddress("orders")).Middleware,
		proofs:            limit("RATE_LIMIT_PROOF_ADDRESS", 100, 86400, ofAddress("proofs")).Middleware,
		searches:          limit("RATE_LIMIT_SEARCH_EVENT", 200, 86400, nil),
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
