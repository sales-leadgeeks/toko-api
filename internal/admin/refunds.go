package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// MarkRefundedEvent is the payment_events payload "event" of an admin drain.
const MarkRefundedEvent = "admin.mark_refunded"

// refundTxQueries is what MarkRefunded runs inside its transaction.
type refundTxQueries interface {
	AdminLockPaymentForRefund(ctx context.Context, arg dbgen.AdminLockPaymentForRefundParams) (int64, error)
	AdminMarkPaymentRefunded(ctx context.Context, arg dbgen.AdminMarkPaymentRefundedParams) (dbgen.AdminMarkPaymentRefundedRow, error)
	InsertPaymentEvent(ctx context.Context, arg dbgen.InsertPaymentEventParams) error
	GetOrderStatus(ctx context.Context, id pgtype.UUID) (dbgen.OrderStatus, error)
	GetOpenReturnStatus(ctx context.Context, orderID pgtype.UUID) (string, error)
	ListReversedOrders(ctx context.Context, ids []pgtype.UUID) ([]pgtype.UUID, error)
}

// waitsForReturn tells whether a return decides if this payment pays for goods that were
// sent: the other payment of the order is gone.
func waitsForReturn(ctx context.Context, q refundTxQueries, order pgtype.UUID) (bool, error) {
	status, err := q.GetOrderStatus(ctx, order)
	if err != nil || !sent(status) {
		return false, err
	}
	open, err := q.GetOpenReturnStatus(ctx, order)
	if err != nil || open == "" || open == "RECEIVED" { // the goods are back
		return false, err
	}
	unpaid, err := q.ListReversedOrders(ctx, []pgtype.UUID{order})
	return len(unpaid) > 0, err
}

func sent(status dbgen.OrderStatus) bool {
	return status == dbgen.OrderStatusSHIPPED || status == dbgen.OrderStatusOUTFORDELIVERY || status == dbgen.OrderStatusDELIVERED
}

var _ refundTxQueries = (*dbgen.Queries)(nil)

// refundTxRunner runs fn inside one database transaction and commits when fn
// returns nil. Tests replace it to observe that both writes share the tx.
type refundTxRunner func(ctx context.Context, fn func(q refundTxQueries) error) error

func (h *OrdersHandler) refundTx() refundTxRunner {
	if h.runRefundTx != nil {
		return h.runRefundTx
	}
	if h.Pool == nil {
		return nil
	}
	pool := h.Pool
	return func(ctx context.Context, fn func(q refundTxQueries) error) error {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return fmt.Errorf("begin mark-refunded tx: %w", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := fn(dbgen.New(tx)); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit mark-refunded tx: %w", err)
		}
		return nil
	}
}

type refundNeededPaymentDTO struct {
	ID          string  `json:"id"`
	OrderID     string  `json:"orderId"`
	OrderNumber *string `json:"orderNumber,omitempty"`
	Provider    string  `json:"provider"`
	// Reference is how staff find the payment in the dashboard of the provider.
	Reference   string `json:"reference,omitempty"`
	Amount      int64  `json:"amount"`
	OrderStatus string `json:"orderStatus"`
	PaidAt      string `json:"paidAt"`
	// Reversed: staff must not pay the customer. The provider took the money back, or it
	// pays for goods that were sent, because the other payment of the order was taken back.
	Reversed bool `json:"reversed"`
	// RefundInProgress: a return has to be finished first. Its refund has an unknown outcome,
	// or it decides whether this payment pays for the goods.
	RefundInProgress bool    `json:"refundInProgress"`
	CustomerEmail    *string `json:"customerEmail,omitempty"`
}

// ListRefundNeeded handles GET /api/v1/admin/payments/refund-needed: the
// tenant's captured payments whose money must be returned by hand, because the
// order is outside the paid lineage or was already settled by another payment.
func (h *OrdersHandler) ListRefundNeeded(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	page, limit, offset := parseListQuery(r)
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	total, err := h.Q.AdminCountRefundNeededPayments(ctx, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "count refund-needed payments")
		return
	}
	rows, err := h.Q.AdminListRefundNeededPayments(ctx, dbgen.AdminListRefundNeededPaymentsParams{
		TenantID:    tenantID,
		LimitValue:  int32(limit),
		OffsetValue: int32(offset),
	})
	if err != nil {
		common.WriteError(w, r, err, "list refund-needed payments")
		return
	}
	ids, orders := make([]pgtype.UUID, 0, len(rows)), []pgtype.UUID{}
	for _, row := range rows {
		ids = append(ids, row.ID)
		if sent(row.OrderStatus) {
			orders = append(orders, row.OrderID)
		}
	}
	reversed, err := h.Q.ListReversedPayments(ctx, ids)
	if err != nil {
		common.WriteError(w, r, err, "look for payments that were taken back")
		return
	}
	unpaid, err := h.Q.ListReversedOrders(ctx, orders)
	if err != nil {
		common.WriteError(w, r, err, "look for orders whose payment was taken back")
		return
	}
	items := make([]refundNeededPaymentDTO, 0, len(rows))
	for _, row := range rows {
		// With an open return it is not decided whether the goods come back.
		paysForGoods := slices.Contains(unpaid, row.OrderID) && !row.GoodsBack
		items = append(items, refundNeededPaymentDTO{
			ID:               uuidString(row.ID),
			OrderID:          uuidString(row.OrderID),
			OrderNumber:      nullableString(row.OrderNumber),
			Provider:         row.Provider.String,
			Reference:        row.Reference,
			Amount:           row.Amount,
			OrderStatus:      strings.ToLower(string(row.OrderStatus)),
			PaidAt:           timestamp(row.PaidAt).UTC().Format(timeLayout),
			Reversed:         slices.ContainsFunc(reversed, func(r dbgen.ListReversedPaymentsRow) bool { return r.PaymentID == row.ID }) || paysForGoods && !row.ReturnOpen,
			RefundInProgress: row.RefundOpen || paysForGoods && row.ReturnOpen,
			CustomerEmail:    nullableString(row.Email),
		})
	}
	writePaginated(w, items, page, limit, total)
}

// MarkRefunded handles POST /api/v1/admin/payments/{id}/mark-refunded. It is a
// manual operations action: the refund has been made at the provider by hand,
// and this records it. No provider refund is triggered. The status change and
// its payment_events row are written in one transaction.
func (h *OrdersHandler) MarkRefunded(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin transactions not configured", nil)
		return
	}
	runTx := h.refundTx()
	if runTx == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin transactions not configured", nil)
		return
	}
	id, err := parsePGUUID(chi.URLParam(r, "id"))
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payment id", nil)
		return
	}
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	var row dbgen.AdminMarkPaymentRefundedRow
	var refundedBefore int64
	err = runTx(ctx, func(q refundTxQueries) error {
		var txErr error
		refundedBefore, txErr = q.AdminLockPaymentForRefund(ctx, dbgen.AdminLockPaymentForRefundParams{ID: id, TenantID: tenantID})
		if txErr != nil {
			return txErr
		}
		row, txErr = q.AdminMarkPaymentRefunded(ctx, dbgen.AdminMarkPaymentRefundedParams{ID: id, TenantID: tenantID})
		if txErr != nil {
			return txErr
		}
		if waits, txErr := waitsForReturn(ctx, q, row.OrderID); txErr != nil {
			return txErr
		} else if waits {
			return pgx.ErrNoRows // answered like the refund of a return that is not finished
		}
		payload, _ := json.Marshal(map[string]any{
			"event":   MarkRefundedEvent,
			"orderId": uuidString(row.OrderID),
			"actorId": actorID(r),
		})
		if txErr = q.InsertPaymentEvent(ctx, dbgen.InsertPaymentEventParams{
			PaymentID: row.ID,
			Status:    dbgen.PaymentStatusREFUNDED,
			Payload:   payload,
		}); txErr != nil {
			return fmt.Errorf("insert payment event: %w", txErr)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusConflict, "NOT_REFUNDABLE", "this payment is not in the list of refunds, or a return of the order is open: finish its refund, or mark its goods as received, first", nil)
			return
		}
		common.WriteError(w, r, err, "mark payment refunded")
		return
	}
	if info, ok := ctx.Value(refundAuditKey{}).(*refundAuditInfo); ok && info != nil {
		info.orderID = uuidString(row.OrderID)
		amount := row.RefundedAmount - refundedBefore
		info.amount = &amount
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"id":      uuidString(row.ID),
		"orderId": uuidString(row.OrderID),
		"status":  strings.ToLower(string(row.Status)),
	}})
}

func actorID(r *http.Request) string {
	if userID, ok := common.UserID(r.Context()); ok {
		return userID
	}
	return ""
}

type refundAuditKey struct{}

// refundAuditInfo carries what MarkRefunded learned to the audit middleware,
// which only sees its own request after the handler returns.
type refundAuditInfo struct {
	orderID string
	amount  *int64
}

// RefundAuditCarrier must wrap the audit middleware of the mark-refunded route
// so MarkRefundedAuditMetadata can read what the handler recorded.
func RefundAuditCarrier(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), refundAuditKey{}, &refundAuditInfo{})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// MarkRefundedAuditMetadata is the audit MetadataFunc of the mark-refunded
// route. audit_logs has no tenant_id column, so the metadata is the only
// tenant trace of the action.
func MarkRefundedAuditMetadata(r *http.Request, _ int) map[string]any {
	meta := map[string]any{}
	if tenantID, ok := tenant.FromContext(r.Context()); ok {
		meta["tenantId"] = tenantID
	}
	if info, ok := r.Context().Value(refundAuditKey{}).(*refundAuditInfo); ok && info != nil {
		if info.orderID != "" {
			meta["orderId"] = info.orderID
		}
		if info.amount != nil {
			meta["amount"] = *info.amount
		}
	}
	return meta
}
