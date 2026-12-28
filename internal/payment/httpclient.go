package payment

import (
	"net/http"
	"time"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

// providerTimeout bounds one provider call, retries and reading the answer
// included. defaultIntentLockAcquireTimeout is derived from it.
const providerTimeout = 15 * time.Second

// NewHTTPClient returns the client the payment providers use in production.
// While breaker is open calls fail at once with resilience.ErrOpenCircuit; use
// one breaker per provider, because an outage of one says nothing about the
// other.
//
// Which calls are repeated after an unknown outcome (timeout, lost connection,
// 5xx):
//
//   - Creating an intent (Midtrans Snap transaction, Xendit invoice): never. The
//     provider may have created it, and neither request carries an idempotency
//     key: a second Xendit invoice would be payable next to the first. The order
//     stays unpaid and the customer starts a new attempt.
//   - Refund: never here, although the request carries a refund key. The refund
//     flow (internal/platform) stores the attempt as unknown, looks the key up at
//     the provider and only then sends the same key again. A second place that
//     repeats refunds would bypass that record. An open breaker is reported as an
//     unknown outcome too: an earlier attempt with the same key may have been
//     applied.
//   - Refund lookup (GET): once more. It changes nothing.
func NewHTTPClient(breaker *resilience.Breaker) *http.Client {
	return resilience.NewProviderClient(providerTimeout, resilience.Transport{
		Breaker:        breaker,
		AttemptTimeout: providerTimeout,
		RetrySafe:      func(r *http.Request) bool { return r.Method == http.MethodGet },
		MaxAttempts:    2,
		BaseBackoff:    200 * time.Millisecond,
		Jitter:         0.2,
	})
}
