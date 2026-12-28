package app

import (
	"context"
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
	"github.com/noah-isme/backend-toko/internal/mail"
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
	saved  middleware // searches that are saved
	staff  middleware // the staff area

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
	disguised    inboxes
	// Searches of one visitor that are remembered. They are added up for suggestions.
	searches, searchesOfAddress ratelimit.Handler
	wrongPasswords              ratelimit.Handler // per address
	photos, photosOfAddress     ratelimit.Handler // reviews with photos
}

func chain(steps ...middleware) middleware {
	return func(next http.Handler) http.Handler {
		for _, step := range slices.Backward(steps) {
			next = step(next)
		}
		return next
	}
}

// askCourier limits the calls to the courier service, which counts them, for one customer or
// guest, for all of one address, and for all guests together. Quotes from the cache are free,
// and so are calls without an answer.
func askCourier(each, addresses, guests ratelimit.Handler, own func(*http.Request) bool) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			from := customerOrAddress(r)
			limits, keys := []ratelimit.Handler{each}, []string{"courier:" + from}
			if !own(r) {
				limits, keys = append(limits, addresses), append(keys, "courier-address:"+address(r))
			}
			if !strings.HasPrefix(from, "user:") {
				limits, keys = append(limits, guests), append(keys, "courier-guests")
			}
			ask := func() (func(), error) {
				var held []func()
				undo := func() {
					for _, giveBack := range held {
						giveBack()
					}
				}
				for i, limit := range limits {
					giveBack, refused := limit.Hold(w, r, keys[i])
					if refused != nil {
						undo()
						return nil, refused
					}
					held = append(held, giveBack)
				}
				return undo, nil
			}
			next.ServeHTTP(w, r.WithContext(shipping.WithAsker(r.Context(), ask)))
		})
	}
}

// refuseFull refuses requests while the limit is reached, and counts nothing.
func refuseFull(h ratelimit.Handler) middleware { return counting(h, func(int) bool { return false }) }

// successes counts only requests that did something: one account must not use up, with
// requests that fail, what all people behind an address share.
func successes(h ratelimit.Handler) middleware {
	return counting(h, func(status int) bool { return status < 300 })
}

func counting(h ratelimit.Handler, counts func(status int) bool) middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := h.Config.Key(r)
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			if _, full := h.Reached(r, key); full && !h.Allow(w, r, key) {
				return
			}
			answer := obs.NewStatusRecorder(w)
			next.ServeHTTP(answer, r)
			if counts(answer.Status()) && w.Header().Get("Idempotent-Replayed") == "" {
				h.Count(r, key)
			}
		})
	}
}

// mayMailLink limits the mail with links to addresses that nobody has confirmed.
func (l limits) mayMailLink(ctx context.Context, template, to string) bool {
	if l.disguised.full(ctx, template, to) || template == mail.VerifyEmail && !l.mayMailStranger(ctx) {
		zerolog.Ctx(ctx).Warn().Msg("no mail: too many to one inbox, or to new addresses together")
		return false
	}
	l.disguised.count(ctx, template, to)
	return true
}

// inboxes limits the mail to other spellings of an inbox (budi+1@example.com, and dots at
// Gmail). They look like many addresses and reach one person. The plain address is not
// limited here: its owner would pay for what a stranger did.
type inboxes struct {
	limiter ratelimit.Limiter
	perDay  int
}

func (i inboxes) key(kind, to string) (key string, other bool) {
	inbox := common.Inbox(to)
	return "inbox:" + kind + ":" + ratelimit.EmailKey(inbox), inbox != strings.ToLower(strings.TrimSpace(to))
}

// full tells whether an inbox had enough mail of a kind today. Without Redis none had.
func (i inboxes) full(ctx context.Context, kind, to string) bool {
	key, other := i.key(kind, to)
	if !other || i.perDay <= 0 {
		return false
	}
	n, err := i.limiter.Count(ctx, key, 24*time.Hour)
	return err == nil && n >= int64(i.perDay)
}

func (i inboxes) count(ctx context.Context, kind, to string) {
	if key, other := i.key(kind, to); other {
		_, _, _, _ = i.limiter.Allow(ctx, key, 24*time.Hour, i.perDay)
	}
}

func (l limits) mayMailStranger(ctx context.Context) bool {
	allowed, _, _, err := l.strangerMail.Limiter.Allow(ctx, "stranger-mail", l.strangerMail.Config.Window, l.strangerMail.Config.Max)
	return allowed || err != nil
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
	// staffID is the user of a request to the staff area, who may turn out to be no staff.
	staffID := func(r *http.Request) string {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/admin/") {
			return ""
		}
		return caller.CallerID(r)
	}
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
			if known(r) || staffID(r) != "" {
				return ""
			}
			return "ip:" + address(r)
		}).Middleware,
		user: limit("RATE_LIMIT_USER", 120, 60, func(r *http.Request) string {
			if staffID(r) != "" {
				return ""
			}
			// This limiter runs before the routes check the token.
			if userID := caller.CallerID(r); userID != "" {
				return "user:" + userID
			}
			if known(r) {
				return ""
			}
			return "anon:" + address(r)
		}).Middleware,
		// Pages of staff send a request per row, and must not use up what signing in needs.
		staff: chain(
			// Whoever is no staff gets as many refusals as other answers.
			counting(limit("RATE_LIMIT_USER", 120, 60, func(r *http.Request) string {
				id := staffID(r)
				if id == "" {
					return ""
				}
				return "staff-refused:" + id
			}), func(status int) bool { return status == http.StatusForbidden }),
			limit("RATE_LIMIT_STAFF_ADDRESS", 2400, 60, func(r *http.Request) string {
				if staffID(r) == "" {
					return ""
				}
				return "staff-address:" + address(r)
			}).Middleware,
			limit("RATE_LIMIT_STAFF", 1200, 60, func(r *http.Request) string {
				id := staffID(r)
				if id == "" {
					return ""
				}
				return "staff:" + id
			}).Middleware,
		),

		callback: limit("RATE_LIMIT_CALLBACK", 3000, 60, func(r *http.Request) string { return "callback:" + address(r) }).Middleware,
		login:    limit("RATE_LIMIT_LOGIN", 10, 300, loginOf).Middleware,
		signIn: chain(
			// Whoever raised the limit for failures wants at least as many sign-ins.
			limit("RATE_LIMIT_SIGN_IN", max(60, envInt("RATE_LIMIT_LOGIN_MAX", 10)), 300, func(r *http.Request) string { return "sign-in:" + address(r) }).Middleware,
			refuseFull(limit("RATE_LIMIT_LOGIN", 10, 300, loginOf)), // the handler counts wrong passwords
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
		export: limit("RATE_LIMIT_DATA_EXPORT", 5, 3600, func(r *http.Request) string { return "data-export:" + customerOrAddress(r) }).Middleware,
		writing: chain(
			successes(limit("RATE_LIMIT_WRITING_ADDRESS", 600, 86400, ofAddress("writing"))),
			limit("RATE_LIMIT_WRITING", 60, 3600, func(r *http.Request) string { return "writing:" + customerOrAddress(r) }).Middleware,
		),
		exposure: limit("RATE_LIMIT_EXPOSURE", 60, 60, func(r *http.Request) string { return "exposure:" + customerOrAddress(r) }).Middleware,

		loginFailures:     limit("RATE_LIMIT_LOGIN_ACCOUNT", 50, 900, nil),
		accountMail:       limit("RATE_LIMIT_ACCOUNT_MAIL", 5, 3600, nil),
		newsletterAddress: limit("RATE_LIMIT_NEWSLETTER_ADDRESS", 5, 86400, nil),
		strangerMail:      limit("RATE_LIMIT_STRANGER_MAIL", 500, 3600, nil),
		orders:            successes(limit("RATE_LIMIT_ORDER_ADDRESS", 400, 86400, ofAddress("orders"))),
		proofs:            successes(limit("RATE_LIMIT_PROOF_ADDRESS", 100, 86400, ofAddress("proofs"))),
		saved:             successes(limit("RATE_LIMIT_SAVED_SEARCH_ADDRESS", 300, 86400, ofAddress("saved-searches"))),
		wrongPasswords:    limit("RATE_LIMIT_LOGIN", 10, 300, loginOf),
		photos:            limit("RATE_LIMIT_REVIEW_PHOTOS", 10, 86400, nil),
		photosOfAddress:   limit("RATE_LIMIT_REVIEW_PHOTOS_ADDRESS", 50, 86400, ofAddress("review-photos")),
		searchesOfAddress: limit("RATE_LIMIT_SEARCH_EVENT_ADDRESS", 1000, 86400, ofAddress("search-events")),
		disguised:         inboxes{limiter: limiter, perDay: envInt("RATE_LIMIT_INBOX_MAX", 20)},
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
