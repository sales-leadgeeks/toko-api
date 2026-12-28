package obs

import "github.com/prometheus/client_golang/prometheus"

var (
	// CheckoutWithoutKeyTotal counts checkouts served without an Idempotency-Key.
	// CHECKOUT_REQUIRE_IDEMPOTENCY_KEY can be switched on once it stops growing.
	CheckoutWithoutKeyTotal prometheus.Counter
	// CheckoutReplayedTotal counts repeated checkout attempts answered with the
	// order the first attempt created.
	CheckoutReplayedTotal prometheus.Counter
)

func registerCheckoutMetrics(namespace string, reg prometheus.Registerer) {
	CheckoutWithoutKeyTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "checkout_without_idempotency_key_total",
		Help:      "Checkouts served without an Idempotency-Key header.",
	})
	mustRegisterCollector(reg, CheckoutWithoutKeyTotal, func(existing prometheus.Collector) {
		if v, ok := existing.(prometheus.Counter); ok {
			CheckoutWithoutKeyTotal = v
		}
	})
	CheckoutReplayedTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "checkout_replayed_total",
		Help:      "Repeated checkout attempts answered with the existing order.",
	})
	mustRegisterCollector(reg, CheckoutReplayedTotal, func(existing prometheus.Collector) {
		if v, ok := existing.(prometheus.Counter); ok {
			CheckoutReplayedTotal = v
		}
	})
}

// IncCheckoutWithoutKey records a checkout without an Idempotency-Key. It is a
// no-op until MustRegisterDomainMetrics has run.
func IncCheckoutWithoutKey() {
	if CheckoutWithoutKeyTotal != nil {
		CheckoutWithoutKeyTotal.Inc()
	}
}

// IncCheckoutReplayed records a repeated checkout attempt. It is a no-op until
// MustRegisterDomainMetrics has run.
func IncCheckoutReplayed() {
	if CheckoutReplayedTotal != nil {
		CheckoutReplayedTotal.Inc()
	}
}
