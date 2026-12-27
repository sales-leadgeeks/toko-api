package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/reservation"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// AdminOrderStore is the tenant-scoped query surface used by AdminHandler.
// *dbgen.Queries satisfies it.
type AdminOrderStore interface {
	AdminGetOrderStatus(ctx context.Context, arg dbgen.AdminGetOrderStatusParams) (dbgen.OrderStatus, error)
	AdminUpdateOrderStatusIfAllowed(ctx context.Context, arg dbgen.AdminUpdateOrderStatusIfAllowedParams) (pgtype.UUID, error)
	IsOrderRefunded(ctx context.Context, orderID pgtype.UUID) (bool, error)
	HasReversedPayment(ctx context.Context, orderID pgtype.UUID) (bool, error)
}

// AdminHandler provides administrative order management endpoints.
type AdminHandler struct {
	Q AdminOrderStore
	// Pool runs a cancellation together with the stock release in one
	// transaction. Nil falls back to the plain status transition (unit
	// tests only).
	Pool *pgxpool.Pool
	// Events announces a cancellation. Optional: nil skips the event.
	Events *events.Bus
	// Shipments moves the shipment of an order together with the order. Optional.
	Shipments interface {
		Advance(ctx context.Context, orderID pgtype.UUID, to dbgen.OrderStatus) (bool, error)
	}
}

var errOrderStatusChanged = errors.New("order status changed concurrently")

type patchStatusRequest struct {
	Status string `json:"status"`
}

// PatchStatus updates the order status with state-machine validation.
func (h *AdminHandler) PatchStatus(w http.ResponseWriter, r *http.Request) {
	if h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "order queries not configured", nil)
		return
	}
	orderID := chi.URLParam(r, "id")
	oID, err := parseUUID(orderID)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	var req patchStatusRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	if req.Status == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "status is required", nil)
		return
	}
	target := dbgen.OrderStatus(req.Status)
	if !isAllowedAdminTarget(target) {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "unsupported status", nil)
		return
	}
	tenantID, ok := tenantFromRequest(r)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "MISSING_TENANT", "tenant is required", nil)
		return
	}
	if err := h.changeStatus(r.Context(), tenantID, oID, target); err != nil {
		common.WriteError(w, r, err, "update order status")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// changeStatus moves an order of the store to target. What the caller did wrong
// is an AppError. An order of another store is like one that does not exist.
func (h *AdminHandler) changeStatus(ctx context.Context, tenantID, orderID pgtype.UUID, target dbgen.OrderStatus) error {
	current, err := h.Q.AdminGetOrderStatus(ctx, dbgen.AdminGetOrderStatusParams{ID: orderID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return common.ErrNotFound("order not found")
	}
	if err != nil {
		return fmt.Errorf("load order: %w", err)
	}
	if !isAllowedTransition(current, target) {
		return common.NewAppError("INVALID_STATE", "cannot transition to equal or previous state", http.StatusConflict, nil)
	}
	if target == dbgen.OrderStatusPACKED || target == dbgen.OrderStatusSHIPPED {
		if err := reservation.NotRefunded(ctx, h.Q, orderID); err != nil {
			return err
		}
	}
	if target == dbgen.OrderStatusCANCELLED && current == dbgen.OrderStatusPACKED {
		if gone, err := moneyIsGone(ctx, h.Q, orderID); err != nil {
			return err
		} else if !gone {
			return common.NewAppError("INVALID_STATE", "a packed order can be cancelled only after its payment was refunded in full or taken back", http.StatusConflict, nil)
		}
	}
	if h.Shipments != nil {
		if moved, err := h.Shipments.Advance(ctx, orderID, target); err != nil {
			return fmt.Errorf("advance shipment: %w", err)
		} else if moved {
			return nil
		}
	}
	if target == dbgen.OrderStatusCANCELLED && h.Pool != nil {
		// Cancelling also gives back the stock and flash-sale quota the order
		// holds and expires its pending payments, in one transaction.
		cancel := h.cancelPending
		if current == dbgen.OrderStatusPAID || current == dbgen.OrderStatusPACKED {
			cancel = h.cancelPaid
		}
		return cancelError(cancel(ctx, tenantID, orderID))
	}
	if _, err := h.Q.AdminUpdateOrderStatusIfAllowed(ctx, dbgen.AdminUpdateOrderStatusIfAllowedParams{ID: orderID, TenantID: tenantID, Status: target}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return common.NewAppError("INVALID_STATE", "state transition not allowed", http.StatusConflict, err)
		}
		return fmt.Errorf("update order status: %w", err)
	}
	return nil
}

func cancelError(err error) error {
	switch {
	case errors.Is(err, errOrderStatusChanged):
		return common.NewAppError("ORDER_STATUS_CHANGED", "order status changed concurrently; reload and retry", http.StatusConflict, err)
	case errors.Is(err, errOrderNotFound):
		return common.ErrNotFound("order not found")
	case err != nil:
		return fmt.Errorf("cancel order: %w", err)
	}
	return nil
}

// moneyIsGone reports that there is nothing left to send a packed order for.
func moneyIsGone(ctx context.Context, q interface {
	IsOrderRefunded(ctx context.Context, orderID pgtype.UUID) (bool, error)
	HasReversedPayment(ctx context.Context, orderID pgtype.UUID) (bool, error)
}, orderID pgtype.UUID) (bool, error) {
	refunded, err := q.IsOrderRefunded(ctx, orderID)
	if err != nil {
		return false, fmt.Errorf("look for a refund: %w", err)
	}
	if refunded {
		return true, nil
	}
	reversed, err := q.HasReversedPayment(ctx, orderID)
	if err != nil {
		return false, fmt.Errorf("look for a reversed payment: %w", err)
	}
	return reversed, nil
}

// cancelPending cancels a PENDING_PAYMENT order of tenantID and releases what
// it holds, following the global lock order (internal/reservation): the order
// row first, then its payments, then its reservations and stock. A pending
// payment is expired (with a payment event) so it is no longer reused. It
// returns errOrderStatusChanged when the order left PENDING_PAYMENT before its
// row was locked, and errOrderNotFound when it is not this tenant's order.
func (h *AdminHandler) cancelPending(ctx context.Context, tenantID, orderID pgtype.UUID) error {
	var canceled dbgen.DomainEvent
	err := txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		tx, err := h.Pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		qtx := dbgen.New(tx)
		ord, err := qtx.GetOrderByIDForUpdate(ctx, orderID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderNotFound
			}
			return fmt.Errorf("lock order: %w", err)
		}
		if !cart.UUIDEqual(ord.TenantID, tenantID) {
			return errOrderNotFound
		}
		if ord.Status != dbgen.OrderStatusPENDINGPAYMENT {
			return errOrderStatusChanged
		}
		if err := expirePendingPayments(ctx, qtx, orderID, "admin"); err != nil {
			return err
		}
		if _, err := qtx.AdminUpdateOrderStatusIfAllowed(ctx, dbgen.AdminUpdateOrderStatusIfAllowedParams{ID: orderID, TenantID: tenantID, Status: dbgen.OrderStatusCANCELLED}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderStatusChanged
			}
			return fmt.Errorf("cancel order: %w", err)
		}
		if _, err := reservation.ReleaseOrder(ctx, qtx, orderID, dbgen.InventoryReservationStatusRELEASED); err != nil {
			return err
		}
		if canceled, err = recordCanceled(ctx, h.Events, qtx, ord, "admin"); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return err
	}
	h.Events.DispatchLogged(ctx, canceled)
	return nil
}

// cancelPaid cancels a PAID order, or a PACKED one whose money is gone, of tenantID and returns its stock and
// flash-sale quota, with the same lock order and errors as cancelPending. It
// never calls the payment provider: a captured payment keeps its status, which
// puts it in the refund-needed list (GET /admin/payments/refund-needed) until
// staff have refunded it by hand. Intents that are still open are expired.
func (h *AdminHandler) cancelPaid(ctx context.Context, tenantID, orderID pgtype.UUID) error {
	var captured []dbgen.Payment
	var canceled dbgen.DomainEvent
	err := txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		captured = nil
		tx, err := h.Pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		qtx := dbgen.New(tx)
		ord, err := qtx.GetOrderByIDForUpdate(ctx, orderID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderNotFound
			}
			return fmt.Errorf("lock order: %w", err)
		}
		if !cart.UUIDEqual(ord.TenantID, tenantID) {
			return errOrderNotFound
		}
		if ord.Status != dbgen.OrderStatusPAID && ord.Status != dbgen.OrderStatusPACKED {
			return errOrderStatusChanged
		}
		payments, err := qtx.ListPaymentsByOrderForUpdate(ctx, orderID)
		if err != nil {
			return fmt.Errorf("lock payments: %w", err)
		}
		for _, p := range payments {
			if p.Status == dbgen.PaymentStatusPAID || p.Status == dbgen.PaymentStatusPARTIALLYREFUNDED {
				captured = append(captured, p)
			}
		}
		if ord.Status == dbgen.OrderStatusPACKED { // it may have been packed only now
			if gone, err := moneyIsGone(ctx, qtx, orderID); err != nil {
				return err
			} else if !gone {
				return errOrderStatusChanged
			}
		}
		if err := expirePendingPayments(ctx, qtx, orderID, "admin"); err != nil {
			return err
		}
		if _, err := qtx.AdminUpdateOrderStatusIfAllowed(ctx, dbgen.AdminUpdateOrderStatusIfAllowedParams{ID: orderID, TenantID: tenantID, Status: dbgen.OrderStatusCANCELLED}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errOrderStatusChanged
			}
			return fmt.Errorf("cancel order: %w", err)
		}
		if _, err := reservation.ReleasePaidOrder(ctx, qtx, tenantID, orderID); err != nil {
			return err
		}
		if canceled, err = recordCanceled(ctx, h.Events, qtx, ord, "admin"); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return err
	}
	for _, p := range captured {
		// Drives the PaymentRefundNeeded alert.
		provider := strings.ToLower(strings.TrimSpace(p.Provider.String))
		if provider == "" {
			provider = "unknown"
		}
		obs.IncPaymentRefundNeeded(provider, obs.RefundReasonOrderCancelled)
	}
	h.Events.DispatchLogged(ctx, canceled)
	return nil
}

// expirePendingPayments expires the order's open intents, each with a payment
// event, so none of them is reused for an order that is being cancelled.
func expirePendingPayments(ctx context.Context, qtx *dbgen.Queries, orderID pgtype.UUID, source string) error {
	paymentIDs, err := qtx.ExpirePendingPaymentsByOrder(ctx, orderID)
	if err != nil {
		return fmt.Errorf("expire payments: %w", err)
	}
	eventPayload, _ := json.Marshal(map[string]any{"source": source, "reason": "order_cancelled"})
	for _, pid := range paymentIDs {
		if err := qtx.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{PaymentID: pid, Status: dbgen.PaymentStatusEXPIRED, Payload: eventPayload}); err != nil {
			return fmt.Errorf("insert payment event: %w", err)
		}
	}
	return nil
}

// isAllowedAdminTarget lists the statuses an admin may set with PATCH status.
// EXPIRED is system-only (checkout-expiry job or a provider-reported expiry)
// and terminal, so it is neither a target here nor a source in
// allowedOrderTransitions. PAID is reached through the payment webhook or
// POST /admin/orders/{id}/confirm-payment, which also settle stock.
func isAllowedAdminTarget(status dbgen.OrderStatus) bool {
	switch status {
	case dbgen.OrderStatusPACKED, dbgen.OrderStatusSHIPPED, dbgen.OrderStatusOUTFORDELIVERY, dbgen.OrderStatusDELIVERED, dbgen.OrderStatusCANCELLED:
		return true
	}
	return false
}

// isAllowedTransition mirrors the guard in the UpdateOrderStatusIfAllowed query.
// The SQL remains the race-safe source of truth; this pre-check exists only so a
// rejected transition returns 409 with a clear reason instead of pgx.ErrNoRows.
// Cancellation moves backwards in the fulfilment order, so a monotonic rank
// comparison cannot express it.
func isAllowedTransition(current, target dbgen.OrderStatus) bool {
	allowed, ok := allowedOrderTransitions[current]
	if !ok {
		return false
	}
	for _, candidate := range allowed {
		if candidate == target {
			return true
		}
	}
	return false
}

var allowedOrderTransitions = map[dbgen.OrderStatus][]dbgen.OrderStatus{
	dbgen.OrderStatusPENDINGPAYMENT: {dbgen.OrderStatusPAID, dbgen.OrderStatusCANCELLED},
	dbgen.OrderStatusPAID:           {dbgen.OrderStatusPACKED, dbgen.OrderStatusCANCELLED},
	dbgen.OrderStatusPACKED:         {dbgen.OrderStatusSHIPPED, dbgen.OrderStatusCANCELLED},
	dbgen.OrderStatusSHIPPED:        {dbgen.OrderStatusOUTFORDELIVERY},
	dbgen.OrderStatusOUTFORDELIVERY: {dbgen.OrderStatusDELIVERED},
}

// tenantFromRequest resolves the tenant set by the tenant resolver middleware.
func tenantFromRequest(r *http.Request) (pgtype.UUID, bool) {
	raw, ok := tenant.FromContext(r.Context())
	if !ok {
		return pgtype.UUID{}, false
	}
	id, err := parseUUID(raw)
	if err != nil {
		return pgtype.UUID{}, false
	}
	return id, true
}

func parseUUID(value string) (pgtype.UUID, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, nil
}
