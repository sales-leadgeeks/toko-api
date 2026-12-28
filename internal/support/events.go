package support

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/stream"
)

// How long a stream stays open at most. Staff access can be taken away, which the
// next connection notices.
const (
	customerStream = 15 * time.Minute
	staffStream    = 5 * time.Minute
)

// State is what a stream compares to notice news of a ticket.
type State = dbgen.SupportTicketStatesRow

// LoadStates is the Load of a stream.Watcher over tickets.
func LoadStates(q *dbgen.Queries) func(context.Context, []pgtype.UUID) (map[pgtype.UUID]State, error) {
	return func(ctx context.Context, ids []pgtype.UUID) (map[pgtype.UUID]State, error) {
		rows, err := q.SupportTicketStates(ctx, ids)
		states := make(map[pgtype.UUID]State, len(rows))
		for _, row := range rows {
			states[row.ID] = row
		}
		return states, err
	}
}

// Events handles GET /support/tickets/{ticketId}/events, AdminEvents the same under
// /admin.
func (h *Handler) Events(w http.ResponseWriter, r *http.Request)      { h.events(w, r, false) }
func (h *Handler) AdminEvents(w http.ResponseWriter, r *http.Request) { h.events(w, r, true) }

func (h *Handler) events(w http.ResponseWriter, r *http.Request, staff bool) {
	const action = "open ticket events"
	ctx := r.Context()
	who, id, err := asOnTicket(r, staff)
	if err == nil {
		err = h.visible(ctx, who, id)
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	leave, ok := h.Gate.Enter(w, r, "support", who.user.String())
	if !ok {
		return
	}
	defer leave()

	states, err := h.Tickets.Load(ctx, []pgtype.UUID{id})
	now, found := states[id]
	if err == nil && !found {
		err = errNotFound()
	}
	// The stream starts after the newest message, or after the one the client has.
	last := now.LastMessageID
	if raw := r.Header.Get("Last-Event-ID"); raw != "" && err == nil {
		if seen, valid := common.ParseUUID(raw); valid {
			var known bool
			known, err = h.Q.SupportMessageExists(ctx, dbgen.SupportMessageExistsParams{ID: seen, TicketID: id})
			if known {
				last = seen
			}
		}
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	updates, stop := h.Tickets.Watch(id, now)
	defer stop()
	out, err := stream.Open(w)
	if err != nil {
		return
	}

	sendNew := func() error {
		messages, err := h.messagesAfter(ctx, who.tenant, id, last)
		if err != nil {
			return err
		}
		for _, m := range messages {
			if err := out.Send(m.ID, "ticket.message", m); err != nil {
				return err
			}
			last, _ = common.ParseUUID(m.ID)
		}
		return nil
	}
	if sendNew() != nil {
		return
	}
	maxAge := customerStream
	if staff {
		maxAge = staffStream
	}
	stream.Follow(ctx, out, updates, maxAge, func(next State) (bool, error) {
		before := now
		now = next
		if next.LastMessageID != last {
			if err := sendNew(); err != nil {
				return true, err
			}
		}
		if next.Status != before.Status {
			if err := out.Send("", "ticket.updated", map[string]any{"ticketId": id.String(), "status": next.Status, "updatedAt": next.UpdatedAt.Time}); err != nil {
				return true, err
			}
		}
		for reader, at := range map[string][2]pgtype.Timestamptz{
			"customer": {before.CustomerReadAt, next.CustomerReadAt}, "agent": {before.StaffReadAt, next.StaffReadAt},
		} {
			if at[0] != at[1] {
				if err := out.Send("", "ticket.read", map[string]any{"ticketId": id.String(), "readerType": reader, "readAt": at[1].Time}); err != nil {
					return true, err
				}
			}
		}
		return false, nil
	})
}
