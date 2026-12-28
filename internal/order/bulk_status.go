package order

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// maxBulkOrders bounds one bulk request.
const maxBulkOrders = 100

type bulkStatusFailure struct {
	OrderID string `json:"orderId"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// BulkStatus handles POST /admin/orders/bulk/status. Every order is changed on its
// own: one that cannot move does not stop the others.
func (h *AdminHandler) BulkStatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrderIDs []string `json:"orderIds"`
		Status   string   `json:"status"`
	}
	tenantID, ok := tenantFromRequest(r)
	err := common.DecodeJSON(r, &req)
	target := dbgen.OrderStatus(req.Status)
	switch {
	case !ok:
		err = common.ErrMissingTenant()
	case err != nil:
	case len(req.OrderIDs) == 0 || len(req.OrderIDs) > maxBulkOrders:
		err = common.ErrValidation("orderIds", "orderIds must have 1 to 100 ids")
	case !isAllowedAdminTarget(target):
		err = common.ErrValidation("status", "status must be PACKED, SHIPPED, OUT_FOR_DELIVERY, DELIVERED or CANCELLED")
	}
	if err != nil {
		common.WriteError(w, r, err, "update order status")
		return
	}
	updated, failed := []string{}, []bulkStatusFailure{}
	var done []string
	for _, raw := range req.OrderIDs {
		if slices.Contains(done, raw) {
			continue
		}
		done = append(done, raw)
		err := error(common.ErrNotFound("order not found"))
		if id, ok := common.ParseUUID(raw); ok {
			err = h.changeBulk(r.Context(), tenantID, id, target)
		}
		var appErr *common.AppError
		switch {
		case err == nil:
			updated = append(updated, raw)
		case errors.As(err, &appErr):
			failed = append(failed, bulkStatusFailure{raw, appErr.Code, appErr.Message})
		default:
			zerolog.Ctx(r.Context()).Error().Err(err).Str("order_id", raw).Msg("bulk order status failed")
			failed = append(failed, bulkStatusFailure{raw, "INTERNAL", "the order could not be changed"})
		}
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"updated": updated, "failed": failed}})
}

// changeBulk cancels unpaid orders only: a paid one needs a refund, so staff decide about
// each.
func (h *AdminHandler) changeBulk(ctx context.Context, tenantID, id pgtype.UUID, target dbgen.OrderStatus) error {
	if target == dbgen.OrderStatusCANCELLED {
		status, err := h.Q.AdminGetOrderStatus(ctx, dbgen.AdminGetOrderStatusParams{ID: id, TenantID: tenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			return common.ErrNotFound("order not found")
		}
		if err != nil {
			return fmt.Errorf("load order: %w", err)
		}
		if status != dbgen.OrderStatusPENDINGPAYMENT {
			return common.NewAppError("INVALID_STATE", "only unpaid orders can be cancelled together", http.StatusConflict, nil)
		}
		return cancelError(h.cancelPending(ctx, tenantID, id)) // refuses one that is paid by now
	}
	return h.changeStatus(ctx, tenantID, id, target)
}
