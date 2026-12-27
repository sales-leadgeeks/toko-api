//go:build integration

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/audit"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// paidProvider verifies every delivery as a PAID notification for one order,
// standing in for a provider re-sending its original settlement.
type paidProvider struct {
	orderID string
	amount  int64
}

func (p paidProvider) CreateIntent(context.Context, payment.IntentRequest) (payment.IntentResponse, error) {
	return payment.IntentResponse{}, nil
}

func (p paidProvider) VerifyWebhook(*http.Request, []byte) (payment.WebhookVerifyResult, error) {
	return payment.WebhookVerifyResult{Valid: true, OrderID: p.orderID, Amount: p.amount, Status: "PAID"}, nil
}

type topicCounter struct{ topics []string }

func (c *topicCounter) InsertDomainEvent(_ context.Context, arg dbgen.InsertDomainEventParams) (dbgen.DomainEvent, error) {
	c.topics = append(c.topics, arg.Topic)
	return dbgen.DomainEvent{ID: arg.AggregateID, Topic: arg.Topic, AggregateID: arg.AggregateID, Payload: arg.Payload}, nil
}

func (*topicCounter) MarkDomainEventDispatched(context.Context, pgtype.UUID) error { return nil }

func (*topicCounter) RecordDomainEventDispatchFailure(context.Context, dbgen.RecordDomainEventDispatchFailureParams) error {
	return nil
}

// TestRefundNeededIntegration drives the admin refund-needed list and the
// mark-refunded drain against a real Postgres, across two fresh tenants, then
// replays the original settlement webhook to prove REFUNDED is terminal.
//
// Run: DATABASE_URL=... go test -tags integration ./internal/admin -run TestRefundNeededIntegration
func TestRefundNeededIntegration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	suffix := uuid.NewString()[:8]
	tenantA, tenantB := uuid.New(), uuid.New()
	var auditResourceIDs []string
	t.Cleanup(func() {
		bg := context.Background()
		for _, id := range auditResourceIDs {
			if _, err := pool.Exec(bg, `DELETE FROM audit_logs WHERE action = 'payment.mark_refunded' AND resource_id = $1`, id); err != nil {
				t.Errorf("cleanup audit_logs: %v", err)
			}
		}
		for _, tid := range []uuid.UUID{tenantA, tenantB} {
			for _, stmt := range []string{
				`DELETE FROM payments WHERE tenant_id = $1`,
				`DELETE FROM orders WHERE tenant_id = $1`,
				`DELETE FROM tenants WHERE id = $1`,
			} {
				if _, err := pool.Exec(bg, stmt, tid); err != nil {
					t.Errorf("cleanup %q: %v", stmt, err)
				}
			}
		}
	})
	for i, tid := range []uuid.UUID{tenantA, tenantB} {
		slug := []string{"it-refund-a-", "it-refund-b-"}[i] + suffix
		if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, slug, name) VALUES ($1, $2, $3)`, tid, slug, "refund integration "+slug); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}

	base := time.Now().Add(-time.Hour)
	newOrder := func(t *testing.T, tid uuid.UUID, orderStatus string, payments ...string) (uuid.UUID, []uuid.UUID) {
		t.Helper()
		orderID := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, pricing_subtotal, pricing_total, tenant_id) VALUES ($1, $2::order_status, 2000, 2000, $3)`, orderID, orderStatus, tid); err != nil {
			t.Fatalf("order: %v", err)
		}
		ids := make([]uuid.UUID, 0, len(payments))
		for i, status := range payments {
			id := uuid.New()
			// Later payments are newer, so the last one is the order's latest.
			if _, err := pool.Exec(ctx, `INSERT INTO payments (id, order_id, provider, status, amount, tenant_id, created_at, updated_at) VALUES ($1, $2, 'midtrans', $3::payment_status, 2000, $4, $5, $5)`,
				id, orderID, status, tid, base.Add(time.Duration(i)*time.Minute)); err != nil {
				t.Fatalf("payment: %v", err)
			}
			ids = append(ids, id)
		}
		return orderID, ids
	}

	wantOrder, wantPay := newOrder(t, tenantA, "CANCELLED", "PAID")
	_, _ = newOrder(t, tenantA, "PAID", "PAID")
	_, _ = newOrder(t, tenantA, "CANCELLED", "PENDING")
	_, otherPay := newOrder(t, tenantB, "CANCELLED", "PAID")

	h := &OrdersHandler{Q: dbgen.New(pool), Pool: pool}
	recorder := audit.HTTPRecorder{
		Service: &audit.Service{Store: dbgen.New(pool), Enabled: true, SamplingRate: 1},
		OnError: func(err error) { t.Errorf("audit record: %v", err) },
	}
	router := chi.NewRouter()
	router.Get("/api/v1/admin/payments/refund-needed", h.ListRefundNeeded)
	router.With(RefundAuditCarrier, recorder.Middleware(audit.HTTPConfig{
		Action:          "payment.mark_refunded",
		ResourceType:    "payment",
		ResourceIDParam: "id",
		MetadataFunc:    MarkRefundedAuditMetadata,
	})).Post("/api/v1/admin/payments/{id}/mark-refunded", h.MarkRefunded)

	do := func(method, path string, tid uuid.UUID) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(tenant.WithTenant(req.Context(), tid.String()))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	list := func(t *testing.T, tid uuid.UUID) []map[string]any {
		t.Helper()
		rec := do(http.MethodGet, "/api/v1/admin/payments/refund-needed", tid)
		if rec.Code != http.StatusOK {
			t.Fatalf("list status = %d body=%s", rec.Code, rec.Body.String())
		}
		var body struct {
			Data       []map[string]any `json:"data"`
			Pagination struct {
				TotalItems int `json:"totalItems"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Pagination.TotalItems != len(body.Data) {
			t.Fatalf("totalItems = %d, rows = %d", body.Pagination.TotalItems, len(body.Data))
		}
		return body.Data
	}
	paymentStatus := func(t *testing.T, id uuid.UUID) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT status::text FROM payments WHERE id = $1`, id).Scan(&s); err != nil {
			t.Fatalf("payment status: %v", err)
		}
		return s
	}

	rows := list(t, tenantA)
	if len(rows) != 1 || rows[0]["id"] != wantPay[0].String() || rows[0]["orderId"] != wantOrder.String() || rows[0]["orderStatus"] != "cancelled" {
		t.Fatalf("tenant A list = %v, want exactly payment %s (cancelled)", rows, wantPay[0])
	}

	auditResourceIDs = append(auditResourceIDs, wantPay[0].String(), otherPay[0].String())
	rec := do(http.MethodPost, "/api/v1/admin/payments/"+wantPay[0].String()+"/mark-refunded", tenantA)
	if rec.Code != http.StatusOK {
		t.Fatalf("mark status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"refunded"`) {
		t.Fatalf("mark body = %s", rec.Body.String())
	}
	if rows := list(t, tenantA); len(rows) != 0 {
		t.Fatalf("list after mark = %v, want empty", rows)
	}
	if got := paymentStatus(t, wantPay[0]); got != "REFUNDED" {
		t.Fatalf("payment = %s, want REFUNDED", got)
	}
	var events_ int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM payment_events WHERE payment_id = $1 AND status = 'REFUNDED' AND payload->>'event' = $2`, wantPay[0], MarkRefundedEvent).Scan(&events_); err != nil || events_ != 1 {
		t.Fatalf("admin.mark_refunded payment_events = %d (%v), want 1", events_, err)
	}
	consolidated, err := (&payment.Service{Q: dbgen.New(pool)}).ConsolidatedStatus(ctx, wantOrder.String())
	if err != nil || consolidated != "REFUNDED" {
		t.Fatalf("consolidated = %q (%v), want REFUNDED", consolidated, err)
	}
	var metaRaw []byte
	if err := pool.QueryRow(ctx, `SELECT metadata FROM audit_logs WHERE action = 'payment.mark_refunded' AND resource_id = $1 AND status = 200`, wantPay[0].String()).Scan(&metaRaw); err != nil {
		t.Fatalf("audit_logs row: %v", err)
	}
	var meta map[string]any
	_ = json.Unmarshal(metaRaw, &meta)
	if meta["tenantId"] != tenantA.String() || meta["orderId"] != wantOrder.String() || meta["amount"] != float64(2000) {
		t.Fatalf("audit metadata = %s", metaRaw)
	}

	if rec := do(http.MethodPost, "/api/v1/admin/payments/"+wantPay[0].String()+"/mark-refunded", tenantA); rec.Code != http.StatusConflict {
		t.Fatalf("second mark status = %d, want 409", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/v1/admin/payments/"+otherPay[0].String()+"/mark-refunded", tenantA); rec.Code != http.StatusConflict && rec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant mark status = %d, want 409/404", rec.Code)
	}
	if got := paymentStatus(t, otherPay[0]); got != "PAID" {
		t.Fatalf("tenant B payment = %s, want PAID (untouched)", got)
	}
	if rows := list(t, tenantB); len(rows) != 1 || rows[0]["id"] != otherPay[0].String() {
		t.Fatalf("tenant B list = %v", rows)
	}

	// Replay the original settlement after mark-refunded (replay store off):
	// 204, payment stays REFUNDED, order untouched, no refund_needed, no
	// voucher usage.
	var usagesBefore int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM voucher_usages WHERE order_id = $1`, wantOrder).Scan(&usagesBefore)
	counter := &topicCounter{}
	wh := payment.Webhook{
		Q:         dbgen.New(pool),
		Pool:      pool,
		Providers: map[string]payment.Provider{"midtrans": paidProvider{orderID: wantOrder.String(), amount: 2000}},
		Events:    &events.Bus{Store: counter},
		Voucher:   &voucher.Service{},
	}
	whRouter := chi.NewRouter()
	whRouter.Post("/api/v1/webhooks/{provider}", wh.Handle)
	whRec := httptest.NewRecorder()
	whRouter.ServeHTTP(whRec, httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/midtrans", strings.NewReader(`{"transaction_status":"settlement"}`)))
	if whRec.Code != http.StatusNoContent {
		t.Fatalf("replay status = %d body=%s", whRec.Code, whRec.Body.String())
	}
	if got := paymentStatus(t, wantPay[0]); got != "REFUNDED" {
		t.Fatalf("payment after replay = %s, want REFUNDED", got)
	}
	var orderStatus string
	if err := pool.QueryRow(ctx, `SELECT status::text FROM orders WHERE id = $1`, wantOrder).Scan(&orderStatus); err != nil || orderStatus != "CANCELLED" {
		t.Fatalf("order after replay = %s (%v), want CANCELLED", orderStatus, err)
	}
	if len(counter.topics) != 0 {
		t.Fatalf("replay emitted events %v, want none (no payment.late, no order.paid)", counter.topics)
	}
	var usagesAfter int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM voucher_usages WHERE order_id = $1`, wantOrder).Scan(&usagesAfter)
	if usagesAfter != usagesBefore {
		t.Fatalf("voucher_usages %d -> %d, want unchanged", usagesBefore, usagesAfter)
	}
	var refundedEvents int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM payment_events WHERE payment_id = $1`, wantPay[0]).Scan(&refundedEvents)
	// The webhook records a notification for a refunded payment as a payment
	// event only (mark-refunded wrote the first one); the payment is untouched.
	if refundedEvents != 2 {
		t.Fatalf("payment_events after replay = %d, want 2 (mark-refunded + the replay recorded as an event only)", refundedEvents)
	}

	t.Run("a paid payment is listed although a newer one expired", func(t *testing.T) {
		// A callback names the payment it is about, so an order can be paid
		// through an older intent than its latest one.
		orderID, ids := newOrder(t, tenantA, "CANCELLED", "PAID", "EXPIRED")
		rows := list(t, tenantA)
		if len(rows) != 1 || rows[0]["id"] != ids[0].String() || rows[0]["amount"] != float64(2000) {
			t.Fatalf("list = %v, want payment %s", rows, ids[0])
		}
		auditResourceIDs = append(auditResourceIDs, ids[0].String(), ids[1].String())
		if rec := do(http.MethodPost, "/api/v1/admin/payments/"+ids[1].String()+"/mark-refunded", tenantA); rec.Code != http.StatusConflict {
			t.Fatalf("mark of the expired payment = %d, want 409", rec.Code)
		}
		if rec := do(http.MethodPost, "/api/v1/admin/payments/"+ids[0].String()+"/mark-refunded", tenantA); rec.Code != http.StatusOK {
			t.Fatalf("mark = %d body=%s", rec.Code, rec.Body.String())
		}
		if rows := list(t, tenantA); len(rows) != 0 {
			t.Fatalf("list after mark = %v, want empty", rows)
		}
		if got, err := (&payment.Service{Q: dbgen.New(pool)}).ConsolidatedStatus(ctx, orderID.String()); err != nil || got != "REFUNDED" {
			t.Fatalf("consolidated = %q (%v), want REFUNDED", got, err)
		}
	})

	t.Run("a second payment of a paid order is listed, the first is not", func(t *testing.T) {
		_, ids := newOrder(t, tenantA, "SHIPPED", "PAID", "PAID")
		if rows := list(t, tenantA); len(rows) != 0 {
			t.Fatalf("list = %v, want empty: nothing marks a payment as surplus", rows)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO payment_events (payment_id, status, payload) VALUES ($1, 'PAID', jsonb_build_object('event', $2::text))`, ids[1], payment.DuplicateCaptureEvent); err != nil {
			t.Fatal(err)
		}
		rows := list(t, tenantA)
		if len(rows) != 1 || rows[0]["id"] != ids[1].String() || rows[0]["orderStatus"] != "shipped" {
			t.Fatalf("list = %v, want payment %s (shipped)", rows, ids[1])
		}
		auditResourceIDs = append(auditResourceIDs, ids[0].String(), ids[1].String())
		if rec := do(http.MethodPost, "/api/v1/admin/payments/"+ids[0].String()+"/mark-refunded", tenantA); rec.Code != http.StatusConflict {
			t.Fatalf("mark of the payment that settled the order = %d, want 409", rec.Code)
		}
		if rec := do(http.MethodPost, "/api/v1/admin/payments/"+ids[1].String()+"/mark-refunded", tenantA); rec.Code != http.StatusOK {
			t.Fatalf("mark = %d body=%s", rec.Code, rec.Body.String())
		}
		if got := paymentStatus(t, ids[0]); got != "PAID" {
			t.Fatalf("payment that settled the order = %s, want PAID", got)
		}
	})

	t.Run("a partly refunded payment is listed with the rest", func(t *testing.T) {
		orderID, ids := newOrder(t, tenantA, "CANCELLED", "PARTIALLY_REFUNDED")
		if _, err := pool.Exec(ctx, `UPDATE payments SET refunded_amount = 500 WHERE id = $1`, ids[0]); err != nil {
			t.Fatal(err)
		}
		rows := list(t, tenantA)
		if len(rows) != 1 || rows[0]["id"] != ids[0].String() || rows[0]["amount"] != float64(1500) {
			t.Fatalf("list = %v, want payment %s with 1500 left", rows, ids[0])
		}
		// A gateway refund of the same payment is still open: marking the whole
		// payment refunded waits for it.
		var returnID uuid.UUID
		userID := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, name, email, password_hash) VALUES ($1, 'Refund IT', $2, 'x')`, userID, "it-refund-"+suffix+"@example.test"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
		if err := pool.QueryRow(ctx, `INSERT INTO returns (tenant_id, order_id, user_id, status, reason) VALUES ($1, $2, $3, 'APPROVED', 'x') RETURNING id`, tenantA, orderID, userID).Scan(&returnID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO refunds (tenant_id, return_id, order_id, payment_id, provider, amount, status) VALUES ($1, $2, $3, $4, 'midtrans', 1500, 'PENDING')`, tenantA, returnID, orderID, ids[0]); err != nil {
			t.Fatal(err)
		}
		auditResourceIDs = append(auditResourceIDs, ids[0].String())
		mark := func() int {
			return do(http.MethodPost, "/api/v1/admin/payments/"+ids[0].String()+"/mark-refunded", tenantA).Code
		}
		if code := mark(); code != http.StatusConflict {
			t.Fatalf("mark with an open refund = %d, want 409", code)
		}
		if _, err := pool.Exec(ctx, `UPDATE refunds SET status = 'FAILED' WHERE return_id = $1`, returnID); err != nil {
			t.Fatal(err)
		}
		// A refund is being reserved under the payment row lock right now: the
		// mark waits for it and then sees it.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, stmt := range []string{
			`SELECT 1 FROM payments WHERE order_id = $1 FOR UPDATE`,
			`UPDATE refunds SET status = 'PENDING' WHERE order_id = $1`,
		} {
			if _, err := tx.Exec(ctx, stmt, orderID); err != nil {
				t.Fatal(err)
			}
		}
		waiting := make(chan int, 1)
		go func() { waiting <- mark() }()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("mark-refunded never waited for the payment row")
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if code := <-waiting; code != http.StatusConflict {
			t.Fatalf("mark while a refund is reserved = %d, want 409", code)
		}
		if _, err := pool.Exec(ctx, `UPDATE refunds SET status = 'FAILED' WHERE return_id = $1`, returnID); err != nil {
			t.Fatal(err)
		}
		if code := mark(); code != http.StatusOK {
			t.Fatalf("mark = %d, want 200", code)
		}
		var refunded, audited int64
		if err := pool.QueryRow(ctx, `SELECT refunded_amount FROM payments WHERE id = $1`, ids[0]).Scan(&refunded); err != nil || refunded != 2000 {
			t.Fatalf("refunded_amount = %d (%v), want 2000", refunded, err)
		}
		if err := pool.QueryRow(ctx, `SELECT (metadata->>'amount')::bigint FROM audit_logs WHERE action = 'payment.mark_refunded' AND resource_id = $1 AND status = 200`, ids[0].String()).Scan(&audited); err != nil || audited != 1500 {
			t.Fatalf("audited amount = %d (%v), want 1500", audited, err)
		}
	})
}
