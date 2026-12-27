package checkout

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
)

func (e *checkoutEnv) paidPrice() int {
	return e.d.Int(`SELECT max(i.unit_price)::int FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.tenant_id = $1`, e.tenant)
}

func TestCheckoutNeverChargesMoreThanTheCartShowed(t *testing.T) {
	e := newCheckoutEnv(t)
	e.exec(t, `UPDATE product_variants SET price = 12000 WHERE id = $1`, e.variant)

	_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	requireAppError(t, err, http.StatusConflict, "PRICE_CHANGED")
	var app *common.AppError
	require.True(t, errors.As(err, &app))
	changes := app.Details.(map[string]any)["items"].([]cart.PriceChange)
	require.Len(t, changes, 1)
	require.Equal(t, [2]int64{10000, 12000}, [2]int64{changes[0].From, changes[0].To})
	e.requireNoOrder(t)
	require.Equal(t, 10, e.d.Stock(e.variant))

	// The shopper agrees after having seen the draft.
	_, err = e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	out, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, 12000, e.paidPrice())
	require.NotEmpty(t, out.OrderID)
}

func TestCheckoutChargesALowerPrice(t *testing.T) {
	e := newCheckoutEnv(t)
	e.exec(t, `UPDATE product_variants SET price = 7000 WHERE id = $1`, e.variant)
	_, err := e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, 7000, e.paidPrice())
}

func TestDraftShowsTheCurrentPrice(t *testing.T) {
	e := newCheckoutEnv(t)
	e.exec(t, `UPDATE product_variants SET price = 12000 WHERE id = $1`, e.variant)
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, int64(2*12000), draft.Totals.Subtotal)
	_, err = e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err, "the shopper saw the price in the draft")
}

func TestFlashSaleEndsWhileInTheCart(t *testing.T) {
	e := newCheckoutEnv(t)
	campaign := e.d.Str(`INSERT INTO flash_sale_campaigns(tenant_id, name, slug, status, starts_at, ends_at)
		VALUES ($1, 'S', 's', 'SCHEDULED', now() - interval '1 hour', now() + interval '1 hour') RETURNING id::text`, e.tenant)
	e.exec(t, `INSERT INTO flash_sale_items(campaign_id, product_id, sale_price, stock_limit)
		SELECT $1, product_id, 5000, 2 FROM product_variants WHERE id = $2`, campaign, e.variant)
	sale := func() {
		e.exec(t, `UPDATE cart_items SET campaign_id = $2, unit_price = 5000, subtotal = 5000 * qty WHERE cart_id = $1`, e.cart, campaign)
	}
	sale()
	draft, err := e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, int64(2*5000), draft.Totals.Subtotal, "a scheduled sale runs from its start without anybody switching it on")

	e.exec(t, `UPDATE flash_sale_items SET sold_count = 1 WHERE campaign_id = $1`, campaign)
	_, err = e.svc.Create(e.ctx, &e.user, e.input(nil))
	requireAppError(t, err, http.StatusConflict, "PRICE_CHANGED")
	draft, err = e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, int64(2*10000), draft.Totals.Subtotal, "too few are left at the sale price")

	e.exec(t, `UPDATE flash_sale_items SET sold_count = 0 WHERE campaign_id = $1`, campaign)
	sale()
	e.exec(t, `UPDATE flash_sale_campaigns SET ends_at = now() - interval '1 second' WHERE id = $1`, campaign)
	_, err = e.svc.Create(e.ctx, &e.user, e.input(nil))
	requireAppError(t, err, http.StatusConflict, "PRICE_CHANGED")
	_, err = e.svc.CreateDraft(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	_, err = e.svc.Create(e.ctx, &e.user, e.input(nil))
	require.NoError(t, err)
	require.Equal(t, 10000, e.paidPrice())
	require.Zero(t, e.d.Int(`SELECT sold_count FROM flash_sale_items WHERE campaign_id = $1`, campaign))
}
