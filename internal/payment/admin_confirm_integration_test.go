package payment_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func confirmedPaymentID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Data map[string]string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.Data["paymentId"]
}

// A payment whose money was (partly) returned cannot be confirmed as paid.
func TestAdminConfirmPayment_RefusesRefundedPayments(t *testing.T) {
	for _, tc := range []struct {
		name          string
		older, latest dbgen.PaymentStatus
	}{
		{"latest refunded", dbgen.PaymentStatusEXPIRED, dbgen.PaymentStatusREFUNDED},
		{"latest partially refunded", dbgen.PaymentStatusEXPIRED, dbgen.PaymentStatusPARTIALLYREFUNDED},
		{"older partially refunded", dbgen.PaymentStatusPARTIALLYREFUNDED, dbgen.PaymentStatusPENDING},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWebhookEnv(t)
			o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
			older := e.addPayment(o.ID, "midtrans", "SNAP-1", tc.older, time.Now().Add(-time.Hour))
			latest := e.addPayment(o.ID, "midtrans", "SNAP-2", tc.latest, time.Now())
			rec := e.confirm(t, o.ID, e.tenant, ``)
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Equal(t, "INVALID_STATE", errorCode(t, rec))
			require.Equal(t, "PENDING_PAYMENT", e.d.OrderStatus(o.ID))
			require.Equal(t, string(tc.older), e.d.PaymentStatus(older))
			require.Equal(t, string(tc.latest), e.d.PaymentStatus(latest))
			require.Equal(t, "RESERVED", e.d.ReservationStatus(o.ReservationIDs[0]))
			require.Zero(t, e.d.AllEvents(o.ID))
		})
	}
}

// When one payment of the order is already PAID, confirming settles the order
// with it and records no second capture, whichever payment is the latest.
func TestAdminConfirmPayment_UsesPaymentThatIsAlreadyPaid(t *testing.T) {
	for _, latestStatus := range []dbgen.PaymentStatus{dbgen.PaymentStatusPENDING, dbgen.PaymentStatusEXPIRED, dbgen.PaymentStatusFAILED} {
		t.Run(string(latestStatus), func(t *testing.T) {
			e := newWebhookEnv(t)
			o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
			paid := e.addPayment(o.ID, "xendit", "inv-1", dbgen.PaymentStatusPAID, time.Now().Add(-time.Hour))
			latest := e.addPayment(o.ID, "xendit", "inv-2", latestStatus, time.Now())
			rec := e.confirm(t, o.ID, e.tenant, ``)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, fx.UUIDString(paid), confirmedPaymentID(t, rec))
			require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
			require.Equal(t, "PAID", e.d.PaymentStatus(paid))
			require.Equal(t, string(latestStatus), e.d.PaymentStatus(latest))
			require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM payments WHERE order_id = $1 AND status = 'PAID'`, o.ID))
			require.Zero(t, e.paymentEvents(latest, "PAID"))
			require.Equal(t, "COMMITTED", e.d.ReservationStatus(o.ReservationIDs[0]))
			require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
		})
	}
}

// Without a payment the confirmed transfer is recorded as a manual one.
func TestAdminConfirmPayment_CreatesManualPayment(t *testing.T) {
	e := newWebhookEnv(t)
	o := e.bareOrder(dbgen.OrderStatusPENDINGPAYMENT)
	rec := e.confirm(t, o.ID, e.tenant, ``)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "manual", e.d.Str(`SELECT provider FROM payments WHERE order_id = $1`, o.ID))
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
}

// An admin confirms a transfer while the provider reports a payment: the order is
// settled once, and when both are recorded the second is to be paid back.
func TestAdminConfirmPayment_RacesWithCallback(t *testing.T) {
	for i := 0; i < 6; i++ {
		e := newWebhookEnv(t)
		o := e.order(dbgen.OrderStatusPENDINGPAYMENT, dbgen.PaymentStatusPENDING, dbgen.InventoryReservationStatusRESERVED)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); e.post(t, o.ID, "PAID", 1) }()
		for range 2 {
			go func() { defer wg.Done(); e.confirm(t, o.ID, e.tenant, ``) }()
		}
		wg.Wait()
		require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
		paid := e.d.Int(`SELECT count(*) FROM payments WHERE order_id = $1 AND status = 'PAID'`, o.ID)
		require.Contains(t, []int{1, 2}, paid)
		require.Equal(t, paid-1, e.d.Events(o.ID, events.TopicPaymentLate))
		require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderPaid))
		require.Equal(t, 8, e.d.Stock(e.variant))
	}
}
