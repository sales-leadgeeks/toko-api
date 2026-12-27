package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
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
	patch(204, obj{"variants": list{obj{"id": variant, "price": 60000}, obj{"sku": "XL-" + c.run, "stock": 5}}})
	patch(204, obj{"price": 90000})
	require.Equal(t, 60000, price(), "a price of its own stays")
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
	save(204, 50, nil)
	require.Equal(t, 48, c.stock(item.variant), "two were sold since")
	save(204, 50, 50)
	require.Equal(t, 48, c.stock(item.variant))
	require.EqualValues(t, 48, save(409, 60, 50).at("error.details.stock"))
	save(204, 50, 48)
	require.Equal(t, 50, c.stock(item.variant), "meant like this")
	save(204, 45, nil)
	require.Equal(t, 45, c.stock(item.variant))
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
	c.call(request{op: "PATCH /api/v1/admin/orders/{id}/status", path: []string{order}, as: c.owner, want: 204, body: obj{"status": "CANCELLED"}})
	require.Equal(t, 50, c.stock(item.variant))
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

	// Taken back later: staff find it on the payment, the order waits for them.
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: c.midtransCallback(order, "chargeback")})
	require.Equal(t, "PAID PAID", c.status(order))
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM payment_events e JOIN payments p ON p.id = e.payment_id WHERE p.order_id = $1 AND e.status = 'FAILED'`, order))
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
			refund.Store(obj{"id": "rfd-1", "reference_id": in["reference_id"], "status": "PENDING"})
			_ = json.NewEncoder(w).Encode(refund.Load())
		default:
			_ = json.NewEncoder(w).Encode(obj{"data": list{refund.Load()}})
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

	answer := refund.Load().(obj)
	refund.Store(obj{"id": "rfd-1", "reference_id": answer["reference_id"], "status": "FAILED", "failure_code": "ACCOUNT_NOT_FOUND"})
	run(platform.RefundCounts{Checked: 1, Failed: 1})
	require.Equal(t, "PAID PAID", c.status(order))
	require.Equal(t, "APPROVED FAILED 0", c.db.Str(`SELECT r.status || ' ' || f.status || ' ' || p.refunded_amount FROM returns r JOIN refunds f ON f.return_id = r.id JOIN payments p ON p.id = f.payment_id WHERE r.id = $1`, ret))
	require.Equal(t, 1, c.db.Int(`SELECT count(*) FROM notifications WHERE type = 'refund.failed' AND user_id = $1 AND data->>'returnId' = $2`, c.owner.id, ret))
	run(platform.RefundCounts{})

	c.call(give)
	answer = refund.Load().(obj)
	require.Contains(t, answer["reference_id"], "-1", "a new attempt")
	refund.Store(obj{"id": "rfd-1", "reference_id": answer["reference_id"], "status": "SUCCEEDED"})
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
