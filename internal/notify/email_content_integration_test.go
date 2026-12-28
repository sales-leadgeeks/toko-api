package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/notify"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// mailShop is a store with one customer, one order and everything mail shows
// about it, and the worker that sends the mail.
type mailShop struct {
	*testing.T
	d                         *fx.DB
	store, user               pgtype.UUID
	email                     string
	order                     fx.Order
	shipment, returnID, alert string
	cart, title               string
	outbox                    *common.InMemoryEmail
	worker                    *notify.EmailWorker
}

func newMailShop(t *testing.T) *mailShop {
	d := fx.Open(t)
	s := &mailShop{T: t, d: d, store: d.Tenant(), outbox: &common.InMemoryEmail{}, title: "<script>Kopi</script>"}
	s.user, s.email = d.User()
	product, variant := d.Variant(s.store, 5)
	s.order = d.Order(fx.OrderOpts{
		TenantID: s.store, UserID: s.user, Total: 20000, PaymentExpiresAt: time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC),
		Lines: []fx.Line{{ProductID: product, VariantID: variant, Qty: 2}},
	})
	s.exec(`UPDATE orders SET order_number = 'ORD-77', pricing_shipping = 9000, pricing_total = 29000,
	        shipping_address = '{"receiverName":"Budi","phone":"0812","addressLine1":"Jl. Melati 1","city":"Kediri","postalCode":"64100"}' WHERE id = $1`, s.order.ID)
	s.exec(`UPDATE order_items SET title = '<script>Kopi</script>' WHERE order_id = $1`, s.order.ID)
	s.exec(`INSERT INTO tenant_settings(tenant_id, key, value) VALUES ($1, 'storeName', '"Toko Kopi"'), ($1, 'contactEmail', '"halo@kopi.example"')`, s.store)
	s.shipment = d.Str(`INSERT INTO shipments(order_id, tenant_id, status, courier, tracking_number) VALUES ($1, $2, 'SHIPPED', 'JNE', 'JNE0077') RETURNING id::text`, s.order.ID, s.store)
	s.returnID = d.Str(`INSERT INTO returns(tenant_id, order_id, user_id, reason) VALUES ($1, $2, $3, 'Kemasan sobek') RETURNING id::text`, s.store, s.order.ID, s.user)
	s.exec(`INSERT INTO refunds(tenant_id, return_id, order_id, provider, provider_ref, amount, status) VALUES ($1, $2, $3, 'stub', 'r', 15000, 'SUCCEEDED')`, s.store, s.returnID, s.order.ID)
	s.alert = d.Str(`INSERT INTO product_alert_subscriptions(tenant_id, user_id, product_id, alert_type) VALUES ($1, $2, $3, 'BACK_IN_STOCK') RETURNING id::text`, s.store, s.user, product)
	s.cart = d.Str(`INSERT INTO carts(tenant_id, user_id) VALUES ($1, $2) RETURNING id::text`, s.store, s.user)
	s.exec(`INSERT INTO cart_items(cart_id, product_id, title, slug, qty, unit_price, subtotal) VALUES ($1, $2, '<script>Teh</script>', 'teh', 3, 4000, 12000)`, s.cart, product)
	s.exec(`INSERT INTO user_privacy_preferences(user_id, cart_reminders) VALUES ($1, true)`, s.user)
	s.worker = &notify.EmailWorker{
		Events: d.Q, Content: notify.EmailContent{Q: d.Q, BaseURL: "https://shop.example", Home: s.store}, Mail: s.outbox, Enabled: true,
	}
	t.Cleanup(func() { s.exec(`DELETE FROM domain_events WHERE tenant_id = $1`, s.store) })
	return s
}

func (s *mailShop) exec(sql string, args ...any) {
	s.Helper()
	_, err := s.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(s, err, sql)
}

// event stores an event as its emitter does and returns its task.
func (s *mailShop) event(topic string, store pgtype.UUID) []byte {
	s.Helper()
	aggregate := fx.UUIDString(s.order.ID)
	payload := map[string]any{
		"email": s.email, "userId": fx.UUIDString(s.user), "orderId": aggregate, "returnId": s.returnID,
		"productTitle": s.title, "productSlug": "kopi", "price": 8000, "previousPrice": 10000,
	}
	switch topic {
	case events.TopicShipmentShipped, events.TopicShipmentOutForDelivery, events.TopicShipmentDelivered:
		aggregate = s.shipment
	case events.TopicAlertBackInStock, events.TopicAlertPriceDrop:
		aggregate = s.alert
	case events.TopicCartReminder:
		aggregate = s.cart
	}
	raw, err := json.Marshal(payload)
	require.NoError(s, err)
	id := s.d.Str(`INSERT INTO domain_events(tenant_id, topic, aggregate_id, payload) VALUES ($1, $2, $3, $4) RETURNING id::text`, store, topic, aggregate, raw)
	task, err := json.Marshal(notify.EmailTask{EventID: id, Topic: topic})
	require.NoError(s, err)
	return task
}

// mail runs the worker on a new event and returns what it sent.
func (s *mailShop) mail(topic string) []common.Email {
	s.Helper()
	s.outbox.Outbox = nil
	require.NoError(s, s.worker.Handle(context.Background(), s.event(topic, s.store)), topic)
	return s.outbox.Outbox
}

func (s *mailShop) one(topic string) common.Email {
	s.Helper()
	sent := s.mail(topic)
	require.Len(s, sent, 1, topic)
	return sent[0]
}

// After a chargeback the customer has the money: the mail must not promise it again.
func TestCancelMailPromisesMoneyOnce(t *testing.T) {
	s := newMailShop(t)
	const promise = "akan kami kembalikan"
	require.Contains(t, s.one(events.TopicOrderCanceled).Text, promise)
	payment := s.d.Str(`INSERT INTO payments(order_id, tenant_id, provider, status, amount) SELECT id, tenant_id, 'midtrans', 'PAID', pricing_total FROM orders WHERE id = $1 RETURNING id::text`, s.order.ID)
	s.exec(`INSERT INTO payment_events(payment_id, status, payload, created_at) VALUES ($1, 'PAID', '{}', now() - interval '1 hour'), ($1, 'FAILED', '{}', now())`, payment)
	require.NotContains(t, s.one(events.TopicOrderCanceled).Text, promise)
	s.exec(`UPDATE payments SET status = 'REFUNDED' WHERE id = $1`, payment)
	require.NotContains(t, s.one(events.TopicOrderCanceled).Text, promise)
	// The customer had paid twice, and the store still has the other payment.
	s.exec(`INSERT INTO payments(order_id, tenant_id, provider, status, amount) SELECT id, tenant_id, 'midtrans', 'PAID', pricing_total FROM orders WHERE id = $1`, s.order.ID)
	s.exec(`UPDATE payments SET status = 'PAID' WHERE id = $1`, payment)
	require.Contains(t, s.one(events.TopicOrderCanceled).Text, promise)
}

func TestEmailWorkerIntegration(t *testing.T) {
	s := newMailShop(t)
	order := "https://shop.example/account/orders/" + fx.UUIDString(s.order.ID)
	tracking := "https://shop.example/order/tracking/" + fx.UUIDString(s.order.ID)
	const returns = "https://shop.example/returns"
	shows := map[string][]string{
		events.TopicOrderCreated:           {order, "ORD-77", "2 x <script>Kopi</script>: Rp20.000", "Rp9.000", "Rp29.000", "Kediri 64100", "2 Januari 2027 pukul 10.00 WIB"},
		events.TopicOrderPaid:              {order, "ORD-77", "2 x <script>Kopi</script>: Rp20.000", "Rp29.000", "Jl. Melati 1"},
		events.TopicOrderCanceled:          {order, "ORD-77", "Rp29.000"},
		events.TopicPaymentFailed:          {order, "ORD-77", "Rp29.000"},
		events.TopicPaymentExpired:         {order, "ORD-77", "Rp29.000"},
		events.TopicShipmentShipped:        {tracking, "ORD-77", "JNE0077", "Jl. Melati 1"},
		events.TopicShipmentOutForDelivery: {tracking, "ORD-77", "JNE0077"},
		events.TopicShipmentDelivered:      {order, "ORD-77", "JNE0077"},
		events.TopicReturnRequested:        {returns, "ORD-77", "Kemasan sobek"},
		events.TopicReturnApproved:         {returns, "ORD-77"},
		events.TopicReturnRejected:         {returns, "ORD-77"},
		events.TopicReturnReceived:         {returns, "ORD-77"},
		events.TopicReturnCanceled:         {returns, "ORD-77"},
		events.TopicReturnRefunded:         {returns, "ORD-77", "Rp15.000"},
		events.TopicAlertBackInStock:       {"https://shop.example/products/kopi", "Rp8.000"},
		events.TopicAlertPriceDrop:         {"https://shop.example/products/kopi", "Rp10.000", "Rp8.000"},
		events.TopicCartReminder:           {"https://shop.example/cart", "https://shop.example/account/privacy", "3 x <script>Teh</script>: Rp12.000"},
	}
	for _, topic := range events.DefaultTopics() {
		require.Contains(t, shows, topic)
		sent := s.one(topic)
		require.Equal(t, s.email, sent.To, topic)
		for _, want := range append(shows[topic], "Halo IT user,", "Toko Kopi", "halo@kopi.example") {
			require.Contains(t, sent.Text, want, topic)
		}
		require.Contains(t, sent.HTML, `<html lang="id">`)
		require.NotContains(t, sent.HTML, "<script")
		require.NotContains(t, sent.Subject, fx.UUIDString(s.order.ID))
	}

	s.exec(`UPDATE users SET locale = 'en' WHERE id = $1`, s.user)
	require.Equal(t, "Payment received for order ORD-77", s.one(events.TopicOrderPaid).Subject)
	require.Equal(t, "Price drop: <script>Kopi</script>", s.one(events.TopicAlertPriceDrop).Subject)
}

func TestEmailWorkerHonoursOrderUpdates(t *testing.T) {
	s := newMailShop(t)
	s.exec(`UPDATE user_privacy_preferences SET order_updates = false WHERE user_id = $1`, s.user)
	optional := map[string]bool{
		events.TopicShipmentShipped: true, events.TopicShipmentOutForDelivery: true, events.TopicShipmentDelivered: true,
	}
	for _, topic := range events.DefaultTopics() {
		if optional[topic] {
			require.Empty(t, s.mail(topic), topic)
		} else {
			s.one(topic)
		}
	}
	s.exec(`UPDATE user_privacy_preferences SET order_updates = true WHERE user_id = $1`, s.user)
	s.one(events.TopicShipmentShipped)
}

func TestEmailWorkerSendsWithoutOptionalValues(t *testing.T) {
	s := newMailShop(t)
	s.exec(`UPDATE orders SET order_number = NULL, shipping_address = '"broken"' WHERE id = $1`, s.order.ID)
	for _, stmt := range []string{
		`DELETE FROM order_items WHERE order_id = $1`, `DELETE FROM shipments WHERE order_id = $1`,
		`DELETE FROM refunds WHERE order_id = $1`, `DELETE FROM returns WHERE order_id = $1`, `DELETE FROM payments WHERE order_id = $1`,
	} {
		s.exec(stmt, s.order.ID)
	}
	s.exec(`DELETE FROM tenant_settings WHERE tenant_id = $1`, s.store)
	short := fx.UUIDString(s.order.ID)[:8]
	for _, topic := range events.DefaultTopics() {
		sent := s.one(topic)
		require.Contains(t, sent.Text, "IT tenant", topic)
		if topic != events.TopicAlertBackInStock && topic != events.TopicAlertPriceDrop && topic != events.TopicCartReminder {
			require.Contains(t, sent.Subject, short, topic)
		}
	}
}

func TestCartReminderNeedsACartAndConsent(t *testing.T) {
	s := newMailShop(t)
	s.exec(`UPDATE user_privacy_preferences SET cart_reminders = false WHERE user_id = $1`, s.user)
	require.Empty(t, s.mail(events.TopicCartReminder), "switched off since")
	s.exec(`UPDATE user_privacy_preferences SET cart_reminders = true WHERE user_id = $1`, s.user)
	s.one(events.TopicCartReminder)
	s.exec(`DELETE FROM cart_items WHERE cart_id = $1`, s.cart)
	require.Empty(t, s.mail(events.TopicCartReminder), "bought or emptied since")
}

func TestEmailWorkerSkipsOtherStoresAndDeletedUsers(t *testing.T) {
	s := newMailShop(t)
	handle := func(task []byte) {
		t.Helper()
		require.NoError(t, s.worker.Handle(context.Background(), task))
		require.Empty(t, s.outbox.Outbox)
	}
	other := s.d.Tenant()
	t.Cleanup(func() { s.exec(`DELETE FROM domain_events WHERE tenant_id = $1`, other) })
	handle(s.event(events.TopicOrderPaid, other)) // the order belongs to another store

	paid, dropped := s.event(events.TopicOrderPaid, s.store), s.event(events.TopicAlertPriceDrop, s.store)
	s.exec(`UPDATE orders SET user_id = NULL WHERE id = $1`, s.order.ID)
	s.exec(`DELETE FROM users WHERE id = $1`, s.user)
	handle(paid)
	handle(dropped)
}

// brokenStore fails like a database that is down for a moment.
type brokenStore struct{ notify.ContentStore }

func (brokenStore) ListInvoiceItems(context.Context, dbgen.ListInvoiceItemsParams) ([]dbgen.ListInvoiceItemsRow, error) {
	return nil, errors.New("connection reset")
}

func TestEmailWorkerRetriesContentAndSendsOnce(t *testing.T) {
	s := newMailShop(t)
	task := s.event(events.TopicOrderPaid, s.store)
	working := s.worker.Content
	s.worker.Content = notify.EmailContent{Q: brokenStore{s.d.Q}, BaseURL: "https://shop.example", Home: s.store}
	require.Error(t, s.worker.Handle(context.Background(), task), "the queue tries again")
	require.Empty(t, s.outbox.Outbox, "no incomplete mail")
	s.worker.Content = working
	require.NoError(t, s.worker.Handle(context.Background(), task))
	require.Len(t, s.outbox.Outbox, 1)
}

// Anybody can open a store. Its texts reach people through this server's mail address.
func TestMailOfOtherStoresHasNoLinksOfTheirOwn(t *testing.T) {
	s := newMailShop(t)
	// "evil. example" is no link.
	const linkToEvil = `https?://\S*evil|evil\.\S`
	const lure = "Akun Anda diblokir, buka https://evil.example/login atau evil.example"
	s.exec(`UPDATE tenant_settings SET value = to_jsonb($2::text) WHERE tenant_id = $1`, s.store, lure)
	s.exec(`UPDATE order_items SET title = $2 WHERE order_id = $1`, s.order.ID, lure)
	s.title = lure
	s.exec(`UPDATE cart_items SET title = $2 WHERE cart_id = $1`, s.cart, lure)
	s.exec(`UPDATE orders SET shipping_address = jsonb_build_object('receiverName', 'Budi', 'addressLine1', $2::text) WHERE id = $1`, s.order.ID, lure)
	s.worker.Content = notify.EmailContent{Q: s.d.Q, BaseURL: "https://shop.example", Home: s.d.Tenant()}
	for _, topic := range []string{events.TopicOrderPaid, events.TopicCartReminder, events.TopicAlertPriceDrop} {
		sent := s.one(topic)
		require.NotRegexp(t, linkToEvil, sent.Subject+sent.Text+sent.HTML, topic)
	}
	require.Contains(t, s.one(events.TopicOrderPaid).Text, "Akun Anda diblokir, buka atau evil. example", "the rest of a title stays")
	s.exec(`UPDATE shipments SET courier = $2, tracking_number = $2 WHERE order_id = $1`, s.order.ID, lure+strings.Repeat(" x", 200))
	s.exec(`UPDATE returns SET reason = $2 WHERE order_id = $1`, s.order.ID, lure+strings.Repeat(" x", 300))
	for _, topic := range []string{events.TopicShipmentShipped, events.TopicReturnRequested} {
		sent := s.one(topic)
		require.NotRegexp(t, linkToEvil, sent.Text+sent.HTML, topic)
		require.Contains(t, sent.Text, "…", topic)
	}
}

// Addresses are often written without a space after the dot.
func TestTheAddressInAMailIsWhole(t *testing.T) {
	s := newMailShop(t)
	s.exec(`UPDATE orders SET shipping_address = '{"receiverName":"Budi S.Kom","addressLine1":"Jl.Merdeka No.10 RT.03/RW.05","addressLine2":"Kel.Lebakgede, Kec.Coblong","city":"Kab.Bandung"}' WHERE id = $1`, s.order.ID)
	text := s.one(events.TopicOrderCreated).Text
	for _, want := range []string{"Budi S. Kom", "Jl. Merdeka No.10 RT.03/RW.05", "Kel. Lebakgede, Kec. Coblong", "Kab. Bandung"} {
		require.Contains(t, text, want)
	}
}
