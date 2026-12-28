package platform_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/payment"
)

// returnEvents reads the events of an order, oldest first.
func (e *rtest) returnEvents(orderID string) (topics []string, last map[string]any) {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT topic, payload FROM domain_events WHERE aggregate_id = $1 AND tenant_id = $2 ORDER BY occurred_at`, orderID, e.tenA)
	require.NoError(e.t, err)
	defer rows.Close()
	for rows.Next() {
		var topic string
		var payload []byte
		require.NoError(e.t, rows.Scan(&topic, &payload))
		topics = append(topics, topic)
		last = nil
		require.NoError(e.t, json.Unmarshal(payload, &last))
	}
	require.NoError(e.t, rows.Err())
	return topics, last
}

func TestReturnEvents(t *testing.T) {
	e := newRTest(t)
	e.handler.Events = &events.Bus{Store: dbgen.New(e.pool)}
	s := e.seed(e.tenA, e.userA, "fake")
	e.exec(`DELETE FROM returns WHERE id = $1`, s.ret)
	e.exec(`UPDATE orders SET order_number = 'ORD-RET' WHERE id = $1`, s.order)
	t.Cleanup(func() { e.exec(`DELETE FROM domain_events WHERE aggregate_id = $1`, s.order) })
	var email string
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT email::text FROM users WHERE id = $1`, e.userA).Scan(&email))

	do := func(method, path string, body any, want int) resp {
		t.Helper()
		out := e.doCtx(context.Background(), method, path, e.tenA, body)
		require.Equal(t, want, out.Status, out.Raw)
		return out
	}
	create := "/orders/" + s.order + "/returns"
	returnID, _ := do(http.MethodPost, create, map[string]any{"reason": "Rusak"}, http.StatusCreated).data()["id"].(string)
	do(http.MethodPost, create, map[string]any{"reason": "Rusak"}, http.StatusConflict)
	topics, payload := e.returnEvents(s.order)
	require.Equal(t, []string{events.TopicReturnRequested}, topics, "a refused request emits nothing")
	require.Equal(t, map[string]any{
		"returnId": returnID, "orderId": s.order, "orderNumber": "ORD-RET", "tenantId": e.tenA,
		"status": "REQUESTED", "userId": e.userA, "email": email,
	}, payload)

	for _, status := range []string{"REJECTED", "APPROVED", "APPROVED", "CANCELLED", "RECEIVED"} {
		do(http.MethodPatch, "/admin/returns/"+returnID, map[string]any{"status": status}, http.StatusOK)
	}
	topics, _ = e.returnEvents(s.order)
	require.Equal(t, []string{
		events.TopicReturnRequested, events.TopicReturnRejected, events.TopicReturnApproved,
		events.TopicReturnCanceled, events.TopicReturnReceived,
	}, topics, "saving the same status again emits nothing")

	// A refund the gateway refuses is tried again by staff, so the customer hears
	// about the one that went through.
	e.gw.set(payment.RefundResult{}, &payment.RefundError{Code: "REJECTED", Message: "no", Definite: true})
	require.Equal(t, http.StatusBadGateway, e.refund(e.tenA, returnID, nil).Status)
	after, _ := e.returnEvents(s.order)
	require.Equal(t, topics, after)
	e.gw.set(payment.RefundResult{ProviderRef: "r-1", Status: payment.RefundStatusSucceeded}, nil)
	require.Equal(t, http.StatusOK, e.refund(e.tenA, returnID, map[string]any{"amount": 40000}).Status)
	require.Equal(t, http.StatusConflict, e.refund(e.tenA, returnID, nil).Status)
	after, payload = e.returnEvents(s.order)
	require.Equal(t, append(topics, events.TopicReturnRefunded), after)
	require.EqualValues(t, 40000, payload["refundAmount"])
	require.Equal(t, email, payload["email"])
}
