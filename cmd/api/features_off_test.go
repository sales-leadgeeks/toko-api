package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// While a feature is off its endpoints answer 404 FEATURE_DISABLED, and the
// endpoints it extends answer as they did before.
func TestFeaturesOff(t *testing.T) {
	c := newContract(t, "RECOMMENDATIONS_V2_ENABLED=false")
	item := c.seedCatalog("shirt")

	disabled := func(r request) {
		t.Helper()
		r.want = 404
		require.Equal(t, "FEATURE_DISABLED", c.call(r).str("error.code"), r.op)
	}
	disabled(request{op: "POST /api/v1/events/product-view", body: obj{"productId": item.id, "anonId": "visitor"}})

	trending := c.call(request{op: "GET /api/v1/recommendations/trending", want: 200})
	require.Equal(t, item.id, trending.str("data.0.id"))
	require.NotContains(t, string(trending.raw), "reason")
	require.JSONEq(t, string(trending.raw), string(c.call(request{op: "GET /api/v1/recommendations/personalized", as: c.customer, want: 200}).raw))
	for _, list := range []string{"frequently-bought-together", "also-viewed"} {
		empty := c.call(request{op: "GET /api/v1/products/{id}/" + list, path: []string{item.id}, want: 200})
		require.JSONEq(t, `{"data":[]}`, string(empty.raw))
	}
}
