package recommendations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/privacy"
	"github.com/noah-isme/backend-toko/internal/recommendations"
	"github.com/noah-isme/backend-toko/internal/tenant"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func TestPersonalizedIntegration(t *testing.T) {
	d, ctx := fx.Open(t), context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := d.Pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	consent := &privacy.Service{Pool: d.Pool, Q: d.Q}
	svc, err := recommendations.NewService(recommendations.ServiceConfig{Queries: d.Q, Consent: consent.AllowsAnalytics})
	require.NoError(t, err)

	store := d.Tenant()
	seen, _ := d.Variant(store, 1)
	same, _ := d.Variant(store, 1)
	other, _ := d.Variant(store, 1)
	category := d.Str(`INSERT INTO categories(name, slug, tenant_id) VALUES ('Coffee', 'coffee', $1) RETURNING id::text`, store)
	brand := d.Str(`INSERT INTO brands(name, slug, tenant_id) VALUES ('Arabika', 'arabika', $1) RETURNING id::text`, store)
	exec(`UPDATE products SET category_id = $2, brand_id = $3, created_at = now() - interval '1 day' WHERE id = ANY($1)`, []pgtype.UUID{seen, same}, category, brand)
	names := map[string]string{fx.UUIDString(seen): "seen", fx.UUIDString(same): "same", fx.UUIDString(other): "other"}
	user, _ := d.User()
	guest := tenant.WithTenant(ctx, fx.UUIDString(store))
	customer := common.WithUserID(guest, fx.UUIDString(user))
	list := func(ctx context.Context) (out []string) {
		t.Helper()
		items, err := svc.Personalized(ctx, 10)
		require.NoError(t, err)
		for _, item := range items {
			out = append(out, names[item.ID])
		}
		return out
	}

	popular := list(guest)
	require.Len(t, popular, 3)
	require.Equal(t, "other", popular[0], "the newest")
	choice := privacy.Defaults()
	choice.AnalyticsTracking = true
	require.NoError(t, consent.Save(ctx, user, choice))
	require.Equal(t, popular[0], list(customer)[0], "nothing is known about the customer")

	exec(`INSERT INTO user_product_views(tenant_id, user_id, product_id) VALUES ($1, $2, $3)`, store, user, seen)
	require.Equal(t, []string{"same", "other"}, list(customer), "same category and brand, but listed once")
	require.Equal(t, popular[0], list(guest)[0])
	exec(`UPDATE user_privacy_preferences SET analytics_tracking = false WHERE user_id = $1`, user)
	require.Equal(t, popular[0], list(customer)[0], "without consent the views stay unused")
}
