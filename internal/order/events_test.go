package order

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/stream"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

var statusOf = regexp.MustCompile(`event: (\S+)\ndata: \{"orderId":"[0-9a-f-]+","paymentStatus":(\S+?),"status":"(\w+)"`)

func TestOrderEvents(t *testing.T) {
	d := fx.Open(t)
	h := &EventsHandler{Q: d.Q, Gate: &stream.Gate{PerUser: 5, Total: 5}, Orders: &stream.Watcher[State]{Load: LoadStates(d.Q), Interval: 10 * time.Millisecond}}
	r := chi.NewRouter()
	r.Get("/orders/{orderId}/events", h.Events)
	store := d.Tenant()
	user, _ := d.User()
	other, _ := d.User()
	buyer := web.Caller{Tenant: store, User: user}
	order := d.Order(fx.OrderOpts{TenantID: store, UserID: user, Status: dbgen.OrderStatusPENDINGPAYMENT, PaymentStatus: dbgen.PaymentStatusPENDING, PaymentExpiresAt: time.Now().Add(time.Hour)})
	path := "/orders/" + order.ID.String() + "/events"

	for _, who := range []web.Caller{{Tenant: store, User: other}, {Tenant: d.Tenant(), User: user}} {
		require.Equal(t, http.StatusNotFound, web.Do(t, r, who, http.MethodGet, path, "").Status)
	}

	exec := func(sql string) {
		_, err := d.Pool.Exec(t.Context(), sql, order.ID)
		require.NoError(t, err)
		time.Sleep(60 * time.Millisecond)
	}
	go func() {
		time.Sleep(60 * time.Millisecond)
		exec(`UPDATE payments SET status = 'PAID', updated_at = now() WHERE order_id = $1`)
		exec(`UPDATE orders SET status = 'PAID', updated_at = now() WHERE id = $1`)
		exec(`UPDATE orders SET notes = 'x', updated_at = now() WHERE id = $1`) // nothing to tell
		exec(`UPDATE orders SET status = 'DELIVERED', updated_at = now() WHERE id = $1`)
	}()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, web.As(httptest.NewRequest(http.MethodGet, path, nil), buyer)) // ends by itself
	var got [][]string
	for _, m := range statusOf.FindAllStringSubmatch(rec.Body.String(), -1) {
		got = append(got, m[1:])
	}
	require.Equal(t, [][]string{
		{"order.snapshot", `"PENDING"`, "PENDING_PAYMENT"},
		{"order.updated", `"PAID"`, "PENDING_PAYMENT"},
		{"order.updated", `"PAID"`, "PAID"},
		{"order.updated", `"PAID"`, "DELIVERED"},
	}, got, rec.Body.String())

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, web.As(httptest.NewRequest(http.MethodGet, path, nil), buyer))
	require.Len(t, statusOf.FindAllString(rec.Body.String(), -1), 1, "a finished order has only its snapshot")
}
