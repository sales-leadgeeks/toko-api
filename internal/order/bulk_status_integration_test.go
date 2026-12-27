package order

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestBulkStatusIntegration(t *testing.T) {
	e := newPaidOrderEnv(t)
	staff := web.Caller{Tenant: e.tenant, User: e.user, Role: rbac.RoleFulfillment}
	send := func(c web.Caller, body string) web.Response {
		return web.Do(t, http.HandlerFunc(e.h.BulkStatus), c, http.MethodPost, "/", body)
	}
	order := func(status dbgen.OrderStatus, tenant pgtype.UUID) string {
		return fx.UUIDString(e.d.Order(fx.OrderOpts{TenantID: tenant, UserID: e.user, Status: status}).ID)
	}
	paid, packed, foreign := order(dbgen.OrderStatusPAID, e.tenant), order(dbgen.OrderStatusPACKED, e.tenant), order(dbgen.OrderStatusPAID, e.d.Tenant())

	res := send(staff, fmt.Sprintf(`{"orderIds":[%q,%q,%q,%q,"nonsense"],"status":"PACKED"}`, paid, paid, packed, foreign))
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	require.Equal(t, []any{paid}, res.Get(t, "data", "updated"))
	codes := map[string]any{}
	for _, f := range res.Get(t, "data", "failed").([]any) {
		codes[f.(map[string]any)["orderId"].(string)] = f.(map[string]any)["code"]
	}
	require.Equal(t, map[string]any{packed: "INVALID_STATE", foreign: "NOT_FOUND", "nonsense": "NOT_FOUND"}, codes)
	var id pgtype.UUID
	require.NoError(t, id.Scan(foreign))
	require.Equal(t, "PAID", e.d.OrderStatus(id))

	require.Equal(t, []any{}, send(staff, fmt.Sprintf(`{"orderIds":[%q],"status":"SHIPPED"}`, packed)).Get(t, "data", "failed"))
	for name, body := range map[string]string{
		"cancel": fmt.Sprintf(`{"orderIds":[%q],"status":"CANCELLED"}`, paid), "paid": fmt.Sprintf(`{"orderIds":[%q],"status":"PAID"}`, paid),
		"no ids": `{"orderIds":[],"status":"PACKED"}`, "too many": `{"orderIds":["x"` + strings.Repeat(`,"x"`, maxBulkOrders) + `],"status":"PACKED"}`,
	} {
		res := send(staff, body)
		require.Equal(t, http.StatusBadRequest, res.Status, name)
		require.Equal(t, "VALIDATION_ERROR", res.Code(t), name)
	}
}
