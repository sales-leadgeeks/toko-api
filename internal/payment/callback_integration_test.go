package payment_test

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	redis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/payment"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

const (
	midtransTestKey = "midtrans-test-key"
	xenditTestToken = "xendit-test-token"
)

// newProviderEnv is newWebhookEnv with the real Midtrans and Xendit callback
// verification.
func newProviderEnv(t *testing.T) *webhookEnv {
	t.Helper()
	e := newWebhookEnv(t)
	e.h.Providers = map[string]payment.Provider{
		"stub":     stubProvider{},
		"midtrans": payment.Midtrans{ServerKey: midtransTestKey},
		"xendit":   payment.Xendit{SecretKey: "xendit-api-key", CallbackToken: xenditTestToken},
	}
	e.reroute()
	return e
}

// reroute rebuilds the callback route after e.h changed.
func (e *webhookEnv) reroute() {
	r := chi.NewRouter()
	r.Post("/webhooks/payment/{provider}", e.h.Handle)
	e.router = r
}

// addPayment adds a payment to an order. Later calls add newer payments.
func (e *webhookEnv) addPayment(orderID pgtype.UUID, provider, token string, status dbgen.PaymentStatus, createdAt time.Time) pgtype.UUID {
	var id pgtype.UUID
	err := e.d.Pool.QueryRow(context.Background(), `INSERT INTO payments(order_id, provider, channel, status, amount, intent_token, expires_at, tenant_id, created_at, updated_at)
		VALUES ($1, $2, 'bank_transfer', $3, 10000, $4, $5::timestamptz + interval '15 minutes', $6, $5, $5) RETURNING id`,
		orderID, provider, status, token, createdAt, e.tenant).Scan(&id)
	require.NoError(e.d.T, err)
	return id
}

// bareOrder seeds an order with stock reserved and no payment.
func (e *webhookEnv) bareOrder(status dbgen.OrderStatus) fx.Order {
	return e.d.Order(fx.OrderOpts{
		TenantID: e.tenant, UserID: e.user, Status: status,
		Lines: []fx.Line{{ProductID: e.product, VariantID: e.variant, Qty: 2, FlashSale: true}},
	})
}

func (e *webhookEnv) xendit(t *testing.T, orderID pgtype.UUID, invoiceID, status string, amount any) *httptest.ResponseRecorder {
	t.Helper()
	payload := map[string]any{"id": invoiceID, "external_id": fx.UUIDString(orderID), "status": status}
	if amount != nil {
		payload["amount"] = amount
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/payment/xendit", strings.NewReader(string(body)))
	req.Header.Set("x-callback-token", xenditTestToken)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *webhookEnv) midtrans(t *testing.T, orderID pgtype.UUID, status, fraud, gross string) *httptest.ResponseRecorder {
	t.Helper()
	id := fx.UUIDString(orderID)
	sum := sha512.Sum512([]byte(id + "200" + gross + midtransTestKey))
	payload := map[string]string{"order_id": id, "status_code": "200", "gross_amount": gross, "transaction_status": status, "signature_key": hex.EncodeToString(sum[:])}
	if fraud != "" {
		payload["fraud_status"] = fraud
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhooks/payment/midtrans", strings.NewReader(string(body))))
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return body.Error.Code
}

// A card payment under review is not settled; the notification that accepts
// it settles the order.
func TestWebhookIntegration_MidtransChallengeStaysPendingUntilAccepted(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	pay := e.addPayment(o.ID, "midtrans", "SNAP-1", dbgen.PaymentStatusPENDING, time.Now())
	for _, c := range [][2]string{{"capture", "challenge"}, {"settlement", "challenge"}, {"settlement", "deny"}} {
		require.Equal(t, http.StatusNoContent, e.midtrans(t, o.ID, c[0], c[1], "10000.00").Code)
		require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(o.ID), "%v", c)
		require.Equal(t, "PENDING", e.d.PaymentStatus(pay), "%v", c)
	}
	require.Zero(t, e.d.AllEvents(o.ID))
	require.Equal(t, http.StatusNoContent, e.midtrans(t, o.ID, "capture", "accept", "10000.00").Code)
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, "PAID", e.d.PaymentStatus(pay))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
}

// Midtrans identifies the order, so its callbacks apply to the latest payment.
func TestWebhookIntegration_MidtransUsesLatestPayment(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	first := e.addPayment(o.ID, "midtrans", "SNAP-1", dbgen.PaymentStatusEXPIRED, time.Now().Add(-time.Hour))
	second := e.addPayment(o.ID, "midtrans", "SNAP-2", dbgen.PaymentStatusPENDING, time.Now())
	require.Equal(t, http.StatusNoContent, e.midtrans(t, o.ID, "failure", "", "10000.00").Code)
	require.Equal(t, "EXPIRED", e.d.PaymentStatus(first))
	require.Equal(t, "FAILED", e.d.PaymentStatus(second))
	require.Equal(t, "CANCELLED", e.d.OrderStatus(o.ID))
	require.Equal(t, 10, e.d.Stock(e.variant))
}

// A Xendit callback names its invoice. The payment of that invoice changes,
// whichever invoice of the order is the latest.
func TestWebhookIntegration_XenditMatchesInvoice(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	first := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now().Add(-20*time.Minute))
	second := e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusPENDING, time.Now())

	// The superseded invoice expires: the order can still be paid.
	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-1", "EXPIRED", 10000).Code)
	require.Equal(t, "EXPIRED", e.d.PaymentStatus(first))
	require.Equal(t, "PENDING", e.d.PaymentStatus(second))
	require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(o.ID))
	require.Equal(t, "RESERVED", e.d.ReservationStatus(o.ReservationIDs[0]))
	require.Equal(t, 8, e.d.Stock(e.variant))
	require.Equal(t, 1, e.paymentEvents(first, "EXPIRED"))
	require.Zero(t, e.d.AllEvents(o.ID), "the customer is not told about a superseded invoice")

	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-2", "PAID", 10000).Code)
	require.Equal(t, "PAID", e.d.PaymentStatus(second))
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
}

func TestWebhookIntegration_XenditUnknownInvoiceIsRefused(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	pay := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now())
	other := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	e.addPayment(other.ID, "xendit", "inv-other", dbgen.PaymentStatusPENDING, time.Now())
	e.addPayment(o.ID, "midtrans", "inv-mt", dbgen.PaymentStatusPENDING, time.Now().Add(time.Second))
	for _, invoice := range []string{"inv-unknown", "inv-other", "inv-mt"} {
		rec := e.xendit(t, o.ID, invoice, "PAID", 10000)
		require.Equal(t, http.StatusNotFound, rec.Code, invoice)
		require.Equal(t, "PAYMENT_NOT_FOUND", errorCode(t, rec))
	}
	require.Equal(t, http.StatusBadRequest, e.xendit(t, o.ID, "", "PAID", 10000).Code)
	require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(o.ID))
	require.Equal(t, "PENDING", e.d.PaymentStatus(pay))
}

// The customer pays an older invoice: the order is settled by that payment,
// and the status the storefront polls says so.
func TestWebhookIntegration_XenditOlderInvoicePaidSettlesOrder(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	first := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now().Add(-10*time.Minute))
	second := e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusPENDING, time.Now())
	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-1", "PAID", 10000).Code)
	require.Equal(t, "PAID", e.d.PaymentStatus(first))
	require.Equal(t, "PENDING", e.d.PaymentStatus(second))
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, "COMMITTED", e.d.ReservationStatus(o.ReservationIDs[0]))
	svc := &payment.Service{Q: e.d.Q}
	status, err := svc.ConsolidatedStatus(context.Background(), fx.UUIDString(o.ID))
	require.NoError(t, err)
	require.Equal(t, "PAID", status)

	current, err := e.d.Q.GetCurrentPaymentByOrder(context.Background(), o.ID)
	require.NoError(t, err)
	require.Equal(t, first, current.ID)
	admin, err := e.d.Q.AdminGetOrder(context.Background(), dbgen.AdminGetOrderParams{ID: o.ID, TenantID: e.tenant})
	require.NoError(t, err)
	require.Equal(t, "PAID", admin.PaymentStatus)

	// The unused invoice expires later: nothing happens to the paid order and
	// the customer hears nothing.
	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-2", "EXPIRED", 10000).Code)
	require.Equal(t, "EXPIRED", e.d.PaymentStatus(second))
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, 1, e.d.AllEvents(o.ID), "order.paid only")
}

// Both invoices of one order are paid. The first settles the order, the
// second is a late payment whose money goes back.
func TestWebhookIntegration_XenditSecondInvoicePaidIsLate(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	first := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now().Add(-10*time.Minute))
	second := e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusPENDING, time.Now())
	require.Empty(t, e.refundNeeded(t))

	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, invoice := range []string{"inv-1", "inv-2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.xendit(t, o.ID, invoice, "PAID", 10000).Code
		}()
	}
	wg.Wait()
	require.Equal(t, []int{http.StatusNoContent, http.StatusNoContent}, codes)
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, "PAID", e.d.PaymentStatus(first))
	require.Equal(t, "PAID", e.d.PaymentStatus(second))
	require.Equal(t, 8, e.d.Stock(e.variant))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicPaymentLate))

	// Exactly the payment that did not settle the order needs a refund.
	late := e.d.Str(`SELECT payload->>'paymentId' FROM domain_events WHERE aggregate_id = $1 AND topic = $2`, o.ID, events.TopicPaymentLate)
	require.Equal(t, []string{late}, e.refundNeeded(t))
	status, err := (&payment.Service{Q: e.d.Q}).ConsolidatedStatus(context.Background(), fx.UUIDString(o.ID))
	require.NoError(t, err)
	require.Equal(t, "PAID", status)
}

// An older invoice is paid after the order ended: a late payment, listed for
// refund although it is not the order's latest payment.
func TestWebhookIntegration_XenditOlderInvoicePaidAfterExpiryNeedsRefund(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusEXPIRED)
	first := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusEXPIRED, time.Now().Add(-time.Hour))
	e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusEXPIRED, time.Now().Add(-30*time.Minute))
	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-1", "PAID", 10000).Code)
	require.Equal(t, "EXPIRED", e.d.OrderStatus(o.ID))
	require.Equal(t, "PAID", e.d.PaymentStatus(first))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicPaymentLate))
	require.Equal(t, []string{fx.UUIDString(first)}, e.refundNeeded(t))
	status, err := (&payment.Service{Q: e.d.Q}).ConsolidatedStatus(context.Background(), fx.UUIDString(o.ID))
	require.NoError(t, err)
	require.Equal(t, payment.StatusRefundPending, status)
}

// refundNeeded lists the payment ids of the tenant's refund-needed set.
func (e *webhookEnv) refundNeeded(t *testing.T) []string {
	t.Helper()
	rows, err := e.d.Q.AdminListRefundNeededPayments(context.Background(), dbgen.AdminListRefundNeededPaymentsParams{TenantID: e.tenant, LimitValue: 100})
	require.NoError(t, err)
	total, err := e.d.Q.AdminCountRefundNeededPayments(context.Background(), e.tenant)
	require.NoError(t, err)
	require.EqualValues(t, len(rows), total)
	ids := []string{}
	for _, row := range rows {
		ids = append(ids, fx.UUIDString(row.ID))
	}
	return ids
}

// A failed or expired latest payment ends the order only when no other
// payment of the order is still open or already paid.
func TestWebhookIntegration_FailureEndsOrderOnlyWithoutOtherPayment(t *testing.T) {
	for _, tc := range []struct {
		name     string
		other    dbgen.PaymentStatus
		callback string
		want     string // order status
	}{
		{"other expired, latest fails", dbgen.PaymentStatusEXPIRED, "FAILED", "CANCELLED"},
		{"other failed, latest expires", dbgen.PaymentStatusFAILED, "EXPIRED", "EXPIRED"},
		{"other pending, latest fails", dbgen.PaymentStatusPENDING, "FAILED", "PENDING_PAYMENT"},
		{"other pending, latest expires", dbgen.PaymentStatusPENDING, "EXPIRED", "PENDING_PAYMENT"},
		{"other paid, latest expires", dbgen.PaymentStatusPAID, "EXPIRED", "PENDING_PAYMENT"},
		{"other partially refunded, latest fails", dbgen.PaymentStatusPARTIALLYREFUNDED, "FAILED", "PENDING_PAYMENT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newProviderEnv(t)
			o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
			other := e.addPayment(o.ID, "xendit", "inv-1", tc.other, time.Now().Add(-10*time.Minute))
			latest := e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusPENDING, time.Now())
			require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-2", tc.callback, 10000).Code)
			require.Equal(t, tc.want, e.d.OrderStatus(o.ID))
			require.Equal(t, tc.callback, e.d.PaymentStatus(latest))
			require.Equal(t, string(tc.other), e.d.PaymentStatus(other))
			if tc.want == "PENDING_PAYMENT" {
				require.Equal(t, 8, e.d.Stock(e.variant))
				require.Zero(t, e.d.Events(o.ID, events.TopicOrderCanceled))
			} else {
				require.Equal(t, 10, e.d.Stock(e.variant))
				require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderCanceled))
			}
		})
	}
}

// Only the latest payment can end the order. When an older one closes last,
// the checkout-expiry job ends the order after its deadline.
func TestWebhookIntegration_OlderPaymentNeverEndsOrder(t *testing.T) {
	for _, status := range []string{"EXPIRED", "FAILED"} {
		e := newProviderEnv(t)
		o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
		older := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now().Add(-10*time.Minute))
		e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusEXPIRED, time.Now())
		require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-1", status, 10000).Code)
		require.Equal(t, status, e.d.PaymentStatus(older))
		require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(o.ID))
		require.Equal(t, 8, e.d.Stock(e.variant))
		require.Zero(t, e.d.AllEvents(o.ID))
	}
}

// The latest invoice expires while an older one is being paid. Whatever the
// interleaving, the paid order keeps its stock and is not cancelled.
func TestWebhookIntegration_XenditPaidAndExpiredRace(t *testing.T) {
	for i := 0; i < 8; i++ {
		e := newProviderEnv(t)
		o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
		e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now().Add(-10*time.Minute))
		e.addPayment(o.ID, "xendit", "inv-2", dbgen.PaymentStatusPENDING, time.Now())
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); e.xendit(t, o.ID, "inv-1", "PAID", 10000) }()
		go func() { defer wg.Done(); e.xendit(t, o.ID, "inv-2", "EXPIRED", 10000) }()
		wg.Wait()
		require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
		require.Equal(t, 8, e.d.Stock(e.variant))
		require.Equal(t, "COMMITTED", e.d.ReservationStatus(o.ReservationIDs[0]))
		require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
		require.Zero(t, e.d.Events(o.ID, events.TopicOrderCanceled))
	}
}

// A PAID callback settles only for exactly the amount that was requested.
func TestWebhookIntegration_PaidAmountMustMatch(t *testing.T) {
	obs.MustRegisterDomainMetrics("toko", prometheus.NewRegistry())
	e := newProviderEnv(t)
	count := func(provider string) float64 {
		return testutil.ToFloat64(obs.PaymentAmountMismatchTotal.WithLabelValues(provider))
	}

	x := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	xp := e.addPayment(x.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now())
	before := count("xendit")
	for _, amount := range []any{nil, 0, 9999, 10001, 10000.5, -10000} {
		rec := e.xendit(t, x.ID, "inv-1", "PAID", amount)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%v", amount)
		require.Equal(t, "AMOUNT_MISMATCH", errorCode(t, rec), "%v", amount)
	}
	require.EqualValues(t, 6, count("xendit")-before)
	require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(x.ID))
	require.Equal(t, "PENDING", e.d.PaymentStatus(xp))
	require.Empty(t, e.redis.Keys(), "a refused callback can be delivered again")

	// Other statuses do not settle anything and need no amount.
	require.Equal(t, http.StatusNoContent, e.xendit(t, x.ID, "inv-1", "PENDING", nil).Code)
	require.EqualValues(t, 6, count("xendit")-before)
	require.Equal(t, http.StatusNoContent, e.xendit(t, x.ID, "inv-1", "PAID", 10000).Code)
	require.Equal(t, "PAID", e.d.OrderStatus(x.ID))

	m := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	e.addPayment(m.ID, "midtrans", "SNAP-1", dbgen.PaymentStatusPENDING, time.Now())
	before = count("midtrans")
	for _, gross := range []string{"", "9999.00", "10000.50"} {
		rec := e.midtrans(t, m.ID, "settlement", "accept", gross)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%q", gross)
		require.Equal(t, "AMOUNT_MISMATCH", errorCode(t, rec), "%q", gross)
	}
	require.EqualValues(t, 3, count("midtrans")-before)
	require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(m.ID))
}

// A payment stored without an amount is checked against the order total.
func TestWebhookIntegration_PaidAmountFallsBackToOrderTotal(t *testing.T) {
	e := newProviderEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	pay := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPENDING, time.Now())
	_, err := e.d.Pool.Exec(context.Background(), `UPDATE payments SET amount = NULL WHERE id = $1`, pay)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, e.xendit(t, o.ID, "inv-1", "PAID", 5000).Code)
	require.Equal(t, http.StatusNoContent, e.xendit(t, o.ID, "inv-1", "PAID", 10000).Code)
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
}

// errorProvider fails verification with an internal-looking error.
type errorProvider struct{ stubProvider }

func (errorProvider) VerifyWebhook(*http.Request, []byte) (payment.WebhookVerifyResult, error) {
	return payment.WebhookVerifyResult{}, errors.New("dial tcp 10.0.0.7:5432: secret detail")
}

// Callback error responses carry a fixed message, not the underlying error.
func TestWebhookIntegration_ErrorResponsesAreFixed(t *testing.T) {
	e := newWebhookEnv(t)
	e.h.Providers["broken"] = errorProvider{}
	check := func(name string, h payment.Webhook, provider, body string, status int, code, message string) {
		t.Helper()
		e.h = h
		e.reroute()
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhooks/payment/"+provider, strings.NewReader(body)))
		require.Equal(t, status, rec.Code, name)
		require.JSONEq(t, `{"error":{"code":`+strconv.Quote(code)+`,"message":`+strconv.Quote(message)+`}}`, rec.Body.String(), name)
	}
	valid := `{"order_id":"` + fx.UUIDString(e.order(dbgen.OrderStatusPENDINGPAYMENT, dbgen.PaymentStatusPENDING, dbgen.InventoryReservationStatusRESERVED).ID) + `","status":"PAID","amount":10000}`

	base := e.h
	check("verification error", base, "broken", `{}`, http.StatusBadRequest, "WEBHOOK_INVALID", "callback payload could not be verified")

	noRedis := base
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = client.Close() })
	noRedis.Replay = client
	check("replay store down", noRedis, "stub", valid, http.StatusInternalServerError, "REPLAY_STORE_ERROR", "callback could not be processed; retry later")

	noDB := base
	closed, err := pgxpool.New(context.Background(), e.d.URL)
	require.NoError(t, err)
	closed.Close()
	noDB.Pool, noDB.Q = closed, dbgen.New(closed)
	check("database down", noDB, "stub", valid, http.StatusInternalServerError, "SETTLEMENT_ERROR", "callback could not be processed; retry later")
}
