package obs

import "github.com/prometheus/client_golang/prometheus"

// RefreshTokenReuseTotal counts sessions ended because a refresh token that had
// already been exchanged was used again.
var RefreshTokenReuseTotal prometheus.Counter

func registerAuthMetrics(namespace string, reg prometheus.Registerer) {
	RefreshTokenReuseTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "auth_refresh_token_reuse_total",
		Help:      "Sessions ended because an exchanged refresh token was used again.",
	})
	mustRegisterCollector(reg, RefreshTokenReuseTotal, func(existing prometheus.Collector) {
		if v, ok := existing.(prometheus.Counter); ok {
			RefreshTokenReuseTotal = v
		}
	})
}

// IncRefreshTokenReuse is a no-op until MustRegisterDomainMetrics has run.
func IncRefreshTokenReuse() {
	if RefreshTokenReuseTotal != nil {
		RefreshTokenReuseTotal.Inc()
	}
}
