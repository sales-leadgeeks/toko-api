package order

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/stream"
)

// maxEventStream is how long a stream of order events stays open at most.
const maxEventStream = 15 * time.Minute

// State is what a stream compares to notice news of an order.
type State = dbgen.OrderStatesRow

// LoadStates is the Load of a stream.Watcher over orders.
func LoadStates(q *dbgen.Queries) func(context.Context, []pgtype.UUID) (map[pgtype.UUID]State, error) {
	return func(ctx context.Context, ids []pgtype.UUID) (map[pgtype.UUID]State, error) {
		rows, err := q.OrderStates(ctx, ids)
		states := make(map[pgtype.UUID]State, len(rows))
		for _, row := range rows {
			states[row.ID] = row
		}
		return states, err
	}
}

// EventsHandler serves GET /orders/{orderId}/events (ORDER_EVENTS_ENABLED).
type EventsHandler struct {
	Q      *dbgen.Queries
	Gate   *stream.Gate
	Orders *stream.Watcher[State]
}

// isFinal tells that nothing more is expected of an order.
func isFinal(s State) bool {
	return s.Status == dbgen.OrderStatusDELIVERED || s.Status == dbgen.OrderStatusCANCELLED || s.Status == dbgen.OrderStatusEXPIRED
}

func (h *EventsHandler) Events(w http.ResponseWriter, r *http.Request) {
	const action = "open order events"
	userID, tenantID, ok := caller(w, r)
	if !ok {
		return
	}
	id, ok := common.ParseUUID(chi.URLParam(r, "orderId"))
	if !ok {
		common.WriteError(w, r, common.ErrBadRequest("invalid order id"), action)
		return
	}
	_, err := h.Q.GetOrderByIDForUser(r.Context(), dbgen.GetOrderByIDForUserParams{ID: id, UserID: userID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		err = common.ErrNotFound("order not found")
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	leave, ok := h.Gate.Enter(w, r, "order", userID.String())
	if !ok {
		return
	}
	defer leave()
	states, err := h.Orders.Load(r.Context(), []pgtype.UUID{id})
	now, found := states[id]
	if err == nil && !found {
		err = common.ErrNotFound("order not found")
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	updates, stop := h.Orders.Watch(id, now)
	defer stop()
	out, err := stream.Open(w)
	if err != nil {
		return
	}
	send := func(event string) error {
		return out.Send(strconv.FormatInt(now.ChangedAt.Time.UnixMilli(), 10), event, map[string]any{
			"orderId": id.String(), "status": now.Status, "paymentStatus": nullable(now.PaymentStatus), "updatedAt": now.ChangedAt.Time,
		})
	}
	if send("order.snapshot") != nil || isFinal(now) {
		return
	}
	stream.Follow(r.Context(), out, updates, maxEventStream, func(next State) (bool, error) {
		changed := next.Status != now.Status || next.PaymentStatus != now.PaymentStatus
		now = next
		if !changed {
			return false, nil
		}
		return isFinal(now), send("order.updated")
	})
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
