package reviews

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// product_ratings follows the reviews, whoever writes them and how many at once.
func TestProductRatingsFollowTheReviews(t *testing.T) {
	d, ctx := fx.Open(t), context.Background()
	store := d.Tenant()
	product, _ := d.Variant(store, 1)
	rating := func() string {
		return d.Str(`SELECT coalesce((SELECT reviews || ' ' || stars || ' ' || coalesce(average::numeric(3,2)::text, '-') FROM product_ratings WHERE product_id = $1), 'none')`, product)
	}
	require.Equal(t, "none", rating())
	var wg sync.WaitGroup
	for i := range 10 {
		user, _ := d.User()
		wg.Go(func() {
			_, err := d.Pool.Exec(ctx, `INSERT INTO reviews(product_id, user_id, rating, tenant_id) VALUES ($1, $2, $3, $4)`, product, user, 1+i%5, store)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	require.Equal(t, "10 30 3.00", rating())
	_, err := d.Pool.Exec(ctx, `UPDATE reviews SET rating = 5 WHERE product_id = $1 AND rating = 1`, product)
	require.NoError(t, err)
	require.Equal(t, "10 38 3.80", rating())
	_, err = d.Pool.Exec(ctx, `UPDATE reviews SET helpful_count = 3 WHERE product_id = $1`, product)
	require.NoError(t, err)
	_, err = d.Pool.Exec(ctx, `DELETE FROM reviews WHERE product_id = $1 AND rating = 5`, product)
	require.NoError(t, err)
	require.Equal(t, "6 18 3.00", rating())
	_, err = d.Pool.Exec(ctx, `DELETE FROM reviews WHERE product_id = $1`, product)
	require.NoError(t, err)
	require.Equal(t, "0 0 -", rating())
	_, err = d.Pool.Exec(ctx, `DELETE FROM products WHERE id = $1`, product)
	require.NoError(t, err)
	require.Equal(t, "none", rating())
}
