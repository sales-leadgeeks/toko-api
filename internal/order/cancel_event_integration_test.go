package order

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

// A customer who cancels an order gets the same event as one whose order staff
// cancelled, once.
func TestCustomerCancelEmitsEvent(t *testing.T) {
	d := fx.Open(t)
	h := &Handler{Q: d.Q, Pool: d.Pool, Events: &events.Bus{Store: d.Q}}
	r := chi.NewRouter()
	r.Post("/orders/{orderId}/cancel", h.Cancel)
	store := d.Tenant()
	user, email := d.User()
	require.Equal(t, "ok", d.Str(`UPDATE users SET email_verified_at = now() WHERE id = $1 RETURNING 'ok'`, user))
	order := d.Order(fx.OrderOpts{TenantID: store, UserID: user, PaymentStatus: dbgen.PaymentStatusPENDING, PaymentExpiresAt: time.Now().Add(time.Hour)})
	cancel := func() int {
		return web.Do(t, r, web.Caller{Tenant: store, User: user, Role: rbac.RoleCustomer}, http.MethodPost, "/orders/"+fx.UUIDString(order.ID)+"/cancel", "").Status
	}

	require.Equal(t, http.StatusOK, cancel())
	require.Equal(t, http.StatusBadRequest, cancel())
	require.Equal(t, "EXPIRED", d.PaymentStatus(order.PaymentID), "the order no longer offers the payment link")
	require.Equal(t, 1, d.AllEvents(order.ID))
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(d.Str(
		`SELECT payload::text FROM domain_events WHERE aggregate_id = $1 AND topic = $2 AND tenant_id = $3`, order.ID, events.TopicOrderCanceled, store)), &payload))
	require.Equal(t, map[string]any{
		"orderId": fx.UUIDString(order.ID), "tenantId": fx.UUIDString(store), "status": "CANCELLED",
		"source": "customer", "userId": fx.UUIDString(user), "email": email,
	}, payload)
}
