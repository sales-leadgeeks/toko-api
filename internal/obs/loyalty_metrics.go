package obs

import "github.com/prometheus/client_golang/prometheus"

var (
	// LoyaltyPointsTotal counts the points the loyalty job moved, by type of the
	// ledger row: earned, bonus (referral rewards) and adjusted (taken back after a
	// refund). The value is always positive.
	LoyaltyPointsTotal *prometheus.CounterVec
	// LoyaltyReferralsTotal counts decided referrals: rewarded, or the reason of
	// the rejection.
	LoyaltyReferralsTotal *prometheus.CounterVec
)

func registerLoyaltyMetrics(namespace string, reg prometheus.Registerer) {
	LoyaltyPointsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "loyalty_points_total",
		Help:      "Loyalty points moved by the loyalty job, by type: earned, bonus (referral rewards), adjusted (taken back after a refund).",
	}, []string{"type"})
	mustRegisterCollector(reg, LoyaltyPointsTotal, func(existing prometheus.Collector) {
		if v, ok := existing.(*prometheus.CounterVec); ok {
			LoyaltyPointsTotal = v
		}
	})
	LoyaltyReferralsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "loyalty_referrals_total",
		Help:      "Decided customer referrals by outcome: rewarded, or why there was no reward.",
	}, []string{"outcome"})
	mustRegisterCollector(reg, LoyaltyReferralsTotal, func(existing prometheus.Collector) {
		if v, ok := existing.(*prometheus.CounterVec); ok {
			LoyaltyReferralsTotal = v
		}
	})
}

// AddLoyaltyPoints records moved points. It is a no-op until
// MustRegisterDomainMetrics has run.
func AddLoyaltyPoints(kind string, points int) {
	if LoyaltyPointsTotal != nil {
		LoyaltyPointsTotal.WithLabelValues(kind).Add(float64(points))
	}
}

// IncLoyaltyReferral records a decided referral. It is a no-op until
// MustRegisterDomainMetrics has run.
func IncLoyaltyReferral(outcome string) {
	if LoyaltyReferralsTotal != nil {
		LoyaltyReferralsTotal.WithLabelValues(outcome).Inc()
	}
}
