package obs

import "github.com/prometheus/client_golang/prometheus"

var (
	streamsOpen    *prometheus.GaugeVec
	streamsRefused *prometheus.CounterVec
)

func registerStreamMetrics(namespace string, reg prometheus.Registerer) {
	streamsOpen = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: "event_streams_open", Help: "Event streams open now, by kind.",
	}, []string{"kind"})
	streamsRefused = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "event_streams_refused_total", Help: "Event streams refused because too many were open.",
	}, []string{"kind"})
	mustRegisterCollector(reg, streamsOpen, nil)
	mustRegisterCollector(reg, streamsRefused, nil)
}

// AddOpenStreams is a no-op until MustRegisterDomainMetrics has run.
func AddOpenStreams(kind string, n int) {
	if streamsOpen != nil {
		streamsOpen.WithLabelValues(kind).Add(float64(n))
	}
}

// IncStreamRefused is a no-op until MustRegisterDomainMetrics has run.
func IncStreamRefused(kind string) {
	if streamsRefused != nil {
		streamsRefused.WithLabelValues(kind).Inc()
	}
}
