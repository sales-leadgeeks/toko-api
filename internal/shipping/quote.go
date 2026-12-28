package shipping

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/noah-isme/backend-toko/internal/common"
)

// DefaultQuoteWeightGram is used for goods without a weight when
// SHIPPING_DEFAULT_WEIGHT_GRAM is not configured.
const DefaultQuoteWeightGram = 1000

// quoteCacheKeyPrefix namespaces cached quotes in Redis.
const quoteCacheKeyPrefix = "shipping:quote:v1"

// ErrMissingDestination is returned when a quote has no destination.
var ErrMissingDestination = errors.New("shipping destination is required")

// InvalidServiceError reports a courier or service the Quoter refuses to
// price: a courier outside the allow-list, a service the provider did not
// quote, or a shipping service id without a "<courier>-" prefix.
type InvalidServiceError struct {
	ServiceID string
	Courier   string
	Reason    string
}

func (e *InvalidServiceError) Error() string {
	switch {
	case e.ServiceID != "":
		return fmt.Sprintf("invalid shipping service %q: %s", e.ServiceID, e.Reason)
	case e.Courier != "":
		return fmt.Sprintf("invalid courier %q: %s", e.Courier, e.Reason)
	default:
		return "invalid shipping service: " + e.Reason
	}
}

// RefusedError means that the courier service does not know the destination, or does not
// deliver there. Asking again gives the same answer.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "courier service: " + e.Reason }

// ShopperMessage is what a shopper can do about a failed quote, and whether asking again
// can help.
func ShopperMessage(err error) (message string, retryable bool) {
	var refused *RefusedError
	if errors.As(err, &refused) {
		return "kurir ini tidak dapat mengirim paket ini ke kota tujuan; periksa kota pada alamat pengiriman, atau hubungi toko", false
	}
	return "shipping rates are unavailable, please retry", true
}

// refusedFor is how long a refusal is remembered.
const refusedFor = 10 * time.Minute

type askerKey struct{}

// Asker counts a call to the courier service, which counts them as well, or refuses it. undo
// takes back one that never got an answer. Rates that are cached cost nothing.
type Asker func() (undo func(), refused error)

// NoAnswerError means that the courier service was not reached.
type NoAnswerError struct{ Err error }

func (e *NoAnswerError) Error() string { return "courier service: " + e.Err.Error() }
func (e *NoAnswerError) Unwrap() error { return e.Err }

// WithAsker sets who counts.
func WithAsker(ctx context.Context, ask Asker) context.Context {
	return context.WithValue(ctx, askerKey{}, ask)
}

// Quoter prices shipping on the server. The quote endpoint, the checkout
// draft and the checkout all use one Quoter, so they see the same rate: the
// destination comes from the caller (the address row at checkout), the
// courier must be allow-listed, and the weight is ParcelWeight of the cart lines.
// Cached rates keep the three calls on one provider response for CacheTTL.
type Quoter struct {
	Client            Client
	Origin            string
	DefaultWeightGram int
	// Couriers is the allow-list of courier codes (lower-case).
	Couriers []string
	// Cache is optional; nil disables caching. A Redis error falls through to
	// a live provider call.
	Cache    redis.Cmdable
	CacheTTL time.Duration
}

// NewTestQuoter returns a Quoter over MockClient (REG 15000, YES 30000) with
// no cache and the single courier "jne". It is meant for tests in other
// packages that build a checkout.Service.
func NewTestQuoter() *Quoter {
	return &Quoter{Client: MockClient{}, DefaultWeightGram: DefaultQuoteWeightGram, Couriers: []string{"jne"}}
}

// AllowsCourier reports whether courier (any case, surrounding spaces
// ignored) is in the allow-list.
func (q *Quoter) AllowsCourier(courier string) bool {
	c := strings.ToLower(strings.TrimSpace(courier))
	if c == "" {
		return false
	}
	for _, allowed := range q.Couriers {
		if strings.ToLower(strings.TrimSpace(allowed)) == c {
			return true
		}
	}
	return false
}

// maxParcelWeightGram keeps the sum of the largest possible cart within an int32.
const maxParcelWeightGram = 1_000_000_000

// WeightLine is one cart line; WeightGram is 0 when neither the variant nor the
// product has a weight.
type WeightLine struct {
	Qty        int32
	WeightGram int32
}

// ParcelWeight is the weight a cart is quoted at. Units without a weight count as
// the default each. A cart where no line has a weight is one parcel of the default
// weight, so a store that sets no weights has one shipping price per destination.
func (q *Quoter) ParcelWeight(lines []WeightLine) int {
	total, weighed := int64(0), false
	for _, line := range lines {
		unit := int64(line.WeightGram)
		if unit > 0 {
			weighed = true
		} else {
			unit = int64(q.defaultWeight())
		}
		total = min(total+unit*int64(line.Qty), maxParcelWeightGram)
	}
	if !weighed {
		return q.defaultWeight()
	}
	return int(total)
}

// Rates returns the rates of one allow-listed courier for a destination and a
// parcel weight (0 or less means the default weight). The
// provider receives the trimmed destination; the cache key uses it trimmed
// and lower-cased. Prices are never negative.
func (q *Quoter) Rates(ctx context.Context, tenantID, destination, courier string, weightGram int) ([]Rate, error) {
	if q == nil || q.Client == nil {
		return nil, errors.New("shipping quoter not configured")
	}
	dest := strings.TrimSpace(destination)
	if dest == "" {
		return nil, ErrMissingDestination
	}
	c := strings.ToLower(strings.TrimSpace(courier))
	if !q.AllowsCourier(c) {
		return nil, &InvalidServiceError{Courier: c, Reason: "courier is not supported"}
	}
	weight := weightGram
	if weight <= 0 {
		weight = q.defaultWeight()
	}
	key := q.cacheKey(tenantID, dest, c, weight)
	if rates, ok := q.cached(ctx, key); ok {
		if len(rates) == 0 {
			return nil, &RefusedError{Reason: "refused a moment ago"}
		}
		return rates, nil
	}
	common.LeaveTurn(ctx)
	undo := func() {}
	if ask, ok := ctx.Value(askerKey{}).(Asker); ok {
		var err error
		if undo, err = ask(); err != nil {
			return nil, err
		}
	}
	raw, err := q.Client.Rates(ctx, RateReq{Origin: q.Origin, Destination: dest, WeightGram: weight, Courier: c})
	var refused *RefusedError
	var missing *NoAnswerError
	if errors.As(err, &missing) && ctx.Err() == nil { // the service may count one that the client gave up
		undo()
	}
	if err != nil {
		if errors.As(err, &refused) {
			q.store(ctx, key, []Rate{}, min(refusedFor, q.CacheTTL))
		}
		return nil, fmt.Errorf("quote %s rates: %w", c, err)
	}
	rates := make([]Rate, 0, len(raw))
	for _, r := range raw {
		if r.Price < 0 {
			r.Price = 0
		}
		r.Courier = c
		rates = append(rates, r)
	}
	if len(rates) > 0 {
		q.store(ctx, key, rates, q.CacheTTL)
	}
	return rates, nil
}

// Resolve prices one shipping service id of the form "<courier>-<service>",
// the id the storefront builds from a quote. The service part is matched
// after the storefront's normalisation (trim, lower-case, whitespace to "-").
func (q *Quoter) Resolve(ctx context.Context, tenantID, destination, shippingServiceID string, weightGram int) (Rate, error) {
	id := strings.TrimSpace(shippingServiceID)
	idx := strings.Index(id, "-")
	if idx <= 0 || idx == len(id)-1 {
		return Rate{}, &InvalidServiceError{ServiceID: shippingServiceID, Reason: `expected "<courier>-<service>"`}
	}
	courier := strings.ToLower(strings.TrimSpace(id[:idx]))
	service := NormaliseServiceCode(id[idx+1:])
	if service == "" {
		return Rate{}, &InvalidServiceError{ServiceID: shippingServiceID, Reason: `expected "<courier>-<service>"`}
	}
	if !q.AllowsCourier(courier) {
		return Rate{}, &InvalidServiceError{ServiceID: shippingServiceID, Courier: courier, Reason: "courier is not supported"}
	}
	rates, err := q.Rates(ctx, tenantID, destination, courier, weightGram)
	if err != nil {
		return Rate{}, err
	}
	for _, r := range rates {
		if NormaliseServiceCode(r.Service) == service {
			return r, nil
		}
	}
	return Rate{}, &InvalidServiceError{ServiceID: shippingServiceID, Courier: courier, Reason: "service is not offered for this destination"}
}

var whitespaceRun = regexp.MustCompile(`\s+`)

// NormaliseServiceCode mirrors the storefront's service code: trimmed,
// lower-cased, every whitespace run replaced by "-".
func NormaliseServiceCode(service string) string {
	return whitespaceRun.ReplaceAllString(strings.ToLower(strings.TrimSpace(service)), "-")
}

func (q *Quoter) defaultWeight() int {
	if q.DefaultWeightGram > 0 {
		return q.DefaultWeightGram
	}
	return DefaultQuoteWeightGram
}

func (q *Quoter) cacheKey(tenantID, dest, courier string, weight int) string {
	return fmt.Sprintf("%s:%s:%s:%s:%d:%s", quoteCacheKeyPrefix, tenantID, strings.ToLower(strings.TrimSpace(q.Origin)), courier, weight, strings.ToLower(dest))
}

// cached returns no rates for a destination that was refused.
func (q *Quoter) cached(ctx context.Context, key string) ([]Rate, bool) {
	if q.Cache == nil || q.CacheTTL <= 0 {
		return nil, false
	}
	raw, err := q.Cache.Get(ctx, key).Bytes()
	if err != nil {
		return nil, false
	}
	var rates []Rate
	if err := json.Unmarshal(raw, &rates); err != nil {
		return nil, false
	}
	return rates, true
}

func (q *Quoter) store(ctx context.Context, key string, rates []Rate, ttl time.Duration) {
	if q.Cache == nil || q.CacheTTL <= 0 {
		return
	}
	raw, err := json.Marshal(rates)
	if err != nil {
		return
	}
	_ = q.Cache.Set(ctx, key, raw, ttl).Err()
}
