package checkout

import (
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// bundleEnv sells shirts (10000, 10 in stock) and hats (10000, 3 in stock) as a set of
// one shirt and one hat for 15000. The cart has two shirts.
type bundleEnv struct {
	*checkoutEnv
	*testing.T
	carts      *cart.Service
	bundle     string
	hatProduct pgtype.UUID
	hatVariant pgtype.UUID
}

func newBundleEnv(t *testing.T) *bundleEnv {
	e := &bundleEnv{checkoutEnv: newCheckoutEnv(t), T: t}
	pricer := cart.Pricer{Bundles: true, QuantityPricing: true}
	e.svc.Pricer, e.svc.Vouchers, e.svc.TaxBps = pricer, &voucher.Service{Q: e.d.Q}, 0
	e.ctx = common.WithUserID(e.ctx, e.user)
	e.carts = &cart.Service{Q: e.d.Q, Pool: e.d.Pool, Pricer: pricer}
	e.hatProduct, e.hatVariant = e.d.Variant(e.tenant, 3)
	e.bundle = e.d.Str(`INSERT INTO bundles(tenant_id, name, price) VALUES ($1, 'Set', 15000) RETURNING id::text`, e.tenant)
	e.exec(t, `INSERT INTO bundle_items(bundle_id, variant_id, qty) VALUES ($1, $2, 1), ($1, $3, 1)`, e.bundle, e.variant, e.hatVariant)
	return e
}

func (e *bundleEnv) add(qty int) {
	e.Helper()
	require.NoError(e, e.carts.AddBundle(e.ctx, e.cart, e.bundle, qty))
}

func (e *bundleEnv) draft() DraftOutput {
	e.Helper()
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(e, err)
	return draft
}

func (e *bundleEnv) order(want DraftTotals) Output {
	e.Helper()
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(e, err)
	require.Equal(e, want.Total, out.Total)
	return out
}

func TestBundleIsCheaperInDraftAndOrder(t *testing.T) {
	e := newBundleEnv(t)
	e.add(1) // three shirts and one hat
	draft := e.draft()
	require.Equal(t, DraftTotals{Subtotal: 40000, Discount: 5000, Shipping: 15000, Total: 50000}, draft.Totals)
	require.Equal(t, []cart.Bundle{{BundleID: e.bundle, Name: "Set", Qty: 1, Discount: 5000}}, draft.Bundles)

	e.add(2)
	draft = e.draft()
	require.EqualValues(t, 15000, draft.Totals.Discount, "three sets")
	out := e.order(draft.Totals)
	require.Equal(t, "3 15000 Set", e.d.Str(`SELECT qty || ' ' || discount || ' ' || name FROM order_bundles WHERE order_id = $1`, out.OrderID))
	require.EqualValues(t, 15000, e.d.Int(`SELECT pricing_discount::int FROM orders WHERE id = $1`, out.OrderID))
	require.Zero(t, e.d.Int(`SELECT count(*) FROM cart_bundles WHERE cart_id = $1`, e.cart))
	require.Zero(t, e.d.Stock(e.hatVariant))
}

func TestBundleNeedsAllItsItems(t *testing.T) {
	e := newBundleEnv(t)
	e.add(1)
	hat := e.d.Str(`SELECT id::text FROM cart_items WHERE cart_id = $1 AND variant_id = $2`, e.cart, e.hatVariant)
	require.NoError(t, e.carts.RemoveItem(e.ctx, e.cart, hat))
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err, "the shopper removed it, so the price is no surprise")
	require.EqualValues(t, 30000+15000, out.Total)
	require.Zero(t, e.d.Int(`SELECT count(*) FROM order_bundles WHERE order_id = $1`, out.OrderID))
}

func TestBundleEndsBeforeThePayment(t *testing.T) {
	for name, end := range map[string]string{
		"over":        `UPDATE bundles SET ends_at = now() - interval '1 second' WHERE id = $1`,
		"off":         `UPDATE bundles SET active = false WHERE id = $1`,
		"dearer":      `UPDATE bundles SET price = 17000 WHERE id = $1`,
		"hat dropped": `UPDATE bundle_items SET qty = 2 WHERE bundle_id = $1`,
	} {
		e := newBundleEnv(t)
		e.add(1)
		e.draft()
		e.exec(t, end, e.bundle)
		_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
		details := requireAppError(t, err, http.StatusConflict, "PRICE_CHANGED")
		changes := details["bundles"].([]cart.BundleChange)
		require.EqualValues(t, 5000, changes[0].From, name)
		require.Less(t, changes[0].To, int64(5000), name)
		e.order(e.draft().Totals)
	}

	// A bundle that became cheaper is simply charged.
	e := newBundleEnv(t)
	e.add(1)
	e.draft()
	e.exec(t, `UPDATE bundles SET price = 12000 WHERE id = $1`, e.bundle)
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.EqualValues(t, 40000-8000+15000, out.Total)
}

func TestVoucherAppliesToWhatTheBundleLeaves(t *testing.T) {
	e := newBundleEnv(t)
	e.add(1)
	e.exec(t, `INSERT INTO vouchers(tenant_id, code, kind, value, percent_bps) VALUES ($1, 'TEN', 'percent', 0, 1000)`, e.tenant)
	t.Cleanup(func() { e.exec(t, `DELETE FROM vouchers WHERE tenant_id = $1`, e.tenant) })
	applied, err := e.carts.ApplyVoucher(e.ctx, e.cart, "TEN")
	require.NoError(t, err)
	require.EqualValues(t, 3500, applied.Discount)
	require.EqualValues(t, 35000, applied.Subtotal)
	draft := e.draft()
	require.EqualValues(t, 5000+3500, draft.Totals.Discount)
	require.EqualValues(t, 40000-8500+15000, draft.Totals.Total)
	e.order(draft.Totals)
}

func TestAddBundleIsAllOrNothing(t *testing.T) {
	e := newBundleEnv(t)
	lines := func() string {
		return e.d.Str(`SELECT COALESCE(string_agg(qty::text, ',' ORDER BY qty), '') || '/' || (SELECT count(*) FROM cart_bundles WHERE cart_id = $1) FROM cart_items WHERE cart_id = $1`, e.cart)
	}
	details := requireAppError(t, e.carts.AddBundle(e.ctx, e.cart, e.bundle, 4), http.StatusConflict, "OUT_OF_STOCK")
	require.Equal(t, e.hatVariant.String(), details["variantId"])
	require.Equal(t, "2/0", lines())

	e.exec(t, `UPDATE products SET status = 'draft' WHERE id = $1`, e.hatProduct)
	requireAppError(t, e.carts.AddBundle(e.ctx, e.cart, e.bundle, 1), http.StatusConflict, "BUNDLE_UNAVAILABLE")
	require.Equal(t, "2/0", lines())
	requireAppError(t, e.carts.AddBundle(e.ctx, e.cart, "00000000-0000-4000-8000-000000000001", 1), http.StatusNotFound, "NOT_FOUND")
	other := e.d.Tenant()
	foreign := e.d.Str(`INSERT INTO bundles(tenant_id, name, price) VALUES ($1, 'Set', 1) RETURNING id::text`, other)
	requireAppError(t, e.carts.AddBundle(e.ctx, e.cart, foreign, 1), http.StatusNotFound, "NOT_FOUND")
}

func TestConcurrentBundlesAddUp(t *testing.T) {
	e := newBundleEnv(t)
	var wg sync.WaitGroup
	for range 5 { // three hats are left
		wg.Add(1)
		go func() { defer wg.Done(); _ = e.carts.AddBundle(e.ctx, e.cart, e.bundle, 1) }()
	}
	wg.Wait()
	require.Equal(t, 3, e.d.Int(`SELECT qty FROM cart_bundles WHERE cart_id = $1`, e.cart))
	require.Equal(t, 2, e.d.Int(`SELECT count(*) FROM cart_items WHERE cart_id = $1`, e.cart), "one line each")
	require.Equal(t, 5+3, e.d.Int(`SELECT sum(qty)::int FROM cart_items WHERE cart_id = $1`, e.cart))
	require.EqualValues(t, 15000, e.draft().Totals.Discount)
}

func TestQuantityPrices(t *testing.T) {
	e := newBundleEnv(t)
	e.exec(t, `INSERT INTO product_price_tiers(product_id, tenant_id, min_qty, unit_price) SELECT product_id, $2, q, p FROM product_variants, (VALUES (3, 9000), (6, 8000)) t(q, p) WHERE id = $1`, e.variant, e.tenant)
	line := e.d.Str(`SELECT id::text FROM cart_items WHERE cart_id = $1`, e.cart)
	for qty, price := range map[int]int64{2: 10000, 3: 9000, 5: 9000, 6: 8000, 10: 8000} {
		require.NoError(t, e.carts.UpdateQty(e.ctx, e.cart, line, qty))
		require.Equal(t, int64(qty)*price, e.draft().Totals.Subtotal, "%d pieces", qty)
	}
	// The price follows the quantity without asking, also down to a few pieces.
	require.NoError(t, e.carts.UpdateQty(e.ctx, e.cart, line, 6))
	require.NoError(t, e.carts.UpdateQty(e.ctx, e.cart, line, 2))
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.EqualValues(t, 20000+15000, out.Total)
}

func TestQuantityPriceIsNeverHigher(t *testing.T) {
	e := newBundleEnv(t)
	e.exec(t, `INSERT INTO product_price_tiers(product_id, tenant_id, min_qty, unit_price) SELECT product_id, $2, 2, 9000 FROM product_variants WHERE id = $1`, e.variant, e.tenant)
	e.exec(t, `UPDATE product_variants SET price = 8000 WHERE id = $1`, e.variant)
	require.EqualValues(t, 16000, e.draft().Totals.Subtotal)
}

func TestOffersNeedTheirFeature(t *testing.T) {
	e := newBundleEnv(t)
	e.add(1)
	e.exec(t, `INSERT INTO product_price_tiers(product_id, tenant_id, min_qty, unit_price) SELECT product_id, $2, 2, 9000 FROM product_variants WHERE id = $1`, e.variant, e.tenant)
	e.svc.Pricer = cart.Pricer{}
	draft := e.draft()
	require.Equal(t, DraftTotals{Subtotal: 40000, Shipping: 15000, Total: 55000}, draft.Totals)
	require.Empty(t, draft.Bundles)
	e.order(draft.Totals)
}

func TestMergeBringsTheBundle(t *testing.T) {
	e := newBundleEnv(t)
	guest := e.d.Str(`INSERT INTO carts(anon_id, tenant_id) VALUES (gen_random_uuid()::text, $1) RETURNING id::text`, e.tenant)
	require.NoError(t, e.carts.AddBundle(e.ctx, guest, e.bundle, 1))
	merged, err := e.carts.Merge(e.ctx, guest, e.user)
	require.NoError(t, err)
	require.Equal(t, e.cart, merged)
	require.EqualValues(t, 5000, e.draft().Totals.Discount)
}
