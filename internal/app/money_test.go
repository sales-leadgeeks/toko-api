package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/jobs"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/platform"
)

func (c *contract) address() string {
	return c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 201, body: addressBody()}).str("data.id")
}

func (c *contract) pay(order string) {
	c.t.Helper()
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "settlement")})
}

func (c *contract) approvedReturn(order string) string {
	c.t.Helper()
	id := c.call(request{op: "POST /api/v1/orders/{orderId}/returns", path: []string{order}, as: c.customer, want: 201, body: obj{"reason": "batal"}}).str("data.id")
	c.call(request{op: "PATCH /api/v1/admin/returns/{returnId}", path: []string{id}, as: c.owner, want: 200, body: obj{"status": "APPROVED"}})
	return id
}

func (c *contract) status(order string) string {
	return c.db.Str(`SELECT o.status || ' ' || (SELECT string_agg(p.status::text, ',' ORDER BY p.created_at) FROM payments p WHERE p.order_id = o.id) FROM orders o WHERE o.id = $1`, order)
}

func (c *contract) stock(variant string) int {
	return c.db.Int(`SELECT stock FROM product_variants WHERE id = $1`, variant)
}

func (c *contract) expireOrders() {
	c.t.Helper()
	tenant, _ := common.ParseUUID(c.tenant)
	job := &jobs.CheckoutExpiryJob{
		Pool: c.db.Pool, Q: c.db.Q, Events: &events.Bus{Store: c.db.Q}, FallbackTTL: 15 * time.Minute, Grace: 10 * time.Minute, ProofHold: 72 * time.Hour, SilentAfter: 24 * time.Hour,
		Tenants: func(context.Context) ([]pgtype.UUID, error) { return []pgtype.UUID{tenant}, nil },
	}
	_, err := job.Run(context.Background())
	require.NoError(c.t, err)
}

// The cart charges the price of the variant, the lists show that of the product.
func TestNewPriceReachesTheCart(t *testing.T) {
	c := newContract(t)
	id := c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 201, body: obj{"title": "Topi", "slug": "topi-" + c.run, "price": 100000}}).str("data.id")
	c.call(request{op: "PATCH /api/v1/admin/products/{id}/stock", path: []string{id}, as: c.owner, want: 200, body: obj{"stock": 10}})
	variant := c.db.Str(`SELECT id::text FROM product_variants WHERE product_id = $1`, id)
	price := func() int { return c.db.Int(`SELECT price FROM product_variants WHERE id = $1`, variant) }
	patch := func(want int, body obj) {
		t.Helper()
		c.call(request{op: "PATCH /api/v1/admin/products/{id}", path: []string{id}, as: c.owner, want: want, body: body})
	}
	patch(204, obj{"price": 70000})
	require.Equal(t, 70000, price())
	cart := c.call(request{op: "POST /api/v1/carts", want: 201, body: obj{"anonId": "a" + c.run}}).str("data.cartId")
	added := c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, want: 200, body: obj{"productId": id, "qty": 1}})
	require.Equal(t, variant, added.str("data.items.0.variantId"), "the only variant")
	require.EqualValues(t, 70000, added.at("data.items.0.unitPrice"))

	patch(204, obj{"price": 80000, "variants": list{obj{"id": variant, "price": 70000}}})
	require.Equal(t, 80000, price(), "the product form repeats the old price of every variant")
	c.exec(`UPDATE product_variants SET price = 100000 WHERE id = $1`, variant) // as an older release left it
	patch(204, obj{"price": 75000, "variants": list{obj{"id": variant, "price": 100000}}})
	require.Equal(t, 75000, price(), "an only variant always follows")
	patch(204, obj{"variants": list{obj{"id": variant, "price": 60000}, obj{"sku": "XL-" + c.run, "stock": 5}}})
	patch(204, obj{"price": 90000})
	require.Equal(t, 60000, price(), "a price of its own stays")
	other := c.db.Str(`SELECT id::text FROM product_variants WHERE sku = $1`, "XL-"+c.run)
	both := func(product, first, second int) obj {
		return obj{"price": product, "variants": list{obj{"id": variant, "price": first}, obj{"id": other, "price": second}}}
	}
	patch(409, both(85000, 85000, 90000)) // is 90000 meant, or the old price of the product?
	require.Equal(t, 60000, price())
	patch(204, both(85000, 60000, 90000))
	require.Equal(t, 85000, c.db.Int(`SELECT price FROM product_variants WHERE id = $1`, other))
	patch(204, both(85000, 95000, 90000))
	require.Equal(t, 95000, price())
	patch(204, both(90000, 60000, 90000)) // none of them had the price of the product
	patch(204, obj{"price": 90000, "variants": list{obj{"id": variant, "price": 60000}}})
	require.Equal(t, 90000, c.db.Int(`SELECT price FROM product_variants WHERE sku = $1`, "XL-"+c.run), "without a price it costs what the product does")
	c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, want: 400, body: obj{"productId": id, "qty": 1}})
	patch(400, obj{"variants": list{obj{"id": variant, "price": -5}}})
	patch(400, obj{"variants": list{obj{"id": variant, "stock": -5}}})
}

// The product form sends the stock it was opened with.
func TestSavingAProductKeepsSales(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("st")
	c.pay(c.order(item, c.address()))
	require.Equal(t, 48, c.stock(item.variant))
	save := func(want int, stock, baseline any) response {
		t.Helper()
		v := obj{"id": item.variant, "stock": stock}
		if baseline != nil {
			v["stockBaseline"] = baseline
		}
		return c.call(request{op: "PATCH /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: want, body: obj{"description": "baru", "variants": list{v}}})
	}
	require.Contains(t, save(409, 50, nil).str("error.message"), "of variant "+c.db.Str(`SELECT sku FROM product_variants WHERE id = $1`, item.variant)+" (red) to 48: enter 48", "two were sold since")
	require.Equal(t, "Bahan katun", c.db.Str(`SELECT description FROM products WHERE id = $1`, item.id), "nothing is saved")
	save(204, 48, nil)
	save(204, 50, 50)
	require.Equal(t, 48, c.stock(item.variant))
	require.EqualValues(t, 48, save(409, 60, 50).at("error.details.stock"))
	save(204, 50, 48)
	require.Equal(t, 50, c.stock(item.variant), "meant like this")
	save(204, 45, nil)
	require.Equal(t, 45, c.stock(item.variant))

	// The form is open while an order holds two pieces, which come back.
	c.order(item, c.address())
	c.exec(`UPDATE payments SET expires_at = now() - interval '1 hour' WHERE status = 'PENDING' AND tenant_id = $1`, c.tenant)
	c.expireOrders()
	require.Contains(t, save(409, 43, nil).str("error.message"), "to 45: enter 45")
	save(204, 43, 45)
	require.Equal(t, 43, c.stock(item.variant))

	// Orders took four pieces and gave three back.
	c.order(item, c.address())
	c.order(item, c.address())
	c.exec(`UPDATE inventory_reservations SET qty = 3, created_at = now() - interval '20 hours', updated_at = now() WHERE variant_id = $1 AND status IN ('RELEASED', 'EXPIRED')`, item.variant)
	require.Equal(t, 39, c.stock(item.variant))
	save(409, 40, nil)
}

func TestRefundedOrderIsNotPacked(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("rf")
	order := c.order(item, c.address())
	c.pay(order)
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200, body: obj{"method": "manual"}})
	require.Equal(t, "PAID REFUNDED", c.status(order))
	for _, r := range []request{
		{op: "POST /api/v1/admin/orders/{id}/shipment", body: obj{"courier": "jne", "trackingNumber": "X" + c.run}},
		{op: "PATCH /api/v1/admin/orders/{id}/status", body: obj{"status": "PACKED"}},
	} {
		r.path, r.as, r.want = []string{order}, c.owner, 409
		require.Equal(t, "ORDER_REFUNDED", c.call(r).str("error.code"))
	}
	c.exec(`UPDATE orders SET status = 'PACKED' WHERE id = $1`, order) // packed while the refund was made
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 409, body: obj{"status": "SHIPPED"}})
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "CANCELLED"}})
	require.Equal(t, 50, c.stock(item.variant))

	kept := c.order(item, c.address())
	c.pay(kept)
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{kept}, as: c.owner, want: 204, body: obj{"status": "PACKED"}})
	cancel := request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{kept}, as: c.owner, want: 409, body: obj{"status": "CANCELLED"}}
	c.call(cancel)
	shipment := c.db.Str(`INSERT INTO shipments(tenant_id, order_id, status, courier) VALUES ($1, $2, 'PENDING', 'jne') RETURNING id::text`, c.tenant, kept)

	// The provider takes the money back: nothing is left to send it for.
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(kept, "chargeback")})
	send := cancel
	send.body = obj{"status": "SHIPPED"}
	require.Equal(t, "PAYMENT_REVERSED", c.call(send).str("error.code"))
	seen := c.call(request{op: "GET /api/v1/admin/orders", as: c.owner, want: 200})
	require.Equal(t, []any{kept, true, order, false}, []any{seen.at("data.0.id"), seen.at("data.0.paymentReversed"), seen.at("data.1.id"), seen.at("data.1.paymentReversed")})
	require.Equal(t, true, c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{kept}, as: c.owner, want: 200}).at("data.paymentReversed"))
	cancel.want = 204
	c.call(cancel)
	require.Equal(t, "REFUNDED", c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{kept}, as: c.customer, want: 200}).str("data.status"), "the customer has the money")
	require.Equal(t, 50, c.stock(item.variant))
	owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
	require.Equal(t, []any{kept, true}, []any{owed.at("data.0.orderId"), owed.at("data.0.reversed")}, "nobody has to pay the customer")
	c.call(request{op: "POST /api/v1/webhooks/shipping/{courier}", path: []string{"jne"}, header: map[string]string{"X-Webhook-Secret": "contract"}, want: 204, body: obj{"orderId": kept, "externalStatus": "in_transit"}})
	require.Zero(t, c.db.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1`, shipment), "no mail about a parcel nobody is to get")
}

func TestUnpaidOrdersHoldLittleStock(t *testing.T) {
	c := newContract(t, "CHECKOUT_MAX_UNPAID_ORDERS=2")
	item, address := c.seedCatalog("up"), c.address()
	first, second := c.order(item, address), c.order(item, address)
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	again := request{op: "POST /api/v1/checkout", as: c.customer, want: 409, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}}
	require.Equal(t, "TOO_MANY_UNPAID_ORDERS", c.call(again).str("error.code"))
	c.exec(`UPDATE orders SET created_at = created_at - interval '4 days' WHERE user_id = $1`, c.customer.id)
	require.EqualValues(t, 2, c.unpaid(), "their payment links are open")
	c.exec(`UPDATE payments SET expires_at = expires_at - interval '4 days' WHERE order_id IN ($1, $2)`, first, second)
	require.Zero(t, c.unpaid(), "old ones wait for the worker only")
	c.exec(`UPDATE payments SET expires_at = expires_at + interval '4 days' WHERE order_id IN ($1, $2)`, first, second)
	c.exec(`UPDATE orders SET created_at = created_at + interval '4 days' WHERE user_id = $1`, c.customer.id)
	c.pay(second)
	again.want = 201
	c.call(again)

	proof, kind := multipartBody("proof", "proof.png", "image/png", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2000)...))
	upload := request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{first}, as: c.customer, raw: proof, contentType: kind, want: 201}
	c.call(upload)
	c.call(upload)
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.proof_uploaded' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, first))
	c.exec(`INSERT INTO payment_proofs(order_id, user_id, filename, content_type, content) SELECT $1, $2, 'x', 'image/png', 'x' FROM generate_series(1, 18)`, second, c.customer.id)
	upload.want = 409
	require.Equal(t, "PROOF_LIMIT_REACHED", c.call(upload).str("error.code"))

	bulk := c.call(request{op: "POST /api/v1/admin/orders/bulk/status", as: c.owner, want: 200, body: obj{"orderIds": list{first, second}, "status": "CANCELLED"}})
	require.Equal(t, first+" "+second+" INVALID_STATE", bulk.str("data.updated.0")+" "+bulk.str("data.failed.0.orderId")+" "+bulk.str("data.failed.0.code"))
}

func (c *contract) unpaid() int64 {
	user, _ := common.ParseUUID(c.customer.id)
	tenant, _ := common.ParseUUID(c.tenant)
	n, err := c.db.Q.CountUnpaidOrders(context.Background(), dbgen.CountUnpaidOrdersParams{TenantID: tenant, UserID: user})
	require.NoError(c.t, err)
	return n
}

func TestCheckoutsAtTheSameTimeCountEachOther(t *testing.T) {
	c := newContract(t, "CHECKOUT_MAX_UNPAID_ORDERS=2", "DB_MAX_OPEN_CONNS=10")
	item, address := c.seedCatalog("pc"), c.address()
	var sent sync.WaitGroup
	for range 8 {
		body := fmt.Sprintf(`{"cartId":%q,"shippingAddressId":%q,"shippingService":"jne-REG","paymentMethod":"bank_transfer"}`, c.cart(item), address)
		sent.Go(func() {
			c.from("198.51.100.9", http.MethodPost, "/api/v1/checkout", body, "Authorization", "Bearer "+c.customer.token, "X-Tenant-ID", c.tenant)
		})
	}
	sent.Wait()
	require.EqualValues(t, 2, c.unpaid())
}

func TestTransferKeepsThePaymentMethodOfTheOrder(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("tf"), c.address())
	c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{order}, as: c.owner, want: 200})
	detail := c.call(request{op: "GET /api/v1/orders/{orderId}", path: []string{order}, as: c.customer, want: 200})
	require.Equal(t, "bank_transfer paid", detail.str("data.payment.method")+" "+detail.str("data.payment.status"))
}

func TestCancellingWithAProofTellsStaff(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("pf"), c.address())
	proof, kind := multipartBody("proof", "proof.png", "image/png", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2000)...))
	c.call(request{op: "POST /api/v1/payments/{orderId}/proof", path: []string{order}, as: c.customer, raw: proof, contentType: kind, want: 201})
	c.call(request{op: "POST /api/v1/orders/{orderId}/cancel", path: []string{order}, as: c.customer, want: 200})
	require.Equal(t, "CANCELLED customer 1", c.db.Str(`SELECT payload->>'status' || ' ' || (payload->>'source') || ' ' || (payload->>'proofCount') FROM domain_events WHERE aggregate_id = $1 AND topic = 'payment.proof_unreviewed' AND NOT payload ? 'email'`, order))
}

func TestCardUnderReviewKeepsItsOrder(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("cr"), c.address())
	callback := c.midtransCallback(order, "capture")
	for _, step := range []struct{ fraud, want string }{{"challenge", "PENDING_PAYMENT PENDING"}, {"accept", "PAID PAID"}} {
		callback["fraud_status"] = step.fraud
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: callback})
		c.exec(`UPDATE payments SET expires_at = expires_at - interval '30 minutes' WHERE order_id = $1`, order)
		c.expireOrders()
		require.Equal(t, step.want, c.status(order))
	}
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM payment_events e JOIN payments p ON p.id = e.payment_id WHERE p.order_id = $1 AND e.payload->>'fraud_status' = 'challenge'`, order))

	// A refused try from before the one that was paid says nothing about the money.
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "deny")})
	require.Zero(t, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND data->>'adminOrderId' = $1`, order))
	require.Zero(t, c.db.Int(`SELECT count(*) FROM payment_events e JOIN payments p ON p.id = e.payment_id WHERE p.order_id = $1 AND e.status = 'FAILED'`, order))

	// Taken back later, also after a part was refunded: staff find it on the payment, the order waits for them.
	c.exec(`UPDATE payments SET status = 'PARTIALLY_REFUNDED', refunded_amount = 1 WHERE order_id = $1`, order)
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "chargeback")})
	require.Equal(t, "PAID PARTIALLY_REFUNDED", c.status(order))
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM payment_events e JOIN payments p ON p.id = e.payment_id WHERE p.order_id = $1 AND e.status = 'FAILED'`, order))
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order))
}

// Staff can confirm a card that is under review. When Midtrans refuses it then, they were wrong.
func TestRefusalOfAPaymentThatStaffConfirmed(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("rs"), c.address())
	callback := c.midtransCallback(order, "capture")
	callback["fraud_status"] = "challenge"
	hook := request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: callback}
	c.call(hook)
	c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{order}, as: c.owner, want: 200, body: obj{"method": "gateway"}})
	status := request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "PACKED"}}
	c.call(status)
	hook.body = c.midtransCallback(order, "deny")
	c.call(hook)
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order))
	status.body = obj{"status": "CANCELLED"}
	c.call(status)
}

// Midtrans has created the payment, but its answer got lost.
func TestALostPaymentLinkIsReplaced(t *testing.T) {
	taken := map[string]bool{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Details struct {
				ID string `json:"order_id"`
			} `json:"transaction_details"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if taken[in.Details.ID] {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(obj{"error_messages": list{"transaction_details.order_id sudah digunakan"}})
			return
		}
		taken[in.Details.ID] = true
		if len(taken) == 1 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(obj{"token": "t2", "redirect_url": "https://pay.test/t2"})
	}))
	defer gateway.Close()
	c := newContract(t, "PAYMENT_PROVIDER=midtrans", "MIDTRANS_BASE_URL="+gateway.URL, "RETRY_MAX_ATTEMPTS=1")
	item, address := c.seedCatalog("ll"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	order := c.db.Str(`SELECT id::text FROM orders WHERE user_id = $1`, c.customer.id)
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": order}})
	require.Regexp(t, "^"+order+"-[0-9a-z]+$", c.db.Str(`SELECT provider_reference FROM payments WHERE order_id = $1`, order))
}

// The shop has the money of the try that was paid.
func TestWhatHappensToAnEarlierTry(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("et"), c.address())
	send := func(status, transaction string) {
		body := c.midtransCallback(order, status)
		body["transaction_id"] = transaction
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: body})
	}
	reversals := func() int {
		return c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order)
	}
	send("settlement", "t-2")
	send("cancel", "t-1")
	require.Zero(t, reversals())
	returned := c.approvedReturn(order)
	send("cancel", "t-2")
	require.Equal(t, 1, reversals())
	refused := c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{returned}, as: c.owner, want: 409, body: obj{"method": "manual"}})
	require.Equal(t, "PAYMENT_REVERSED", refused.str("error.code"))
}

func TestNobodyIsAskedToPayForAnOrderThatEnded(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("np"), c.address())
	steps := request{op: "GET /api/v1/payments/{orderId}/instructions", path: []string{order}, as: c.customer, want: 200}
	c.call(steps)
	c.call(request{op: "POST /api/v1/orders/{orderId}/cancel", path: []string{order}, as: c.customer, want: 200})
	steps.want = 409
	c.call(steps)
}

// Customers know the number of their order, not its id.
func TestAnOrderIsFoundByItsNumber(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("nr"), c.address())
	c.pay(order)
	number := c.db.Str(`SELECT order_number FROM orders WHERE id = $1`, order)
	ticket := request{op: "POST /api/v1/support/tickets", as: c.customer, want: 201, body: obj{"subject": "Paket", "message": "Kapan?", "orderId": strings.ToLower(number)}}
	c.call(ticket)
	require.Equal(t, order, c.db.Str(`SELECT order_id::text FROM support_tickets WHERE tenant_id = $1`, c.tenant))
	stranger := c.register("stranger")
	ticket.as, ticket.want = stranger, 404
	c.call(ticket)
	back := request{op: "POST /api/v1/orders/{orderId}/returns", path: []string{number}, as: stranger, want: 404, body: obj{"reason": "Rusak"}}
	c.call(back)
	back.as, back.want = c.customer, 201
	require.Equal(t, order, c.call(back).str("data.orderId"))
	back.path, back.want = []string{"ORD-1"}, 404
	c.call(back)
}

// The form of staff stores codes in capitals.
func TestAVoucherCodeInSmallLetters(t *testing.T) {
	c := newContract(t)
	code := "HEMAT" + strings.ToUpper(c.run[:4])
	c.exec(`INSERT INTO vouchers(tenant_id, code, value, kind, min_spend) VALUES ($1, $2, 1000, 'fixed_amount', 0)`, c.tenant, code)
	cart := c.cart(c.seedCatalog("vc"))
	apply := request{op: "POST /api/v1/carts/{id}/apply-voucher", path: []string{cart}, want: 200, body: obj{"code": strings.ToLower(code)}}
	c.call(apply)
	require.Equal(t, code, c.db.Str(`SELECT applied_voucher_code FROM carts WHERE id = $1`, cart))
	apply.want, apply.body = 400, obj{"code": "nope"}
	c.call(apply)
}

// Staff saw the payment in the dashboard of the provider before its callbacks arrived. An
// earlier try of the customer had been refused.
func TestCallbacksAfterStaffConfirmedAPayment(t *testing.T) {
	c := newContract(t)
	for name, callbacks := range map[string][][2]string{
		"paid try first":    {{"settlement", "t-2"}, {"deny", "t-1"}, {"cancel", "t-1"}},
		"refused try first": {{"deny", "t-1"}, {"settlement", "t-2"}},
	} {
		order := c.order(c.seedCatalog(strings.ReplaceAll(name, " ", "")), c.address())
		c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{order}, as: c.owner, want: 200, body: obj{"method": "gateway"}})
		for _, callback := range callbacks {
			body := c.midtransCallback(order, callback[0])
			body["transaction_id"] = callback[1]
			c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: body})
		}
		last := c.db.Str(`SELECT COALESCE((SELECT title FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2 ORDER BY created_at DESC LIMIT 1), '')`, c.owner.id, order)
		if callbacks[0][0] == "deny" {
			require.Equal(t, "Pembayaran ternyata diterima", last, name)
		} else {
			require.Empty(t, last, name)
		}
		c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200, body: obj{"method": "manual"}})
	}
}

// The first delivery of the settlement got lost, and its repetition comes after the end of
// the same transaction.
func TestAPaymentTakenBackBeforeItWasTold(t *testing.T) {
	c := newContract(t)
	for i, earlier := range []string{"", "deny"} {
		order := c.order(c.seedCatalog(fmt.Sprintf("tb%d", i)), c.address())
		for _, callback := range [][2]string{{earlier, "t-1"}, {"cancel", "t-2"}, {"settlement", "t-2"}} {
			if callback[0] == "" {
				continue
			}
			body := c.midtransCallback(order, callback[0])
			body["transaction_id"] = callback[1]
			c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: body})
		}
		owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
		require.Equal(t, []any{order, true}, []any{owed.at("data.0.orderId"), owed.at("data.0.reversed")}, "after %q", earlier)
		require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order))
	}
}

// Money that leaves the store without an effect on the order.
func TestStaffHearOfEveryChargeback(t *testing.T) {
	c := newContract(t)
	told := func(order string) string {
		return c.db.Str(`SELECT COALESCE((SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2 ORDER BY created_at DESC LIMIT 1), '')`, c.owner.id, order)
	}
	order := c.order(c.seedCatalog("cb"), c.address())
	hook := request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "partial_chargeback")}
	c.call(hook)
	require.Empty(t, told(order), "nothing was paid yet")
	c.pay(order)
	partial := c.midtransCallback(order, "partial_chargeback")
	partial["transaction_id"] = "t-1"
	hook.body = partial
	c.call(hook)
	require.Contains(t, told(order), "sebagian")
	require.Equal(t, "PAID PAID", c.status(order))
	require.Equal(t, false, c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{order}, as: c.owner, want: 200}).at("data.paymentReversed"), "most of the money is there")

	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200, body: obj{"method": "manual"}})
	hook.body = c.midtransCallback(order, "chargeback")
	c.call(hook)
	require.Contains(t, told(order), "membayar dua kali")
	require.Equal(t, "PAID REFUNDED", c.status(order))

	// Staff mark the payment because of a chargeback, and the provider tells of it again.
	order = c.order(c.seedCatalog("cc"), c.address())
	c.pay(order)
	hook.body = c.midtransCallback(order, "chargeback")
	c.call(hook)
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "CANCELLED"}})
	c.call(request{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: []string{c.db.Str(`SELECT id::text FROM payments WHERE order_id = $1`, order)}, as: c.owner, want: 200})
	again := c.midtransCallback(order, "chargeback")
	again["status_message"] = "again"
	hook.body = again
	c.call(hook)
	require.NotContains(t, told(order), "membayar dua kali")
}

// Somebody refunds in the dashboard of the provider instead of here.
func TestARefundInTheDashboardOfTheProvider(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("dr")
	told := func(order string) string {
		return c.db.Str(`SELECT COALESCE((SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2 ORDER BY created_at DESC LIMIT 1), '')`, c.owner.id, order)
	}
	send := func(order, status string) {
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, status)})
	}
	order := c.order(item, c.address())
	c.pay(order)
	send(order, "partial_refund")
	require.Contains(t, told(order), "Sebagian")
	pack := request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 409, body: obj{"status": "PACKED"}}
	send(order, "refund")
	require.Contains(t, told(order), "Jangan transfer apa pun")
	require.Equal(t, "PAYMENT_REVERSED", c.call(pack).str("error.code"))
	pack.want, pack.body = 204, obj{"status": "CANCELLED"}
	c.call(pack)
	owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
	require.Equal(t, []any{order, true}, []any{owed.at("data.0.orderId"), owed.at("data.0.reversed")})
	require.Equal(t, "REFUNDED", c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{order}, as: c.customer, want: 200}).str("data.status"))

	// Staff record a return that they refunded there. A chargeback after that is money lost twice.
	order = c.order(item, c.address())
	c.pay(order)
	record := request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 409}
	send(order, "refund")
	require.Contains(t, c.call(record).str("error.message"), "record it with method manual")
	record.want, record.body = 200, obj{"method": "manual"}
	c.call(record)
	require.Equal(t, "PAID REFUNDED", c.status(order))
	require.NotContains(t, told(order), "dua kali")

	order = c.order(item, c.address())
	c.pay(order)
	send(order, "refund")
	send(order, "chargeback")
	require.Contains(t, told(order), "membayar dua kali")

	// The whole amount left the store, so a smaller one on record would release the order.
	order = c.order(item, c.address())
	c.pay(order)
	record.path, record.want, record.body = []string{c.approvedReturn(order)}, 409, obj{"method": "manual", "amount": 1000}
	send(order, "refund")
	require.Contains(t, told(order), "metode manual")
	c.call(record)

	// A part: the button for the refund would pay it a second time.
	order = c.order(item, c.address())
	c.pay(order)
	send(order, "partial_refund")
	record.path, record.want, record.body = []string{c.approvedReturn(order)}, 409, obj{"amount": 1000}
	require.Equal(t, "REFUNDED_OUTSIDE", c.call(record).str("error.code"))
	record.body = obj{"method": "manual"} // would book the whole payment
	require.Equal(t, "REFUNDED_OUTSIDE", c.call(record).str("error.code"))
	record.want, record.body = 200, obj{"method": "manual", "amount": 1000}
	c.call(record)

	// Nothing is sent while the outcome of a refund is open.
	order = c.order(item, c.address())
	c.pay(order)
	open := c.db.Str(`INSERT INTO refunds(tenant_id, return_id, order_id, payment_id, provider, provider_ref, amount, reason, status, provider_status)
		SELECT $1, $2, $3, id, 'midtrans', '', 1000, 'x', 'PENDING', 'UNKNOWN' FROM payments WHERE order_id = $3 RETURNING id::text`, c.tenant, c.approvedReturn(order), order)
	pack.path, pack.want, pack.body = []string{order}, 409, obj{"status": "PACKED"}
	require.Equal(t, "REFUND_IN_PROGRESS", c.call(pack).str("error.code"))
	c.exec(`UPDATE refunds SET status = 'FAILED' WHERE id = $1`, open)
	pack.want = 204
	c.call(pack)

	// The provider refused a refund from here, so staff went to its dashboard.
	order = c.order(item, c.address())
	c.pay(order)
	c.exec(`INSERT INTO refunds(tenant_id, return_id, order_id, payment_id, provider, provider_ref, amount, reason, status)
		SELECT $1, $2, $3, id, 'midtrans', '', 1000, 'x', 'FAILED' FROM payments WHERE order_id = $3`, c.tenant, c.approvedReturn(order), order)
	send(order, "refund")
	require.Contains(t, told(order), "Jangan transfer apa pun")
	pack.path, pack.want, pack.body = []string{order}, 409, obj{"status": "PACKED"}
	c.call(pack)

	// A refund that was made here is known, and the provider tells of it, too.
	order = c.order(item, c.address())
	c.pay(order)
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200, body: obj{"method": "manual"}})
	send(order, "partial_refund")
	send(order, "refund")
	require.Empty(t, told(order))
	require.Equal(t, false, c.call(request{op: "GET /api/v1/admin/orders/{id}", path: []string{order}, as: c.owner, want: 200}).at("data.paymentReversed"))
}

// A line gets its variant with the new prices, and the parcel another weight.
func TestAFailedSecondQuoteShowsNoPrices(t *testing.T) {
	c := newContract(t, "RATE_LIMIT_COURIER_MAX=1")
	item, address := c.seedCatalog("fq"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.exec(`UPDATE cart_items SET variant_id = NULL WHERE cart_id = $1`, cart)
	c.exec(`UPDATE product_variants SET price = price + 50000, weight_gram = 7777 WHERE id = $1`, item.variant)
	shown := c.db.Int(`SELECT unit_price FROM cart_items WHERE cart_id = $1`, cart)
	draft := request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 429, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}}
	c.call(draft)
	require.Equal(t, shown, c.db.Int(`SELECT unit_price FROM cart_items WHERE cart_id = $1`, cart))
}

// Every payment link keeps the stock of the order for its time.
func TestAnOldOrderGetsNoOtherPaymentLink(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("ol"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	checkout := request{op: "POST /api/v1/checkout", as: c.customer, want: 201, header: map[string]string{"Idempotency-Key": "old-" + c.run}, body: obj{
		"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}}
	order := c.call(checkout).str("data.orderId")
	links := func() int { return c.db.Int(`SELECT count(*) FROM payments WHERE order_id = $1`, order) }
	intent := request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": order}}
	end := func() {
		c.exec(`UPDATE payments SET expires_at = now() - interval '1 minute' WHERE order_id = $1`, order)
	}

	end()
	c.exec(`UPDATE orders SET created_at = now() - interval '110 minutes' WHERE id = $1`, order)
	c.call(intent)
	require.Equal(t, 2, links())
	c.exec(`UPDATE orders SET created_at = now() - interval '121 minutes' WHERE id = $1`, order)
	c.call(intent) // the link that is open is good until its end
	end()
	intent.want = 409
	require.Contains(t, c.call(intent).str("error.message"), "silakan pesan ulang")
	c.exec(`INSERT INTO payment_proofs(order_id, user_id, filename, content_type, content) VALUES ($1, $2, 'a.png', 'image/png', 'x')`, order, c.customer.id)
	waiting := c.call(intent)
	require.Equal(t, "PROOF_UNDER_REVIEW", waiting.str("error.code"))
	require.Contains(t, waiting.str("error.message"), "jangan membayar atau memesan lagi")
	checkout.want = 200
	c.call(checkout)
	require.Equal(t, 2, links())
}

// The customer paid through two links, and staff refund the one that settled the order.
func TestTheOtherOfTwoPaymentsStaysTheCustomers(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("tw"), c.address())
	c.pay(order)
	c.exec(`INSERT INTO payments(order_id, tenant_id, provider, status, amount, provider_reference) SELECT id, tenant_id, 'midtrans', 'PENDING', pricing_total, id::text || '-two' FROM orders WHERE id = $1`, order)
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order+"-two", "settlement", order)})
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "refund")})
	text := c.db.Str(`SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order)
	require.Contains(t, text, "kembalikan pembayaran yang lain itu kepada pelanggan")
	require.Contains(t, text, "referensi "+order+")")
	owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
	require.Equal(t, []any{order + "-two", false, false}, []any{owed.at("data.0.reference"), owed.at("data.0.reversed"), owed.at("data.0.refundInProgress")})

	// The customer waits for that money, so nobody says that it was returned.
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "CANCELLED"}})
	require.Equal(t, "REFUND_PENDING", c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{order}, as: c.customer, want: 200}).str("data.status"))

	// With the goods on their way, that payment is the one that pays for them.
	c.exec(`UPDATE orders SET status = 'SHIPPED' WHERE id = $1`, order)
	owed = c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
	require.Equal(t, true, owed.at("data.0.reversed"))
}

// A part was refunded here, and somebody refunded the rest in the dashboard.
func TestStaffHearOfTheRestThatWasRefundedOutside(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("rs"), c.address())
	c.pay(order)
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200, body: obj{"amount": 1000}})
	told := func() int {
		return c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order)
	}
	for _, tc := range []struct {
		status string
		want   int
	}{{"partial_refund", 0}, {"refund", 1}} {
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, tc.status)})
		require.Equal(t, tc.want, told(), tc.status)
	}
	// The order and the list say the same as the notice.
	status := request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 409, body: obj{"status": "PACKED"}}
	require.Equal(t, "PAYMENT_REVERSED", c.call(status).str("error.code"))
	c.exec(`UPDATE orders SET status = 'PACKED' WHERE id = $1`, order)
	status.want, status.body = 204, obj{"status": "CANCELLED"}
	c.call(status)
	owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
	require.Equal(t, true, owed.at("data.0.reversed"))
	require.Equal(t, "REFUNDED", c.call(request{op: "GET /api/v1/payments/{orderId}/status", path: []string{order}, as: c.customer, want: 200}).str("data.status"))
}

// Paid twice, sent, and the customer returns it. Somebody refunds the first payment outside.
func TestTheSecondPaymentWaitsForTheReturn(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("wr"), c.address())
	c.pay(order)
	c.exec(`INSERT INTO payments(order_id, tenant_id, provider, status, amount, provider_reference) SELECT id, tenant_id, 'midtrans', 'PENDING', pricing_total, id::text || '-two' FROM orders WHERE id = $1`, order)
	send := func(reference, status string) {
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(reference, status, order)})
	}
	told := func() string {
		return c.db.Str(`SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2 ORDER BY created_at DESC, id LIMIT 1`, c.owner.id, order)
	}
	shown := func() []any {
		owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
		return []any{owed.at("data.0.reference"), owed.at("data.0.reversed"), owed.at("data.0.refundInProgress")}
	}
	send(order+"-two", "settlement")
	refund := c.approvedReturn(order)
	c.exec(`UPDATE orders SET status = 'DELIVERED' WHERE id = $1`, order)
	send(order+"-two", "partial_refund")
	require.Contains(t, told(), "Jangan catat pada pengajuan retur")

	send(order, "refund")
	require.Contains(t, told(), "setelah retur itu selesai")
	require.Equal(t, []any{order + "-two", false, true}, shown(), "the return decides")
	second := c.db.Str(`SELECT id::text FROM payments WHERE provider_reference = $1`, order+"-two")
	mark := request{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: []string{second}, as: c.owner, want: 409}
	c.call(mark)
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{refund}, as: c.owner, want: 200, body: obj{"method": "manual"}})
	require.Equal(t, []any{order + "-two", false, false}, shown(), "the goods come back, so it is the customer's")
	mark.want = 200
	c.call(mark)
}

// The same with a chargeback: its return cannot be refunded, but the other payment is owed
// as soon as the goods are back.
func TestTheSecondPaymentIsOwedWhenTheGoodsAreBack(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("gb")
	paidTwice := func(status string) (order, back string) {
		order = c.order(item, c.address())
		c.pay(order)
		c.exec(`INSERT INTO payments(order_id, tenant_id, provider, status, amount, provider_reference) SELECT id, tenant_id, 'midtrans', 'PENDING', pricing_total, id::text || '-two' FROM orders WHERE id = $1`, order)
		callback := request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order+"-two", "settlement", order)}
		c.call(callback)
		back = c.approvedReturn(order)
		c.exec(`UPDATE orders SET status = $2 WHERE id = $1`, order, status)
		callback.body = c.midtransCallback(order, "chargeback")
		c.call(callback)
		return order, back
	}
	told := func(order string) string {
		return c.db.Str(`SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order)
	}
	order, _ := paidTwice("PAID")
	require.Contains(t, told(order), "batalkan pesanan", "nothing was sent")
	order, back := paidTwice("DELIVERED")
	require.Contains(t, told(order), "Begitu barang diterima kembali")
	shown := func() []any {
		owed := c.call(request{op: "GET /api/v1/admin/payments/refund-needed", as: c.owner, want: 200})
		return []any{owed.at("data.0.reversed"), owed.at("data.0.refundInProgress")}
	}
	mark := request{op: "POST /api/v1/admin/payments/{id}/mark-refunded", path: []string{c.db.Str(`SELECT id::text FROM payments WHERE provider_reference = $1`, order+"-two")}, as: c.owner, want: 409}
	require.Equal(t, []any{false, true}, shown())
	c.call(mark)
	c.exec(`UPDATE returns SET status = 'RECEIVED' WHERE id = $1`, back)
	refused := c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{back}, as: c.owner, want: 409, body: obj{}})
	require.Contains(t, refused.str("error.message"), "return the other payment")
	require.Equal(t, []any{false, false}, shown())
	mark.want = 200
	c.call(mark)
}

// Without a rate the shopper sees no draft, and no new prices.
func TestAFailedDraftShowsNoPrices(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("fd"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, as: c.customer, want: 200})
	c.exec(`UPDATE product_variants SET price = price + 50000 WHERE id = $1`, item.variant)
	c.call(request{op: "POST /api/v1/checkout/draft", as: c.customer, want: 400, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-NONE"}})
	refused := c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 409, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	require.Equal(t, "PRICE_CHANGED", refused.str("error.code"))
}

// The guest cart showed a lower price than the customer's own cart. After the merge the
// checkout must not charge the higher one without a word.
func TestAMergeKeepsThePriceThatWasShown(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("mp"), c.address()
	merge := func(guest string) string {
		return c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": guest}}).str("data.cartId")
	}
	price := func(change int) {
		c.exec(`UPDATE product_variants SET price = price + $2 WHERE id = $1`, item.variant, change)
	}
	cart := merge(c.cart(item))
	price(-2000)
	guest := c.cart(item)
	price(2000)
	require.Equal(t, cart, merge(guest))
	refused := c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 409, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	require.Equal(t, "PRICE_CHANGED", refused.str("error.code"))
}

// The order stays paid when only its second payment is taken back.
func TestSecondPaymentTakenBack(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("sp"), c.address())
	c.call(request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{order}, as: c.owner, want: 200})
	status := request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "PACKED"}}
	c.call(status)
	for _, step := range []string{"settlement", "cancel"} {
		c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, step)})
	}
	require.Contains(t, c.db.Str(`SELECT body FROM notifications WHERE type = 'payment.reversed' AND user_id = $1 AND data->>'adminOrderId' = $2`, c.owner.id, order), "Jangan transfer")
	status.body, status.want = obj{"status": "CANCELLED"}, 409
	c.call(status)
}

func TestEndlessStock(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("es")
	many := list{}
	for i := range 3 {
		many = append(many, obj{"sku": fmt.Sprintf("ES%d-%s", i, c.run), "stock": 999_999_999})
	}
	save := request{op: "PATCH /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: 204, body: obj{"variants": many}}
	c.call(save)
	c.call(request{op: "GET /api/v1/products", want: 200})
	c.call(request{op: "GET /api/v1/products/{slug}", path: []string{item.slug}, want: 200})
	c.call(request{op: "GET /api/v1/admin/products", as: c.owner, want: 200})
	require.EqualValues(t, 2147483647, c.call(request{op: "GET /api/v1/admin/products/{id}", path: []string{item.id}, as: c.owner, want: 200}).at("data.stock"))
	save.body, save.want = obj{"variants": list{obj{"id": item.variant, "stock": 1_000_000_001}}}, 400
	c.call(save)
	stock := request{op: "PATCH /api/v1/admin/inventory/{variantId}", path: []string{item.variant}, as: c.owner, want: 400, body: obj{"stock": 1_000_000_001}}
	c.call(stock)
	for _, r := range []request{stock, {op: "PATCH /api/v1/admin/products/{id}/stock", path: []string{item.id}, as: c.owner, want: 400}} {
		r.body = obj{"stock": 8991234567890} // the barcode of a product
		require.Contains(t, c.call(r).str("error.message"), "8991234567890 is too large")
	}
	save.body = obj{"variants": list{obj{"id": item.variant, "stock": 8991234567890}}}
	require.Contains(t, c.call(save).str("error.message"), "8991234567890 is too large")
	c.call(request{op: "POST /api/v1/admin/products/bulk/stock", as: c.owner, want: 422, body: obj{"items": list{obj{"variantId": item.variant, "delta": 1_000_000_000}}}})
	require.Contains(t, c.call(request{op: "POST /api/v1/admin/products/bulk/stock", as: c.owner, want: 400, body: obj{"items": list{obj{"variantId": item.variant, "stock": 8991234567890}}}}).str("error.message"), "8991234567890 is too large")
	stock.want, stock.body = 200, obj{"delta": 2_000_000_000}
	require.EqualValues(t, 1_000_000_000, c.call(stock).at("data.stock"))
}

// Midtrans takes an order id for one payment. A second link needs its own.
func TestEveryPaymentLinkHasItsOwnIDAtMidtrans(t *testing.T) {
	var sent []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Details struct {
				ID string `json:"order_id"`
			} `json:"transaction_details"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Details.ID != "" {
			sent = append(sent, in.Details.ID)
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(obj{"token": fmt.Sprintf("t%d", len(sent)), "redirect_url": "https://pay.test/t"})
			return
		}
		sent = append(sent, r.URL.Path)
		_ = json.NewEncoder(w).Encode(obj{"status_code": "200", "transaction_status": "refund", "refund_key": "k"})
	}))
	defer gateway.Close()
	c := newContract(t, "PAYMENT_PROVIDER=midtrans", "MIDTRANS_BASE_URL="+gateway.URL)
	order := c.order(c.seedCatalog("ml"), c.address())
	c.exec(`UPDATE payments SET expires_at = now() - interval '1 minute' WHERE order_id = $1`, order)
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": order}})
	require.Len(t, sent, 2)
	require.Equal(t, order, sent[0], "as older releases send it")
	require.Regexp(t, "^"+order+"-[0-9a-z]+$", sent[1])
	require.LessOrEqual(t, len(sent[1]), 50)

	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "expire")})
	require.Equal(t, "PENDING_PAYMENT EXPIRED,PENDING", c.status(order), "the first link ended, the second can be paid")
	paid := c.midtransCallback(sent[1], "settlement", order)
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: paid})
	require.Equal(t, "PAID EXPIRED,PAID", c.status(order))
	c.call(request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{c.approvedReturn(order)}, as: c.owner, want: 200})
	require.Equal(t, "/v2/"+sent[1]+"/refund", sent[2])
}

func xenditGateway(t *testing.T, refund *atomic.Value) string {
	var invoices atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v2/invoices":
			id := fmt.Sprintf("inv-%d", invoices.Add(1))
			_ = json.NewEncoder(w).Encode(obj{"id": id, "invoice_url": "https://pay.test/" + id, "expiry_date": time.Now().Add(15 * time.Minute)})
		case r.Method == http.MethodPost:
			var in obj
			_ = json.NewDecoder(r.Body).Decode(&in)
			accepted := obj{"id": "rfd-1", "reference_id": in["reference_id"], "status": "PENDING"}
			refund.Store(list{accepted})
			_ = json.NewEncoder(w).Encode(accepted)
		default:
			_ = json.NewEncoder(w).Encode(obj{"data": refund.Load()})
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (c *contract) xenditPaid(order, invoice string) {
	c.t.Helper()
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"xendit"}, want: 204, header: map[string]string{"x-callback-token": "tok"},
		body: obj{"id": invoice, "external_id": order, "status": "PAID", "amount": c.db.Int(`SELECT pricing_total FROM orders WHERE id = $1`, order)}})
}

// A gateway can accept a refund and give it up later.
func TestRefundThatFailsLater(t *testing.T) {
	var refund atomic.Value
	url := xenditGateway(t, &refund)
	c := newContract(t, "PAYMENT_PROVIDER=xendit", "XENDIT_SECRET_KEY=k", "XENDIT_CALLBACK_TOKEN=tok", "XENDIT_BASE_URL="+url)
	order := c.order(c.seedCatalog("xr"), c.address())
	c.xenditPaid(order, "inv-1")
	ret := c.approvedReturn(order)
	give := request{op: "POST /api/v1/admin/returns/{returnId}/refund", path: []string{ret}, as: c.owner, want: 200}
	c.call(give)
	logger := zerolog.Nop()
	follow := &platform.RefundFollowUp{Pool: c.db.Pool, Logger: &logger, Providers: map[string]payment.Provider{"xendit": payment.Xendit{SecretKey: "k", BaseURL: url}}}
	run := func(want platform.RefundCounts) {
		t.Helper()
		counts, err := follow.Run(context.Background())
		require.NoError(t, err)
		require.Equal(t, want, counts)
	}
	run(platform.RefundCounts{Checked: 1})
	require.Equal(t, "PAID REFUNDED", c.status(order))

	// One refund that cannot be handled does not keep the others waiting.
	other := c.order(c.seedCatalog("xo"), c.address())
	broken := c.db.Str(`INSERT INTO returns(tenant_id, order_id, user_id, reason, status) VALUES ($1, $2, $3, 'x', 'REFUNDED') RETURNING id::text`, c.tenant, other, c.customer.id)
	brokenRefund := c.db.Str(`INSERT INTO refunds(tenant_id, return_id, order_id, payment_id, provider, provider_ref, amount, status, settled_at, updated_at)
		SELECT $1, $2, $3, id, 'xendit', 'rfd-0', 5, 'PENDING', now(), now() - interval '1 day' FROM payments WHERE order_id = $3 RETURNING id::text`, c.tenant, broken, other)

	answer := refund.Load().(list)[0].(obj)
	refund.Store(list{
		obj{"id": "rfd-0", "reference_id": "rf-" + brokenRefund + "-0", "status": "FAILED"}, // its payment was never refunded
		obj{"id": "rfd-1", "reference_id": answer["reference_id"], "status": "FAILED", "failure_code": "ACCOUNT_NOT_FOUND"},
	})
	counts, err := follow.Run(context.Background())
	require.ErrorContains(t, err, brokenRefund)
	require.Equal(t, platform.RefundCounts{Checked: 2, Failed: 2}, counts)
	c.exec(`DELETE FROM refunds WHERE id = $1`, brokenRefund)
	require.Equal(t, "PAID PAID", c.status(order))
	require.Equal(t, "APPROVED FAILED 0", c.db.Str(`SELECT r.status || ' ' || f.status || ' ' || p.refunded_amount FROM returns r JOIN refunds f ON f.return_id = r.id JOIN payments p ON p.id = f.payment_id WHERE r.id = $1`, ret))
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'refund.failed' AND user_id = $1 AND data->>'returnId' = $2`, c.owner.id, ret))
	run(platform.RefundCounts{})

	c.call(give)
	answer = refund.Load().(list)[0].(obj)
	require.Contains(t, answer["reference_id"], "-1", "a new attempt")
	refund.Store(list{obj{"id": "rfd-1", "reference_id": answer["reference_id"], "status": "SUCCEEDED"}})
	run(platform.RefundCounts{Checked: 1, Paid: 1})
	run(platform.RefundCounts{})
	require.Equal(t, "PAID REFUNDED", c.status(order))
}

func TestStaffNameThePaymentTheyConfirm(t *testing.T) {
	var refund atomic.Value
	c := newContract(t, "PAYMENT_PROVIDER=xendit", "XENDIT_SECRET_KEY=k", "XENDIT_CALLBACK_TOKEN=tok", "XENDIT_BASE_URL="+xenditGateway(t, &refund))
	order := c.order(c.seedCatalog("gw"), c.address())
	c.exec(`UPDATE payments SET expires_at = now() - interval '1 minute' WHERE order_id = $1`, order)
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": order}})
	confirm := request{op: "POST /api/v1/admin/orders/{id}/confirm-payment", path: []string{order}, as: c.owner, want: 409, body: obj{"method": "gateway"}}
	refused := c.call(confirm)
	require.Equal(t, "PAYMENT_AMBIGUOUS inv-1", refused.str("error.code")+" "+refused.str("error.details.payments.1.reference"))
	confirm.want, confirm.body = 404, obj{"method": "gateway", "paymentId": unknownID}
	c.call(confirm)
	confirm.want, confirm.body = 400, obj{"paymentId": "x"}
	c.call(confirm)
	confirm.want, confirm.body = 200, obj{"method": "gateway", "paymentId": refused.str("error.details.payments.1.paymentId")}
	c.call(confirm)
	c.xenditPaid(order, "inv-1")
	require.Zero(t, c.db.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1 AND topic = 'payment.late'`, order))
}

func TestAccountStaysWhileMoneyIsOwed(t *testing.T) {
	c := newContract(t)
	order := c.order(c.seedCatalog("ow"), c.address())
	c.pay(order)
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "CANCELLED"}})
	c.call(request{op: "DELETE /api/v1/users/me", as: c.customer, want: 409})

	c.exec(`UPDATE orders SET status = 'DELIVERED' WHERE id = $1`, order)
	require.Equal(t, 1, c.db.Int(`WITH again AS (INSERT INTO payment_events(payment_id, status, payload)
		SELECT id, 'PAID', '{"event":"webhook.duplicate_capture"}' FROM payments WHERE order_id = $1 RETURNING 1) SELECT count(*) FROM again`, order))
	c.call(request{op: "DELETE /api/v1/users/me", as: c.customer, want: 409}) // paid twice
}

func TestTwoPriceChangesAtOnceLeaveOnePrice(t *testing.T) {
	c := newContract(t)
	id := c.call(request{op: "POST /api/v1/admin/products", as: c.owner, want: 201, body: obj{"title": "Dua", "slug": "dua-" + c.run, "price": 100000,
		"variants": list{obj{"sku": "D1-" + c.run, "stock": 1}, obj{"sku": "D2-" + c.run, "stock": 1}}}}).str("data.id")
	var sent sync.WaitGroup
	for price := 110000; price <= 150000; price += 10000 {
		sent.Go(func() {
			c.from("198.51.100.9", http.MethodPatch, "/api/v1/admin/products/"+id, fmt.Sprintf(`{"price":%d}`, price), "Authorization", "Bearer "+c.owner.token, "X-Tenant-ID", c.tenant)
		})
	}
	sent.Wait()
	require.Equal(t, 0, c.db.Int(`SELECT count(*) FROM product_variants v JOIN products p ON p.id = v.product_id WHERE p.id = $1 AND v.price <> p.price`, id))
	require.NotEqual(t, 100000, c.db.Int(`SELECT price FROM products WHERE id = $1`, id))
}

func TestUsedVoucherIsNotDeleted(t *testing.T) {
	c := newContract(t)
	item, address, code := c.seedCatalog("uv"), c.address(), "ONCE"+strings.ToUpper(c.run[:4])
	c.call(request{op: "POST /api/v1/admin/vouchers", as: c.owner, want: 201, body: obj{"code": code, "kind": "fixed_amount", "value": 5000, "productIds": list{item.id}}})
	c.call(request{op: "PUT /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 200, body: obj{"code": code, "kind": "fixed_amount", "value": 6000}})
	require.Equal(t, 1, c.db.Int(`SELECT cardinality(product_ids) FROM vouchers WHERE code = $1`, code), "a form that does not know the lists")
	c.call(request{op: "PUT /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 200, body: obj{"code": code, "kind": "fixed_amount", "value": 6000, "productIds": list{}}})
	require.Zero(t, c.db.Int(`SELECT coalesce(cardinality(product_ids), 0) FROM vouchers WHERE code = $1`, code))
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.call(request{op: "POST /api/v1/carts/{id}/apply-voucher", path: []string{cart}, as: c.customer, want: 200, body: obj{"code": code}})
	order := c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 201, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}}).str("data.orderId")
	c.pay(order)
	c.call(request{op: "DELETE /api/v1/admin/vouchers/{code}", path: []string{code}, as: c.owner, want: 409})
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM voucher_usages WHERE order_id = $1`, order))
}

func TestMergingAnEndedCartAgain(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("mg"), c.address()
	guest := c.cart(item)
	merge := request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": guest}}
	cart := c.call(merge).str("data.cartId")
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 201, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	require.Equal(t, cart, c.call(merge).str("data.cartId"))
	require.Zero(t, c.db.Int(`SELECT count(*) FROM cart_items WHERE cart_id = $1`, cart), "what was ordered does not come back")

	// A tab that still has the id of the guest cart.
	other := c.seedCatalog("mg2")
	added := c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{guest}, as: c.customer, want: 200, body: obj{"productId": other.id, "variantId": other.variant, "qty": 1}})
	require.Len(t, added.at("data.items"), 1, "without what was ordered")
}

func TestASaleNeverMakesAVariantDearer(t *testing.T) {
	c := newContract(t)
	item := c.seedCatalog("fs")
	c.exec(`UPDATE product_variants SET price = 60000 WHERE id = $1`, item.variant)
	sale := c.call(request{op: "POST /api/v1/admin/flash-sales", as: c.owner, want: 201, body: obj{
		"name": "s", "slug": "s-" + c.run, "status": "ACTIVE", "startsAt": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "endsAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"items": list{obj{"productId": item.id, "salePrice": 80000, "stockLimit": 10}},
	}}).str("data.id")
	cart := c.call(request{op: "POST /api/v1/carts", want: 201, body: obj{"anonId": "a" + c.run}}).str("data.cartId")
	added := c.call(request{op: "POST /api/v1/carts/{id}/items", path: []string{cart}, want: 200, body: obj{"productId": item.id, "qty": 1, "campaignId": sale}})
	require.EqualValues(t, 60000, added.at("data.items.0.unitPrice"))
}

// Product cards add a product without a variant; carts from before have such lines.
func TestOldCartLinesGetTheOnlyVariant(t *testing.T) {
	c := newContract(t)
	item, address := c.seedCatalog("ov"), c.address()
	cart := c.call(request{op: "POST /api/v1/carts/merge", as: c.customer, want: 200, body: obj{"cartId": c.cart(item)}}).str("data.cartId")
	c.exec(`UPDATE cart_items SET variant_id = NULL WHERE cart_id = $1`, cart)
	read := c.call(request{op: "GET /api/v1/carts/{id}", path: []string{cart}, as: c.customer, want: 200})
	require.Equal(t, item.variant, read.str("data.items.0.variantId"))
	require.Empty(t, read.at("data.priceChanges"))
	c.exec(`UPDATE cart_items SET variant_id = NULL WHERE cart_id = $1`, cart)
	c.call(request{op: "POST /api/v1/checkout", as: c.customer, want: 201, body: obj{"cartId": cart, "shippingAddressId": address, "shippingService": "jne-REG", "paymentMethod": "bank_transfer"}})
	require.Equal(t, 48, c.stock(item.variant))
}
