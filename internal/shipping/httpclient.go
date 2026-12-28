package shipping

import (
	"net/http"
	"time"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

const (
	// carrierTimeout bounds one carrier call, retries included.
	carrierTimeout = 15 * time.Second
	// carrierAttemptTimeout leaves room for a second attempt of a quote.
	carrierAttemptTimeout = 7 * time.Second
)

// NewRateHTTPClient returns the client for shipping quotes. A quote is a POST
// but only reads prices, so it is sent once more after an unknown outcome:
// checkout cannot price the order without it.
func NewRateHTTPClient(breaker *resilience.Breaker) *http.Client {
	return resilience.NewProviderClient(carrierTimeout, resilience.Transport{
		Breaker:        breaker,
		AttemptTimeout: carrierAttemptTimeout,
		RetrySafe:      func(*http.Request) bool { return true },
		MaxAttempts:    2,
		BaseBackoff:    200 * time.Millisecond,
		Jitter:         0.2,
	})
}
