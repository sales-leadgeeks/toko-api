package checkout

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

func requirePriceChanged(t *testing.T, err error) map[string]any {
	t.Helper()
	var refused *common.AppError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "PRICE_CHANGED", refused.Code)
	return refused.Details.(map[string]any)
}

// Whoever sends the same request again has not seen the new price yet.
func TestAHigherPriceIsRefusedUntilItWasShown(t *testing.T) {
	e := newCheckoutEnv(t)
	shown, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Empty(t, shown.PriceChanges)
	e.exec(t, `UPDATE product_variants SET price = 12000 WHERE id = $1`, e.variant)
	for range 3 {
		_, err = e.svc.Create(e.ctx, &e.user, e.keyed("same-key"))
		requirePriceChanged(t, err)
	}
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Len(t, draft.PriceChanges, 1)
	require.EqualValues(t, 10000, draft.PriceChanges[0].From)
	require.EqualValues(t, 12000, draft.PriceChanges[0].To)
	out, err := e.svc.Create(e.ctx, &e.user, e.keyed("same-key"))
	require.NoError(t, err)
	require.Equal(t, draft.Totals.Total, out.Total)
}

func TestABundleThatEndedIsNoticed(t *testing.T) {
	for name, end := range map[string]func(*bundleEnv){
		"deleted": func(e *bundleEnv) {
			id, _ := common.ParseUUID(e.bundle)
			_, err := e.d.Q.AdminDeleteBundle(e.ctx, dbgen.AdminDeleteBundleParams{ID: id, TenantID: e.tenant})
			require.NoError(e, err)
		},
		"switched off": func(e *bundleEnv) { e.svc.Pricer.Bundles = false },
	} {
		t.Run(name, func(t *testing.T) {
			e := newBundleEnv(t)
			e.add(1)
			shown := e.draft()
			end(e)
			_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
			require.Equal(t, []cart.BundleChange{{BundleID: e.bundle, Name: "Set", From: 5000}}, requirePriceChanged(t, err)["bundles"])
			draft := e.draft()
			require.Equal(t, shown.Totals.Total+5000, draft.Totals.Total)
			require.Empty(t, draft.Bundles)
			e.order(draft.Totals)
		})
	}
}

// The total can rise without a line having changed.
func TestExpectedTotal(t *testing.T) {
	e := newCheckoutEnv(t)
	code := e.withVoucher(t, "")
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	e.exec(t, `UPDATE vouchers SET value = 1000 WHERE code = $1`, code)

	in := e.input(nil)
	in.ExpectedTotal = &draft.Totals.Total
	_, err = e.svc.Create(e.ctx, &e.user, in)
	total := requirePriceChanged(t, err)["total"].(int64)
	require.Greater(t, total, draft.Totals.Total)
	e.requireNoOrder(t)

	more := total + 1 // a lower total is charged without asking
	in.ExpectedTotal = &more
	out, err := e.svc.Create(e.ctx, &e.user, in)
	require.NoError(t, err)
	require.Equal(t, total, out.Total)
}

// saleOf sells the product of the cart for 5000, limit pieces of it.
func (e *checkoutEnv) saleOf(t *testing.T, limit int) (campaign, product string) {
	t.Helper()
	e.ctx = common.WithUserID(e.ctx, e.user)
	product = e.d.Str(`SELECT product_id::text FROM product_variants WHERE id = $1`, e.variant)
	campaign = e.d.Str(`INSERT INTO flash_sale_campaigns(tenant_id, name, slug, status, starts_at, ends_at)
		VALUES ($1, 'Sale', 'sale', 'ACTIVE', now() - interval '1 hour', now() + interval '1 hour') RETURNING id::text`, e.tenant)
	e.exec(t, `INSERT INTO flash_sale_items(campaign_id, product_id, sale_price, stock_limit) VALUES ($1, $2, 5000, $3)`, campaign, product, limit)
	return campaign, product
}

func TestTwoVariantsOfOneSaleProduct(t *testing.T) {
	e := newCheckoutEnv(t)
	campaign, product := e.saleOf(t, 10)
	carts := &cart.Service{Q: e.d.Q, Pool: e.d.Pool, Pricer: e.svc.Pricer}
	second := e.d.Str(`INSERT INTO product_variants(product_id, price, stock, tenant_id) VALUES ($1, 10000, 10, $2) RETURNING id::text`, product, e.tenant)
	e.exec(t, `DELETE FROM cart_items WHERE cart_id = $1`, e.cart)
	first := e.variant.String()
	require.NoError(t, carts.AddItemWithCampaign(e.ctx, e.cart, product, &first, 2, campaign))
	require.NoError(t, carts.AddItemWithCampaign(e.ctx, e.cart, product, &second, 3, campaign))
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.EqualValues(t, 25000, e.d.Int(`SELECT pricing_subtotal::int FROM orders WHERE id = $1`, out.OrderID))
	require.Equal(t, 5, e.d.Int(`SELECT sold_count FROM flash_sale_items WHERE campaign_id = $1`, campaign))
	require.Equal(t, "2 5", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM inventory_reservations WHERE order_id = $1`, out.OrderID))
}

func TestOneVariantAtTwoPrices(t *testing.T) {
	e := newCheckoutEnv(t) // two pieces at the ordinary price
	campaign, product := e.saleOf(t, 10)
	carts := &cart.Service{Q: e.d.Q, Pool: e.d.Pool, Pricer: e.svc.Pricer}
	variant, before := e.variant.String(), e.d.Stock(e.variant)
	require.NoError(t, carts.AddItemWithCampaign(e.ctx, e.cart, product, &variant, 1, campaign))
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.EqualValues(t, 25000, e.d.Int(`SELECT pricing_subtotal::int FROM orders WHERE id = $1`, out.OrderID))
	require.Equal(t, 1, e.d.Int(`SELECT sold_count FROM flash_sale_items WHERE campaign_id = $1`, campaign))
	require.Equal(t, before-3, e.d.Stock(e.variant))
	require.Equal(t, "1 3", e.d.Str(`SELECT count(*) || ' ' || sum(qty) FROM inventory_reservations WHERE order_id = $1`, out.OrderID))
}
