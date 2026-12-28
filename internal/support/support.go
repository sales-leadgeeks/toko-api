// Package support holds the tickets customers open and their conversation with staff.
package support

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/stream"
)

const (
	maxSubject = 200
	maxMessage = 10000
)

// Handler serves the tickets. The routes under /admin check the permission first.
type Handler struct {
	Q    *dbgen.Queries
	Pool *pgxpool.Pool
	// Gate and Tickets serve the event streams (SUPPORT_CHAT_ENABLED).
	Gate    *stream.Gate
	Tickets *stream.Watcher[State]
}

// caller is who asks. A customer sees only their own tickets, staff every ticket
// of the store.
type caller struct {
	tenant, user pgtype.UUID
	staff        bool
}

type ticket struct {
	ID            string     `json:"id"`
	Subject       string     `json:"subject"`
	Status        string     `json:"status"`
	Priority      string     `json:"priority"`
	OrderID       string     `json:"orderId,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	LastMessageAt *time.Time `json:"lastMessageAt"`
	UnreadCount   int64      `json:"unreadCount"`
}

type message struct {
	ID         string    `json:"id"`
	TicketID   string    `json:"ticketId"`
	AuthorID   string    `json:"authorId"`
	AuthorType string    `json:"authorType"`
	Message    string    `json:"message"`
	CreatedAt  time.Time `json:"createdAt"`
}

func newMessage(row dbgen.ListSupportMessagesRow) message {
	m := message{
		ID: row.ID.String(), TicketID: row.TicketID.String(), AuthorID: uuid.UUID(row.AuthorID.Bytes).String(), // zeros: the author's account is deleted
		AuthorType: "agent", Message: row.Body, CreatedAt: row.CreatedAt.Time,
	}
	if row.ByCustomer {
		m.AuthorType = "customer"
	}
	return m
}

func errNotFound() error { return common.ErrNotFound("ticket not found") }

// as reads who calls. The auth and tenant middlewares ran before.
func as(r *http.Request, staff bool) (caller, error) {
	tenant, ok := common.TenantUUID(r)
	if !ok {
		return caller{}, common.ErrMissingTenant()
	}
	user, ok := common.UserUUID(r)
	if !ok {
		return caller{}, common.ErrUnauthorized()
	}
	return caller{tenant: tenant, user: user, staff: staff}, nil
}

// asOnTicket also reads the ticket of the path.
func asOnTicket(r *http.Request, staff bool) (caller, pgtype.UUID, error) {
	who, err := as(r, staff)
	if err != nil {
		return who, pgtype.UUID{}, err
	}
	id, ok := common.ParseUUID(chi.URLParam(r, "ticketId"))
	if !ok {
		return who, id, common.ErrBadRequest("invalid ticket id")
	}
	return who, id, nil
}

// Create handles POST /support/tickets.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	const action = "create ticket"
	who, err := as(r, false)
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	var in struct {
		OrderID string `json:"orderId"`
		Subject string `json:"subject"`
		Message string `json:"message"`
	}
	if err := common.DecodeJSON(r, &in); err != nil {
		common.WriteError(w, r, common.ErrBadRequest("subject and message are required"), action)
		return
	}
	subject, body := strings.TrimSpace(in.Subject), strings.TrimSpace(in.Message)
	switch {
	case subject == "" || body == "":
		err = common.ErrBadRequest("subject and message are required")
	case utf8.RuneCountInString(subject) > maxSubject:
		err = common.ErrValidation("subject", "subject is too long")
	case utf8.RuneCountInString(body) > maxMessage:
		err = common.ErrValidation("message", "message is too long")
	}
	var orderID pgtype.UUID
	if err == nil && in.OrderID != "" {
		orderID, err = h.ownOrder(r.Context(), who, in.OrderID)
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	var id pgtype.UUID
	err = pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		q := h.Q.WithTx(tx)
		id, err = q.CreateSupportTicket(r.Context(), dbgen.CreateSupportTicketParams{TenantID: who.tenant, UserID: who.user, OrderID: orderID, Subject: subject})
		if err != nil {
			return err
		}
		_, err = q.AddSupportMessage(r.Context(), dbgen.AddSupportMessageParams{TicketID: id, AuthorID: who.user, Body: body})
		return err
	})
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": id.String(), "subject": in.Subject, "status": "OPEN"}})
}

// ownOrder finds an order of the caller by its id or its number.
func (h *Handler) ownOrder(ctx context.Context, who caller, raw string) (pgtype.UUID, error) {
	id, _ := common.ParseUUID(raw)
	order, err := h.Q.FindOwnOrder(ctx, dbgen.FindOwnOrderParams{ID: id, Number: common.OrderNumber(raw), UserID: who.user, TenantID: who.tenant})
	if errors.Is(err, pgx.ErrNoRows) {
		err = common.ErrNotFound("order not found")
	}
	return order.ID, err
}

// maxTickets is the longest list for a client that does not ask for pages.
const maxTickets = 1000

// List handles GET /support/tickets, AdminList GET /admin/support/tickets.
func (h *Handler) List(w http.ResponseWriter, r *http.Request)      { h.list(w, r, false) }
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) { h.list(w, r, true) }

func (h *Handler) list(w http.ResponseWriter, r *http.Request, staff bool) {
	who, err := as(r, staff)
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	if err == nil && status != "" && !statuses[status] {
		err = common.ErrValidation("status", "unsupported ticket status")
	}
	page := common.OptionalPage(r)
	limit, offset := page.Bounds()
	if page.All {
		limit = pgtype.Int4{Int32: maxTickets, Valid: true}
	}
	filter := pgtype.Text{String: status, Valid: status != ""}
	var rows []dbgen.ListSupportTicketsRow
	if err == nil {
		rows, err = h.Q.ListSupportTickets(r.Context(), dbgen.ListSupportTicketsParams{
			IsStaff: staff, TenantID: who.tenant, UserID: who.user, Status: filter, LimitValue: limit, OffsetValue: offset,
		})
	}
	body := map[string]any{}
	if err == nil && !page.All {
		var total int64
		total, err = h.Q.CountSupportTickets(r.Context(), dbgen.CountSupportTicketsParams{IsStaff: staff, TenantID: who.tenant, UserID: who.user, Status: filter})
		body["meta"] = page.Meta(total)
	}
	if err != nil {
		common.WriteError(w, r, err, "list tickets")
		return
	}
	items := make([]ticket, 0, len(rows))
	for _, row := range rows {
		item := ticket{
			ID: row.ID.String(), Subject: row.Subject, Status: row.Status, Priority: row.Priority, OrderID: row.OrderID.String(),
			CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time, UnreadCount: row.Unread,
		}
		if row.LastMessageAt.Valid {
			item.LastMessageAt = &row.LastMessageAt.Time
		}
		items = append(items, item)
	}
	body["data"] = items
	common.JSON(w, http.StatusOK, body)
}

// Messages handles GET /support/tickets/{ticketId}/messages, AdminMessages the same
// under /admin.
func (h *Handler) Messages(w http.ResponseWriter, r *http.Request)      { h.messages(w, r, false) }
func (h *Handler) AdminMessages(w http.ResponseWriter, r *http.Request) { h.messages(w, r, true) }

func (h *Handler) messages(w http.ResponseWriter, r *http.Request, staff bool) {
	who, id, err := asOnTicket(r, staff)
	if err == nil {
		err = h.visible(r.Context(), who, id)
	}
	var items []message
	if err == nil {
		items, err = h.messagesAfter(r.Context(), who.tenant, id, pgtype.UUID{})
	}
	if err != nil {
		common.WriteError(w, r, err, "list ticket messages")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) visible(ctx context.Context, who caller, id pgtype.UUID) error {
	_, err := h.Q.GetSupportTicket(ctx, dbgen.GetSupportTicketParams{ID: id, TenantID: who.tenant, IsStaff: who.staff, UserID: who.user})
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound()
	}
	return err
}

func (h *Handler) messagesAfter(ctx context.Context, tenant, id, after pgtype.UUID) ([]message, error) {
	rows, err := h.Q.ListSupportMessages(ctx, dbgen.ListSupportMessagesParams{TicketID: id, TenantID: tenant, After: after})
	if err != nil {
		return nil, err
	}
	items := make([]message, 0, len(rows))
	for _, row := range rows {
		items = append(items, newMessage(row))
	}
	return items, nil
}

// Write handles POST /support/tickets/{ticketId}/messages, AdminWrite the same under
// /admin. The ticket then waits for the other side.
func (h *Handler) Write(w http.ResponseWriter, r *http.Request)      { h.write(w, r, false) }
func (h *Handler) AdminWrite(w http.ResponseWriter, r *http.Request) { h.write(w, r, true) }

func (h *Handler) write(w http.ResponseWriter, r *http.Request, staff bool) {
	const action = "create ticket message"
	who, id, err := asOnTicket(r, staff)
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	var in struct {
		Message string `json:"message"`
	}
	if err := common.DecodeJSON(r, &in); err != nil || strings.TrimSpace(in.Message) == "" {
		common.WriteError(w, r, common.ErrBadRequest("message is required"), action)
		return
	}
	if utf8.RuneCountInString(in.Message) > maxMessage {
		common.WriteError(w, r, common.ErrValidation("message", "message is too long"), action)
		return
	}
	next := "PENDING_AGENT"
	if staff {
		next = "PENDING_CUSTOMER"
	}
	var messageID pgtype.UUID
	err = pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		q := h.Q.WithTx(tx)
		if _, err := q.LockSupportTicket(r.Context(), dbgen.LockSupportTicketParams{ID: id, TenantID: who.tenant, IsStaff: staff, UserID: who.user}); err != nil {
			return err
		}
		var err error
		messageID, err = q.AddSupportMessage(r.Context(), dbgen.AddSupportMessageParams{TicketID: id, AuthorID: who.user, Body: strings.TrimSpace(in.Message)})
		if err != nil {
			return err
		}
		_, err = q.SetSupportTicketStatus(r.Context(), dbgen.SetSupportTicketStatusParams{Status: next, ID: id, TenantID: who.tenant})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = errNotFound()
	}
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": messageID.String(), "ticketId": id.String(), "message": in.Message}})
}

// Read handles POST /support/tickets/{ticketId}/read, AdminRead the same under
// /admin: the caller's side has read every message until now.
func (h *Handler) Read(w http.ResponseWriter, r *http.Request)      { h.read(w, r, false) }
func (h *Handler) AdminRead(w http.ResponseWriter, r *http.Request) { h.read(w, r, true) }

func (h *Handler) read(w http.ResponseWriter, r *http.Request, staff bool) {
	who, id, err := asOnTicket(r, staff)
	if err == nil {
		var n int64
		n, err = h.Q.MarkSupportTicketRead(r.Context(), dbgen.MarkSupportTicketReadParams{IsStaff: staff, ID: id, TenantID: who.tenant, UserID: who.user})
		if err == nil && n == 0 {
			err = errNotFound()
		}
	}
	if err != nil {
		common.WriteError(w, r, err, "mark ticket as read")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var statuses = map[string]bool{"OPEN": true, "PENDING_CUSTOMER": true, "PENDING_AGENT": true, "RESOLVED": true, "CLOSED": true}

// AdminSetStatus handles PATCH /admin/support/tickets/{ticketId}.
func (h *Handler) AdminSetStatus(w http.ResponseWriter, r *http.Request) {
	who, id, err := asOnTicket(r, true)
	var in struct {
		Status string `json:"status"`
	}
	if err == nil && common.DecodeJSON(r, &in) != nil {
		err = common.ErrBadRequest("invalid payload")
	}
	status := strings.ToUpper(strings.TrimSpace(in.Status))
	if err == nil && !statuses[status] {
		err = common.ErrBadRequest("unsupported ticket status")
	}
	if err == nil {
		var n int64
		n, err = h.Q.SetSupportTicketStatus(r.Context(), dbgen.SetSupportTicketStatusParams{Status: status, ID: id, TenantID: who.tenant})
		if err == nil && n == 0 {
			err = errNotFound()
		}
	}
	if err != nil {
		common.WriteError(w, r, err, "update ticket")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id.String(), "status": status}})
}
