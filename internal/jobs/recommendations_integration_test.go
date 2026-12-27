package jobs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/recommendations"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// The lists of today read the same pairs, so the job leaves them alone while the
// feature is off.
func TestRecommendationPairsJobIntegration(t *testing.T) {
	d, ctx := fx.Open(t), context.Background()
	store := d.Tenant()
	a, av := d.Variant(store, 5)
	b, bv := d.Variant(store, 5)
	d.Order(fx.OrderOpts{TenantID: store, Status: dbgen.OrderStatusPAID, Lines: []fx.Line{{ProductID: a, VariantID: av, Qty: 1}, {ProductID: b, VariantID: bv, Qty: 1}}})
	pairs := func() int { return d.Int(`SELECT count(*) FROM order_product_pairs WHERE tenant_id = $1`, store) }

	job := &RecommendationPairsJob{Pairs: &recommendations.Pairs{Pool: d.Pool, Q: d.Q}}
	res, err := job.Run(ctx)
	require.NoError(t, err)
	require.Empty(t, res)
	require.Zero(t, pairs())

	job.Enabled = true
	res, err = job.Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, pairs())
	require.Positive(t, res["pairs_saved"])
}
