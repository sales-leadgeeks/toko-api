package app

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// TestCartOwnership covers what the access matrix leaves out: a customer's cart
// used without a token, or with one that is no longer valid.
func TestCartOwnership(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("cap")
	code := "CAP" + c.run
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 201, body: obj{"code": code, "kind": "fixed_amount", "value": 5000}})
	guest := c.cart(item)
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": guest}}).str("data.cartId")
	line := c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, as: c.customer, want: 200}).str("data.items.0.id")

	add := obj{"productId": item.id, "variantId": item.variant, "qty": 1}
	quote := obj{"destination": "Jakarta", "courier": "jne"}
	for _, tc := range []struct {
		op       string
		path     []string
		body     any
		oldToken int
	}{
		{"GET /api/v1/carts/{id}", []string{cart}, nil, http.StatusOK},
		{"POST /api/v1/carts/{id}/apply-voucher", []string{cart}, obj{"code": code}, http.StatusOK},
		{"DELETE /api/v1/carts/{id}/voucher", []string{cart}, nil, http.StatusOK},
		{"POST /api/v1/carts/{id}/items", []string{cart}, add, http.StatusUnauthorized},
		{"PATCH /api/v1/carts/{id}/items/{itemId}", []string{cart, line}, obj{"qty": 5}, http.StatusUnauthorized},
		{"DELETE /api/v1/carts/{id}/items/{itemId}", []string{cart, line}, nil, http.StatusUnauthorized},
		{"POST /api/v1/carts/{id}/quote/shipping", []string{cart}, quote, http.StatusUnauthorized},
		{"POST /api/v1/carts/{id}/quote/tax", []string{cart}, nil, http.StatusUnauthorized},
	} {
		t.Run(tc.op, func(t *testing.T) {
			c := c.with(t)
			c.call(request{op: tc.op, path: tc.path, body: tc.body, as: account{token: "x.y.z"}, want: tc.oldToken})
			c.call(request{op: tc.op, path: tc.path, body: tc.body, as: c.owner, want: http.StatusNotFound})
			assert.Equal(t, 2, c.db.Int(`SELECT qty FROM cart_items WHERE id = $1`, line), "the line must be unchanged")
		})
	}
	c = c.with(t)
	c.call(request{op: "PATCH /api/v1/carts/{id}/items/{itemId}", path: []string{cart, line}, body: obj{"qty": 3}, want: 200})
	c.call(request{op: "PATCH /api/v1/carts/{id}/items/{itemId}", path: []string{cart, line}, body: obj{"qty": 2}, want: 200})

	t.Run("a line is reached through its own cart only", func(t *testing.T) {
		c := c.with(t)
		other := c.cart(item)
		foreign := c.call(request{op: "GET /api/v1/carts/{id}", path: []string{other}, want: 200}).str("data.items.0.id")
		c.call(request{op: "PATCH /api/v1/carts/{id}/items/{itemId}", path: []string{cart, foreign}, as: c.customer, body: obj{"qty": 9}, want: 404})
		c.call(request{op: "DELETE /api/v1/carts/{id}/items/{itemId}", path: []string{cart, foreign}, as: c.customer, want: 200})
		assert.Equal(t, 2, c.db.Int(`SELECT qty FROM cart_items WHERE id = $1`, foreign))
	})

	t.Run("a guest cart is reached by its id, with or without a token", func(t *testing.T) {
		c := c.with(t)
		other := c.cart(item)
		for _, as := range []account{{}, c.customer, {token: "x.y.z"}} {
			c.call(request{op: "GET /api/v1/carts/{id}", path: []string{other}, as: as, want: 200})
			c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{other}, as: as, body: add, want: 200})
		}
	})

	t.Run("adding to a line keeps its quantity in range", func(t *testing.T) {
		c := c.with(t)
		other := c.cart(item)
		c.exec(`UPDATE product_variants SET stock = 3000000 WHERE id = $1`, item.variant)
		most := obj{"productId": item.id, "qty": 600_000}
		c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{other}, body: most, want: 200})
		c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{other}, body: most, want: 400})
	})

	t.Run("merging the active cart keeps it", func(t *testing.T) {
		c := c.with(t)
		same := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": cart}}).str("data.cartId")
		assert.Equal(t, cart, same)
		active := c.call(request{op: "GET /api/v1/carts", query: "owner=me", as: c.customer, want: 200}).str("data.id")
		assert.Equal(t, cart, active)
	})

	t.Run("a merged guest cart belongs to the customer", func(t *testing.T) {
		require.Equal(t, c.customer.id, c.db.Str(`SELECT user_id::text FROM carts WHERE id = $1`, guest))
	})

	t.Run("client mistakes are told apart", func(t *testing.T) {
		c := c.with(t)
		for name, tc := range map[string]struct {
			body obj
			want int
		}{
			"product id":         {obj{"productId": "x", "qty": 1}, 400},
			"variant id":         {obj{"productId": item.id, "variantId": "x", "qty": 1}, 400},
			"campaign id":        {obj{"productId": item.id, "campaignId": "x", "qty": 1}, 400},
			"unknown product":    {obj{"productId": unknownID, "qty": 1}, 404},
			"unknown variant":    {obj{"productId": item.id, "variantId": unknownID, "qty": 1}, 404},
			"more than there is": {obj{"productId": item.id, "variantId": item.variant, "qty": 1 << 33}, 400},
		} {
			res := c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, as: c.customer, body: tc.body})
			assert.Equal(t, tc.want, res.status, "%s: %s", name, res.raw)
		}
		c.call(request{op: "GET /api/v1/carts/{id}", path: []string{"x"}, want: 400})
		c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, header: map[string]string{"X-Tenant-ID": "x"}, want: 400})
		c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, header: map[string]string{"X-Tenant-ID": pgfixture.UUIDString(c.db.Tenant())}, want: 404})
	})
}
