package platform

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
)

const (
	returnsPerPage    = 20
	maxReturnsPerPage = 100
)

var returnStatuses = []string{"REQUESTED", "APPROVED", "REJECTED", "RECEIVED", "REFUNDED", "CANCELLED"}

// returnFilter selects returns of one store. A zero field does not filter.
type returnFilter struct {
	id, user      pgtype.UUID
	status        pgtype.Text
	limit, offset int // limit 0 means all
}

// returns lists returns with their refund, newest first, and how many match in all.
func (h *Handler) returns(ctx context.Context, tenantID pgtype.UUID, f returnFilter, admin bool) ([]map[string]any, int, error) {
	const where = ` FROM returns r LEFT JOIN refunds f ON f.return_id=r.id AND f.tenant_id=r.tenant_id
		WHERE r.tenant_id=$1 AND ($2::uuid IS NULL OR r.id=$2) AND ($3::uuid IS NULL OR r.user_id=$3) AND ($4::text IS NULL OR r.status=$4)`
	args := []any{tenantID, f.id, f.user, f.status}
	total := 0
	if f.limit > 0 {
		if err := h.Pool.QueryRow(ctx, `SELECT count(*)`+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	rows, err := h.Pool.Query(ctx, `SELECT r.id,r.order_id,r.user_id,r.status,r.reason,r.notes,r.created_at,r.updated_at,`+refundSummaryColumns+where+`
		ORDER BY r.created_at DESC,r.id LIMIT NULLIF($5,0) OFFSET $6`, append(args, f.limit, f.offset)...)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (map[string]any, error) {
		var id, orderID, userID pgtype.UUID
		var status, reason string
		var notes pgtype.Text
		var created, updated time.Time
		var refund refundSummaryRow
		if err := row.Scan(append([]any{&id, &orderID, &userID, &status, &reason, &notes, &created, &updated}, refund.dest()...)...); err != nil {
			return nil, err
		}
		item := map[string]any{
			"id": cart.UUIDString(id), "orderId": cart.UUIDString(orderID), "status": status, "reason": reason,
			"notes": nullableText(notes), "createdAt": created, "updatedAt": updated, "refund": refund.customerView(),
		}
		if admin {
			item["refund"] = refund.adminView()
			if userID.Valid { // else the customer deleted the account
				item["userId"] = cart.UUIDString(userID)
			}
		}
		return item, nil
	})
	if f.limit == 0 {
		total = len(items)
	}
	return items, total, err
}

// ReturnList handles GET /returns.
func (h *Handler) ReturnList(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.identity(w, r)
	if !ok {
		return
	}
	items, _, err := h.returns(r.Context(), tenantID, returnFilter{user: userID}, false)
	if err != nil {
		common.WriteError(w, r, err, "list returns")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": items})
}

// ReturnGet handles GET /returns/{returnId}.
func (h *Handler) ReturnGet(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.identity(w, r)
	if !ok {
		return
	}
	id, err := cart.ToUUID(chi.URLParam(r, "returnId"))
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid return id", nil)
		return
	}
	items, _, err := h.returns(r.Context(), tenantID, returnFilter{id: id, user: userID}, false)
	if err == nil && len(items) == 0 {
		err = common.ErrNotFound("return not found")
	}
	if err != nil {
		common.WriteError(w, r, err, "load return")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": items[0]})
}

// AdminReturnList handles GET /admin/returns. It returns every row unless the
// request asks for a page: older clients send no page.
func (h *Handler) AdminReturnList(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	query, filter, page := r.URL.Query(), returnFilter{}, 1
	if status := strings.ToUpper(strings.TrimSpace(query.Get("status"))); status != "" {
		if !slices.Contains(returnStatuses, status) {
			common.WriteError(w, r, common.ErrValidation("status", "unknown return status"), "list returns")
			return
		}
		filter.status = pgtype.Text{String: status, Valid: true}
	}
	paged := query.Has("page") || query.Has("limit")
	if paged {
		page, filter.limit = common.ParsePagination(r, returnsPerPage)
		filter.limit = min(filter.limit, maxReturnsPerPage)
		page = min(page, 1_000_000)
		filter.offset = (page - 1) * filter.limit
	}
	items, total, err := h.returns(r.Context(), tenantID, filter, true)
	if err != nil {
		common.WriteError(w, r, err, "list returns")
		return
	}
	if !paged {
		filter.limit = max(total, 1)
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"data": items, "pagination": common.Pagination{Page: page, PerPage: filter.limit, TotalItems: total},
	})
}
