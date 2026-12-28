package support

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/stream"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	*testing.T
	d               *fx.DB
	router          http.Handler
	store           pgtype.UUID
	customer, staff web.Caller
}

func newEnv(t *testing.T) *env {
	d := fx.Open(t)
	h := &Handler{
		Q: d.Q, Pool: d.Pool, Gate: &stream.Gate{PerUser: 2, Total: 10},
		Tickets: &stream.Watcher[State]{Load: LoadStates(d.Q), Interval: 10 * time.Millisecond},
	}
	r := chi.NewRouter()
	r.Post("/tickets", h.Create)
	r.Get("/tickets", h.List)
	r.Get("/tickets/{ticketId}/messages", h.Messages)
	r.Post("/tickets/{ticketId}/messages", h.Write)
	r.Get("/tickets/{ticketId}/events", h.Events)
	r.Post("/tickets/{ticketId}/read", h.Read)
	r.Get("/admin/tickets", h.AdminList)
	r.Get("/admin/tickets/{ticketId}/messages", h.AdminMessages)
	r.Post("/admin/tickets/{ticketId}/messages", h.AdminWrite)
	r.Patch("/admin/tickets/{ticketId}", h.AdminSetStatus)
	r.Get("/admin/tickets/{ticketId}/events", h.AdminEvents)
	r.Post("/admin/tickets/{ticketId}/read", h.AdminRead)
	e := &env{T: t, d: d, router: r, store: d.Tenant()}
	e.customer, e.staff = e.person(), e.person()
	return e
}

func (e *env) person() web.Caller {
	id, _ := e.d.User()
	return web.Caller{Tenant: e.store, User: id}
}

func (e *env) do(who web.Caller, method, path, body string) web.Response {
	return web.Do(e, e.router, who, method, path, body)
}

func (e *env) ticket() string {
	return e.do(e.customer, http.MethodPost, "/tickets", `{"subject":"Resi","message":"Kapan dikirim?"}`).Get(e, "data", "id").(string)
}

func (e *env) unread(who web.Caller, path string) float64 {
	return e.do(who, http.MethodGet, path, "").Get(e, "data", 0, "unreadCount").(float64)
}

func TestUnreadCounts(t *testing.T) {
	e := newEnv(t)
	id := e.ticket()
	require.EqualValues(t, 1, e.unread(e.staff, "/admin/tickets"))
	require.EqualValues(t, 0, e.unread(e.customer, "/tickets"))

	e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"Besok"}`)
	e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"Pagi"}`)
	require.EqualValues(t, 0, e.unread(e.staff, "/admin/tickets"), "who answers has read")
	require.EqualValues(t, 2, e.unread(e.customer, "/tickets"))

	other := e.person()
	require.Equal(t, http.StatusNotFound, e.do(other, http.MethodPost, "/tickets/"+id+"/read", "").Status)
	require.EqualValues(t, 2, e.unread(e.customer, "/tickets"))
	require.Equal(t, http.StatusNoContent, e.do(e.customer, http.MethodPost, "/tickets/"+id+"/read", "").Status)
	require.EqualValues(t, 0, e.unread(e.customer, "/tickets"))
	list := e.do(e.customer, http.MethodGet, "/tickets", "")
	require.Equal(t, "PENDING_CUSTOMER", list.Get(t, "data", 0, "status"))
	require.NotNil(t, list.Get(t, "data", 0, "lastMessageAt"))
}

// Staff who leave delete their account. Their answers stay, without an author.
func TestAnAnswerOfADeletedAccount(t *testing.T) {
	e := newEnv(t)
	id := e.ticket()
	e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"Besok"}`)
	_, err := e.d.Pool.Exec(t.Context(), `UPDATE support_messages SET author_id = NULL WHERE ticket_id = $1 AND body = 'Besok'`, id)
	require.NoError(t, err)
	for path, who := range map[string]web.Caller{"/tickets/": e.customer, "/admin/tickets/": e.staff} {
		answer := e.do(who, http.MethodGet, path+id+"/messages", "")
		require.Equal(t, http.StatusOK, answer.Status, path)
		require.Equal(t, "agent", answer.Get(t, "data", 1, "authorType"))
		require.Equal(t, uuid.Nil.String(), answer.Get(t, "data", 1, "authorId"))
	}
	require.EqualValues(t, 1, e.unread(e.customer, "/tickets"))
	require.EqualValues(t, 0, e.unread(e.staff, "/admin/tickets"), "staff have answered")
}

func TestTicketLimits(t *testing.T) {
	e := newEnv(t)
	id := e.ticket()
	long := strings.Repeat("a", maxMessage+1)
	require.Equal(t, http.StatusBadRequest, e.do(e.customer, http.MethodPost, "/tickets", `{"subject":"x","message":"`+long+`"}`).Status)
	require.Equal(t, http.StatusBadRequest, e.do(e.customer, http.MethodPost, "/tickets", `{"subject":"`+long+`","message":"x"}`).Status)
	require.Equal(t, http.StatusBadRequest, e.do(e.customer, http.MethodPost, "/tickets/"+id+"/messages", `{"message":"`+long+`"}`).Status)
	require.Equal(t, http.StatusBadRequest, e.do(e.staff, http.MethodPatch, "/admin/tickets/"+id, `{"status":"GONE"}`).Status)
}

type event struct{ id, name, data string }

// listener is a client of an event stream over a real connection.
type listener struct {
	*testing.T
	events chan event
	close  context.CancelFunc
	status int
}

func (e *env) listen(who web.Caller, path, lastID string) *listener {
	e.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.router.ServeHTTP(w, web.As(r, who))
	}))
	ctx, cancel := context.WithCancel(context.Background())
	l := &listener{T: e.T, events: make(chan event, 100), close: cancel}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	require.NoError(e, err)
	req.Header.Set("Last-Event-ID", lastID)
	res, err := http.DefaultClient.Do(req)
	require.NoError(e, err)
	l.status = res.StatusCode
	e.Cleanup(func() { cancel(); _ = res.Body.Close(); server.Close() })
	go func() {
		defer close(l.events)
		var ev event
		for in := bufio.NewScanner(res.Body); in.Scan(); {
			switch key, value, _ := strings.Cut(in.Text(), ": "); key {
			case "id":
				ev.id = value
			case "event":
				ev.name = value
			case "data":
				ev.data = value
			case "":
				if ev.name != "" {
					l.events <- ev
				}
				ev = event{}
			}
		}
	}()
	return l
}

func (l *listener) next(name string) (event, map[string]any) {
	l.Helper()
	select {
	case ev := <-l.events:
		require.Equal(l, name, ev.name, ev.data)
		var data map[string]any
		require.NoError(l, json.Unmarshal([]byte(ev.data), &data))
		return ev, data
	case <-time.After(3 * time.Second):
		l.Fatalf("no %s", name)
		return event{}, nil
	}
}

func TestEvents(t *testing.T) {
	e := newEnv(t)
	id := e.ticket()
	customer := e.listen(e.customer, "/tickets/"+id+"/events", "")
	staff := e.listen(e.staff, "/admin/tickets/"+id+"/events", "")
	require.Equal(t, http.StatusOK, customer.status)

	e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"Baris 1\nBaris 2"}`)
	for _, l := range []*listener{customer, staff} {
		ev, data := l.next("ticket.message")
		require.Equal(t, ev.id, data["id"])
		require.Equal(t, "Baris 1\nBaris 2", data["message"])
		require.Equal(t, "agent", data["authorType"])
		_, data = l.next("ticket.updated")
		require.Equal(t, "PENDING_CUSTOMER", data["status"])
	}
	e.do(e.customer, http.MethodPost, "/tickets/"+id+"/read", "")
	_, data := staff.next("ticket.read")
	require.Equal(t, "customer", data["readerType"])
	customer.next("ticket.read")

	// While nobody listens, messages wait. The client continues where it stopped.
	customer.close()
	var ids []string
	for i := range 3 {
		ids = append(ids, e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", fmt.Sprintf(`{"message":"%d"}`, i)).Get(t, "data", "id").(string))
	}
	again := e.listen(e.customer, "/tickets/"+id+"/events", ids[0])
	for _, want := range ids[1:] {
		ev, _ := again.next("ticket.message")
		require.Equal(t, want, ev.id)
	}
	require.Empty(t, again.events)

	// A message of another ticket is no place to continue from.
	other := e.person()
	foreign := e.do(other, http.MethodPost, "/tickets", `{"subject":"a","message":"rahasia"}`).Get(t, "data", "id").(string)
	unknown := e.listen(e.customer, "/tickets/"+id+"/events", e.d.Str(`SELECT id::text FROM support_messages WHERE ticket_id = $1`, foreign))
	e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"baru"}`)
	_, data = unknown.next("ticket.message")
	require.Equal(t, "baru", data["message"])

	require.Equal(t, http.StatusNotFound, e.do(e.customer, http.MethodGet, "/tickets/"+foreign+"/events", "").Status)
	require.Equal(t, http.StatusNotFound, e.do(web.Caller{Tenant: e.d.Tenant(), User: e.staff.User}, http.MethodGet, "/admin/tickets/"+id+"/events", "").Status)
	require.Equal(t, http.StatusTooManyRequests, e.do(e.customer, http.MethodGet, "/tickets/"+id+"/events", "").Status, "two are open")
}

// Everybody writes at once. Every listener gets every message once.
func TestEventsMissNothing(t *testing.T) {
	e := newEnv(t)
	id := e.ticket()
	listener := e.listen(e.customer, "/tickets/"+id+"/events", "")
	const writers, each = 8, 10
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				e.do(e.staff, http.MethodPost, "/admin/tickets/"+id+"/messages", `{"message":"x"}`)
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for len(seen) < writers*each {
		select {
		case ev := <-listener.events:
			if ev.name == "ticket.message" {
				require.False(t, seen[ev.id], "sent twice")
				seen[ev.id] = true
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("got %d of %d messages", len(seen), writers*each)
		}
	}
}
