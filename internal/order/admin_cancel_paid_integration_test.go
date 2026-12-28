package order

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/tenant"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// Run with: TEST_DATABASE_URL=<migrated db> go test ./internal/order/ -run CancelPaid

type paidOrderEnv struct {
	d       *fx.DB
	h       *AdminHandler
	tenant  pgtype.UUID
	user    pgtype.UUID
	email   string
	product [2]pgtype.UUID
	variant [2]pgtype.UUID
}

func newPaidOrderEnv(t *testing.T) *paidOrderEnv {
	d := fx.Open(t)
	e := &paidOrderEnv{d: d, tenant: d.Tenant()}
	e.user, e.email = d.User()
	for i := range e.variant {
		e.product[i], e.variant[i] = d.Variant(e.tenant, 10)
	}
	e.h = &AdminHandler{Q: d.Q, Pool: d.Pool, Events: &events.Bus{Store: d.Q}}
	obs.MustRegisterDomainMetrics("toko", prometheus.NewRegistry())
	return e
}

// paidOrder seeds an order that checkout reserved (2 units of the first
// variant on a flash sale, 3 of the second) and a payment settled.
func (e *paidOrderEnv) paidOrder(t *testing.T, paymentStatus dbgen.PaymentStatus) fx.Order {
	t.Helper()
	o := e.d.Order(fx.OrderOpts{
		TenantID: e.tenant, UserID: e.user, PaymentExpiresAt: time.Now(), PaymentStatus: paymentStatus,
		Lines: []fx.Line{
			{ProductID: e.product[0], VariantID: e.variant[0], Qty: 2, FlashSale: true},
			{ProductID: e.product[1], VariantID: e.variant[1], Qty: 3},
		},
	})
	for _, stmt := range []string{
		`UPDATE orders SET status = 'PAID' WHERE id = $1`,
		`UPDATE inventory_reservations SET status = 'COMMITTED' WHERE order_id = $1`,
		`UPDATE flash_sale_order_items SET status = 'COMMITTED' WHERE order_id = $1`,
	} {
		e.exec(t, stmt, o.ID)
	}
	return o
}

func (e *paidOrderEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := e.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

func (e *paidOrderEnv) cancel(tenantID, orderID pgtype.UUID) (int, string) {
	r := chi.NewRouter()
	r.Patch("/orders/{id}/status", e.h.PatchStatus)
	req := httptest.NewRequest(http.MethodPatch, "/orders/"+fx.UUIDString(orderID)+"/status", strings.NewReader(`{"status":"CANCELLED"}`))
	req = req.WithContext(tenant.WithTenant(req.Context(), fx.UUIDString(tenantID)))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Error.Code
}

func (e *paidOrderEnv) sold(o fx.Order) int {
	return e.d.Int(`SELECT sold_count FROM flash_sale_items WHERE id = $1`, o.FlashItemIDs[0])
}

func (e *paidOrderEnv) refundNeeded(t *testing.T) []dbgen.AdminListRefundNeededPaymentsRow {
	t.Helper()
	rows, err := e.d.Q.AdminListRefundNeededPayments(context.Background(), dbgen.AdminListRefundNeededPaymentsParams{TenantID: e.tenant, LimitValue: 50})
	require.NoError(t, err)
	return rows
}

func refundNeededMetric(provider string) float64 {
	return testutil.ToFloat64(obs.PaymentRefundNeededTotal.WithLabelValues(provider, obs.RefundReasonOrderCancelled))
}

func TestAdminCancelPaidOrder(t *testing.T) {
	e := newPaidOrderEnv(t)
	o := e.paidOrder(t, dbgen.PaymentStatusPAID)
	other := e.paidOrder(t, dbgen.PaymentStatusPAID)
	require.Equal(t, 6, e.d.Stock(e.variant[0]))
	require.Equal(t, 4, e.d.Stock(e.variant[1]))
	require.Equal(t, 2, e.sold(o))
	require.Empty(t, e.refundNeeded(t))
	before := refundNeededMetric("stub")

	code, _ := e.cancel(e.tenant, o.ID)
	require.Equal(t, http.StatusNoContent, code)
	require.Equal(t, "CANCELLED", e.d.OrderStatus(o.ID))
	require.Equal(t, 8, e.d.Stock(e.variant[0]))
	require.Equal(t, 7, e.d.Stock(e.variant[1]))
	require.Equal(t, 0, e.sold(o))
	require.Equal(t, "RELEASED", e.d.Str(`SELECT status FROM flash_sale_order_items WHERE order_id = $1`, o.ID))
	for _, id := range o.ReservationIDs {
		require.Equal(t, "RELEASED", e.d.ReservationStatus(id))
	}

	// The money is still with the shop: the payment stays PAID and is listed.
	require.Equal(t, "PAID", e.d.PaymentStatus(o.PaymentID))
	rows := e.refundNeeded(t)
	require.Len(t, rows, 1)
	require.Equal(t, o.PaymentID, rows[0].ID)
	require.EqualValues(t, 10000, rows[0].Amount)
	require.EqualValues(t, 1, refundNeededMetric("stub")-before)

	require.Equal(t, 1, e.d.AllEvents(o.ID))
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(e.d.Str(`SELECT payload::text FROM domain_events WHERE aggregate_id = $1 AND topic = $2`, o.ID, events.TopicOrderCanceled)), &payload))
	require.Equal(t, map[string]any{
		"orderId": fx.UUIDString(o.ID), "tenantId": fx.UUIDString(e.tenant), "status": "CANCELLED",
		"source": "admin", "userId": fx.UUIDString(e.user), "email": e.email,
	}, payload)

	// The other order keeps everything it holds.
	require.Equal(t, "PAID", e.d.OrderStatus(other.ID))
	require.Equal(t, "COMMITTED", e.d.ReservationStatus(other.ReservationIDs[0]))
	require.Equal(t, 2, e.sold(other))

	// Cancelling again changes nothing.
	code, errCode := e.cancel(e.tenant, o.ID)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "INVALID_STATE", errCode)
	require.Equal(t, 8, e.d.Stock(e.variant[0]))
	require.Equal(t, 0, e.sold(o))
	require.EqualValues(t, 1, refundNeededMetric("stub")-before)
	require.Equal(t, 1, e.d.AllEvents(o.ID))
}

func TestAdminCancelPaidOrderOfAnotherTenantIsNotFound(t *testing.T) {
	e := newPaidOrderEnv(t)
	o := e.paidOrder(t, dbgen.PaymentStatusPAID)
	intruder := e.d.Tenant()
	code, _ := e.cancel(intruder, o.ID)
	require.Equal(t, http.StatusNotFound, code)
	require.ErrorIs(t, e.h.cancelPaid(context.Background(), intruder, o.ID), errOrderNotFound)
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, 8, e.d.Stock(e.variant[0]))
}

// Concurrent cancellations of one paid order return its stock and quota once.
func TestAdminCancelPaidOrderConcurrently(t *testing.T) {
	e := newPaidOrderEnv(t)
	o := e.paidOrder(t, dbgen.PaymentStatusPAID)
	before := refundNeededMetric("stub")
	const n = 8
	codes := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i], _ = e.cancel(e.tenant, o.ID)
		}()
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, code := range codes {
		if code == http.StatusNoContent {
			ok++
			continue
		}
		require.Equal(t, http.StatusConflict, code)
	}
	require.Equal(t, 1, ok)
	require.Equal(t, 10, e.d.Stock(e.variant[0]))
	require.Equal(t, 10, e.d.Stock(e.variant[1]))
	require.Equal(t, 0, e.sold(o))
	require.Equal(t, 1, e.d.Events(o.ID, events.TopicOrderCanceled))
	require.EqualValues(t, 1, refundNeededMetric("stub")-before)
}

// Cancelling races with packing the same order: exactly one wins, and stock
// comes back only with the cancellation.
func TestAdminCancelPaidOrderRacesWithPacking(t *testing.T) {
	for range 8 {
		e := newPaidOrderEnv(t)
		o := e.paidOrder(t, dbgen.PaymentStatusPAID)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); e.cancel(e.tenant, o.ID) }()
		go func() {
			defer wg.Done()
			_, _ = e.d.Q.UpdateOrderStatusIfAllowed(context.Background(), dbgen.UpdateOrderStatusIfAllowedParams{ID: o.ID, Status: dbgen.OrderStatusPACKED})
		}()
		wg.Wait()
		switch status := e.d.OrderStatus(o.ID); status {
		case "CANCELLED":
			require.Equal(t, 10, e.d.Stock(e.variant[0]))
			require.Equal(t, "RELEASED", e.d.ReservationStatus(o.ReservationIDs[0]))
		case "PACKED":
			require.Equal(t, 8, e.d.Stock(e.variant[0]))
			require.Equal(t, "COMMITTED", e.d.ReservationStatus(o.ReservationIDs[0]))
			require.Zero(t, e.d.AllEvents(o.ID))
		default:
			t.Fatalf("order status = %s", status)
		}
	}
}

// Orders over the same variants are cancelled at the same time: they lock the
// stock rows in the same order and all succeed.
func TestAdminCancelPaidOrdersShareStockRows(t *testing.T) {
	e := newPaidOrderEnv(t)
	var orders []fx.Order
	for range 3 { // 3 x 3 units fit in the stock of 10
		orders = append(orders, e.paidOrder(t, dbgen.PaymentStatusPAID))
	}
	var wg sync.WaitGroup
	for _, o := range orders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := e.cancel(e.tenant, o.ID)
			if code != http.StatusNoContent {
				t.Errorf("cancel = %d", code)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, 10, e.d.Stock(e.variant[0]))
	require.Equal(t, 10, e.d.Stock(e.variant[1]))
}

// Only units the order still holds come back: a reservation whose stock was
// returned earlier is left alone, one that was never committed is returned.
func TestAdminCancelPaidOrderReleasesOnlyHeldStock(t *testing.T) {
	e := newPaidOrderEnv(t)
	o := e.paidOrder(t, dbgen.PaymentStatusPAID)
	e.exec(t, `UPDATE inventory_reservations SET status = 'EXPIRED' WHERE id = $1`, o.ReservationIDs[0])
	e.exec(t, `UPDATE inventory_reservations SET status = 'RESERVED' WHERE id = $1`, o.ReservationIDs[1])
	code, _ := e.cancel(e.tenant, o.ID)
	require.Equal(t, http.StatusNoContent, code)
	require.Equal(t, 8, e.d.Stock(e.variant[0]))
	require.Equal(t, 10, e.d.Stock(e.variant[1]))
	require.Equal(t, "EXPIRED", e.d.ReservationStatus(o.ReservationIDs[0]))
	require.Equal(t, "RELEASED", e.d.ReservationStatus(o.ReservationIDs[1]))
}

// What the refund-needed list shows depends on the money still held.
func TestAdminCancelPaidOrderPayments(t *testing.T) {
	t.Run("already refunded", func(t *testing.T) {
		e := newPaidOrderEnv(t)
		o := e.paidOrder(t, dbgen.PaymentStatusREFUNDED)
		before := refundNeededMetric("stub")
		code, _ := e.cancel(e.tenant, o.ID)
		require.Equal(t, http.StatusNoContent, code)
		require.Empty(t, e.refundNeeded(t))
		require.Zero(t, refundNeededMetric("stub")-before)
		require.Equal(t, 10, e.d.Stock(e.variant[0]))
	})
	t.Run("partially refunded", func(t *testing.T) {
		e := newPaidOrderEnv(t)
		o := e.paidOrder(t, dbgen.PaymentStatusPARTIALLYREFUNDED)
		e.exec(t, `UPDATE payments SET refunded_amount = 4000 WHERE id = $1`, o.PaymentID)
		before := refundNeededMetric("stub")
		code, _ := e.cancel(e.tenant, o.ID)
		require.Equal(t, http.StatusNoContent, code)
		rows := e.refundNeeded(t)
		require.Len(t, rows, 1)
		require.EqualValues(t, 6000, rows[0].Amount)
		require.EqualValues(t, 1, refundNeededMetric("stub")-before)
	})
	t.Run("open intents are closed, the older paid one is listed", func(t *testing.T) {
		e := newPaidOrderEnv(t)
		o := e.paidOrder(t, dbgen.PaymentStatusPAID)
		e.exec(t, `INSERT INTO payments(order_id, provider, status, amount, tenant_id, created_at) VALUES ($1, 'xendit', 'PENDING', 10000, $2, now() + interval '1 minute')`, o.ID, e.tenant)
		before := refundNeededMetric("xendit")
		code, _ := e.cancel(e.tenant, o.ID)
		require.Equal(t, http.StatusNoContent, code)
		require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM payments p JOIN payment_events ev ON ev.payment_id = p.id AND ev.status = 'EXPIRED' WHERE p.order_id = $1 AND p.provider = 'xendit' AND p.status = 'EXPIRED'`, o.ID))
		rows := e.refundNeeded(t)
		require.Len(t, rows, 1)
		require.Equal(t, o.PaymentID, rows[0].ID)
		require.Zero(t, refundNeededMetric("xendit")-before)
	})
}

// A failure anywhere rolls the whole cancellation back.
func TestAdminCancelPaidOrderIsAtomic(t *testing.T) {
	e := newPaidOrderEnv(t)
	o := e.paidOrder(t, dbgen.PaymentStatusPAID)
	// Returning the units of the first variant overflows its stock column, after
	// the order was already moved to CANCELLED in the same transaction.
	const maxStock = 1<<31 - 1
	e.exec(t, `UPDATE product_variants SET stock = $2 WHERE id = $1`, e.variant[0], maxStock)
	before := refundNeededMetric("stub")
	code, _ := e.cancel(e.tenant, o.ID)
	require.Equal(t, http.StatusInternalServerError, code)
	require.Equal(t, "PAID", e.d.OrderStatus(o.ID))
	require.Equal(t, maxStock, e.d.Stock(e.variant[0]))
	require.Equal(t, 7, e.d.Stock(e.variant[1]))
	require.Equal(t, 2, e.sold(o))
	for _, id := range o.ReservationIDs {
		require.Equal(t, "COMMITTED", e.d.ReservationStatus(id))
	}
	require.Zero(t, e.d.AllEvents(o.ID))
	require.Zero(t, refundNeededMetric("stub")-before)
}
