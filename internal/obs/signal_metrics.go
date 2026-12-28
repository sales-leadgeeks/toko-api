package obs

import "github.com/prometheus/client_golang/prometheus"

// Results of a product view sent by the storefront.
const (
	ViewStored         = "stored"
	ViewNoConsent      = "no_consent"
	ViewNoVisitor      = "no_visitor" // no anonId, or an expired token
	ViewUnknownProduct = "unknown_product"
)

// Results of an experiment exposure sent by the storefront.
const (
	ExposureRecorded     = "recorded"
	ExposureRepeated     = "repeated"
	ExposureWrongVariant = "wrong_variant"
	ExposureNotRunning   = "not_running"
	ExposureNoConsent    = "no_consent"
)

var (
	recommendationsServed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "recommendations_served_total",
		Help: "Recommended products in answers by list and reason (co_purchase, browsing, popular); reason none counts empty lists",
	}, []string{"list", "reason"})
	productViews = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "product_views_total",
		Help: "Product views sent by the storefront by viewer (customer, guest) and result",
	}, []string{"viewer", "result"})
	experimentExposures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "experiment_exposures_total",
		Help: "Experiment exposures sent by the storefront by result (recorded, repeated, wrong_variant, not_running)",
	}, []string{"result"})
)

func init() {
	prometheus.MustRegister(recommendationsServed, productViews, experimentExposures)
}

// IncRecommendationServed counts one recommended product, or one empty list.
func IncRecommendationServed(list, reason string) {
	recommendationsServed.WithLabelValues(list, reason).Inc()
}

// IncProductView counts one product view.
func IncProductView(viewer, result string) {
	productViews.WithLabelValues(viewer, result).Inc()
}

// IncExperimentExposure counts one exposure.
func IncExperimentExposure(result string) {
	experimentExposures.WithLabelValues(result).Inc()
}
