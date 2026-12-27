package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// While a feature is off its endpoints answer 404 FEATURE_DISABLED, and the
// endpoints it extends answer as they did before.
func TestFeaturesOff(t *testing.T) {
	c := newContract(t, "RECOMMENDATIONS_V2_ENABLED=false", "EXPERIMENTS_ENABLED=false")
	item := c.seedCatalog("shirt")

	disabled := func(r request) {
		t.Helper()
		r.want = 404
		require.Equal(t, "FEATURE_DISABLED", c.call(r).str("error.code"), r.op)
	}
	disabled(request{op: "POST /api/v1/events/product-view", body: obj{"productId": item.id, "anonId": "visitor"}})

	flag := obj{"enabled": true, "rolloutBps": 10000}
	disabled(request{op: "GET /api/v1/features"})
	disabled(request{op: "POST /api/v1/experiments/{key}/exposure", path: []string{"cta"}, body: obj{"variant": "a", "anonId": "visitor"}})
	disabled(request{op: "GET /api/v1/admin/features", as: c.owner})
	disabled(request{op: "PUT /api/v1/admin/features/{key}", path: []string{"new-card"}, as: c.owner, body: flag})
	disabled(request{op: "GET /api/v1/admin/experiments", as: c.owner})
	disabled(request{op: "PUT /api/v1/admin/experiments/{key}", path: []string{"cta"}, as: c.owner, body: obj{}})

	trending := c.call(request{op: "GET /api/v1/recommendations/trending", want: 200})
	require.Equal(t, item.id, trending.str("data.0.id"))
	require.NotContains(t, string(trending.raw), "reason")
	require.JSONEq(t, string(trending.raw), string(c.call(request{op: "GET /api/v1/recommendations/personalized", as: c.customer, want: 200}).raw))
	for _, list := range []string{"frequently-bought-together", "also-viewed"} {
		empty := c.call(request{op: "GET /api/v1/products/{id}/" + list, path: []string{item.id}, want: 200})
		require.JSONEq(t, `{"data":[]}`, string(empty.raw))
	}
}
