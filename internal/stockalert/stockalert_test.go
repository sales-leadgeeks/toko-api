package stockalert

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func TestLowStockAlertsIntegration(t *testing.T) {
	d, ctx := fx.Open(t), context.Background()
	a := &Alerts{Pool: d.Pool, Q: d.Q}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := d.Pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	store, silent := d.Tenant(), d.Tenant()
	staff := map[string]pgtype.UUID{}
	for _, role := range []string{"OWNER", "CATALOG", "SUPPORT", "CUSTOMER"} {
		user, _ := d.User()
		staff[role] = user
		exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, $3, 'ACTIVE') ON CONFLICT (tenant_id, user_id) DO UPDATE SET role = EXCLUDED.role`, store, user, role)
	}
	exec(`INSERT INTO tenant_settings(tenant_id, key, value) VALUES ($1, 'inventory', '{"lowStockThreshold": 3, "lowStockAlerts": true}'), ($2, 'inventory', '{"lowStockThreshold": 3}')`, store, silent)
	inbox := func(role string) int {
		return d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND tenant_id = $2 AND type = 'inventory.low_stock'`, staff[role], store)
	}
	run := func() {
		t.Helper()
		_, err := a.Run(ctx)
		require.NoError(t, err)
	}
	product, variant := d.Variant(store, 10)
	d.Variant(silent, 0)
	set := func(stock int) { exec(`UPDATE product_variants SET stock = $2 WHERE id = $1`, variant, stock) }

	run()
	require.Zero(t, inbox("OWNER"))
	set(3)
	run()
	run()
	require.Equal(t, 1, inbox("OWNER"), "one notification for one fall")
	require.Equal(t, 1, inbox("CATALOG"))
	require.Zero(t, inbox("SUPPORT"), "may not see the inventory")
	require.Zero(t, inbox("CUSTOMER"))
	require.JSONEq(t, `{"productId":"`+fx.UUIDString(product)+`","variantId":"`+fx.UUIDString(variant)+`","stock":3,"threshold":3,"sku":"`+
		d.Str(`SELECT COALESCE(sku, '') FROM product_variants WHERE id = $1`, variant)+`"}`,
		d.Str(`SELECT data::text FROM notifications WHERE user_id = $1`, staff["OWNER"]))
	set(1)
	run()
	require.Equal(t, 1, inbox("OWNER"), "lower still, but not a new fall")
	set(4)
	run()
	set(0)
	run()
	require.Equal(t, 2, inbox("OWNER"), "restocked, then empty")
	require.Equal(t, "Stok habis", d.Str(`SELECT title FROM notifications WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, staff["OWNER"]))

	exec(`UPDATE products SET low_stock_threshold = 20 WHERE id = $1`, product)
	set(15)
	run()
	require.Equal(t, 2, inbox("OWNER"), "the threshold rose while it was low: still known")
	draft, _ := d.Variant(store, 0)
	exec(`UPDATE products SET status = 'draft' WHERE id = $1`, draft)
	run()
	require.Equal(t, 2, inbox("OWNER"), "a draft is not on sale")

	for range maxSingle + 1 {
		d.Variant(store, 1)
	}
	run()
	require.Equal(t, 3, inbox("OWNER"), "many at the same time share one notification")
	require.Equal(t, maxSingle+1, d.Int(`SELECT (data->>'count')::int FROM notifications WHERE user_id = $1 AND data ? 'count'`, staff["OWNER"]))
	require.Zero(t, d.Int(`SELECT count(*) FROM low_stock_alerts WHERE tenant_id = $1`, silent))
}

func TestMessages(t *testing.T) {
	require.Empty(t, messages(nil))
	require.Len(t, messages(make([]dbgen.ClaimLowStockVariantsRow, maxSingle)), maxSingle)
	require.Len(t, messages(make([]dbgen.ClaimLowStockVariantsRow, maxSingle+1)), 1)
}
