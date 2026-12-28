package order_test

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/order"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/shipping"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

// Staff move an order with a shipment: the customer hears about it, and the shipment
// goes along.
func TestStaffMoveTheShipmentToo(t *testing.T) {
	d := fx.Open(t)
	bus := &events.Bus{Store: d.Q}
	h := &order.AdminHandler{Q: d.Q, Pool: d.Pool, Events: bus, Shipments: &shipping.Service{Q: d.Q, Pool: d.Pool, Events: bus}}
	r := chi.NewRouter()
	r.Patch("/orders/{id}/status", h.PatchStatus)
	store := d.Tenant()
	user, _ := d.User()
	staff := web.Caller{Tenant: store, Role: rbac.RoleOwner}
	move := func(id, status string) int {
		return web.Do(t, r, staff, http.MethodPatch, "/orders/"+id+"/status", `{"status":"`+status+`"}`).Status
	}

	o := d.Order(fx.OrderOpts{TenantID: store, UserID: user, Status: dbgen.OrderStatusPACKED})
	id := fx.UUIDString(o.ID)
	shipment := d.Str(`INSERT INTO shipments(order_id, tenant_id, status) VALUES ($1, $2, 'PENDING') RETURNING id::text`, o.ID, store)
	for _, status := range []string{"SHIPPED", "OUT_FOR_DELIVERY", "DELIVERED"} {
		require.Equal(t, http.StatusNoContent, move(id, status))
		require.Equal(t, status, d.OrderStatus(o.ID))
		require.Equal(t, status, d.Str(`SELECT status::text FROM shipments WHERE id = $1`, shipment))
	}
	require.Equal(t, http.StatusConflict, move(id, "SHIPPED"))
	require.Equal(t, 3, d.Int(`SELECT count(*) FROM domain_events WHERE aggregate_id = $1 AND topic LIKE 'shipment.%'`, shipment))
	require.Equal(t, 3, d.Int(`SELECT count(*) FROM shipment_events WHERE shipment_id = $1`, shipment))

	// Without a shipment only the order moves.
	plain := d.Order(fx.OrderOpts{TenantID: store, UserID: user, Status: dbgen.OrderStatusPACKED})
	require.Equal(t, http.StatusNoContent, move(fx.UUIDString(plain.ID), "SHIPPED"))
	require.Equal(t, "SHIPPED", d.OrderStatus(plain.ID))
}
