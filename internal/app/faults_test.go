package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// faults makes one query of the API fail, before it reaches the database.
type faults struct {
	mu     sync.Mutex
	at     int // which query from now on, 0 for none
	seen   int
	failed string
}

func (f *faults) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at == 0 {
		return ctx
	}
	if f.seen++; f.seen != f.at {
		return ctx
	}
	f.failed = data.SQL
	failing, cancel := context.WithCancel(ctx)
	cancel()
	return failing
}

func (f *faults) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *faults) arm(at int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at, f.seen, f.failed = at, 0, ""
}

// disarm returns the query that failed, if the request came that far.
func (f *faults) disarm() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at = 0
	return f.failed
}

// pool is a pool on the test's database whose queries can be made to fail.
func (f *faults) pool(t *testing.T, db *pgfixture.DB) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(db.URL)
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = f
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// leaks are words that only an internal error text has.
var leaks = regexp.MustCompile(`(?i)context canceled|sqlstate|pgconn|pgx|select |insert |update .* set|no rows`)

// bestEffort are queries a request can do without: it succeeds, and the failure is
// logged. on is a part of the routes this holds for.
var bestEffort = []struct{ query, on, why string }{
	{"InsertAuditLog", "", "the audit entry is logged instead; the action has already happened"},

	// Events are stored with their change and dispatched after the commit. The outbox
	// relay repeats a dispatch that failed.
	{"ListActiveEndpointsForTopicAndTenant", "", "dispatch"},
	{"EnqueueDelivery", "", "dispatch"},
	{"MarkDomainEventDispatched", "", "dispatch"},
	{"GetOrderByID", "/orders/{", "dispatch: the customer's notification"},
	{"CreateNotification", "/orders/{", "dispatch: the customer's notification"},
	{"GetOrderByID", "/checkout", "dispatch, or the payment intent (below)"},
	{"CreateNotification", "/checkout", "dispatch"},
	{"InsertDomainEvent", "/admin/products/", "a webhook about a price or stock change; the change stays"},
	{"InsertDomainEvent", "/admin/inventory/", "as above"},

	// An order without a payment link is answered as such; the customer opens
	// POST /payments/intent, or the order expires.
	{"GetLatestPaymentByOrder", "/checkout", "payment intent"},
	{"begin", "/checkout", "payment intent"},
	{"GetOrderByIDForUpdate", "/checkout", "payment intent"},
	{"CreatePayment", "/checkout", "payment intent"},
	{"InsertPaymentEvent", "/checkout", "payment intent"},
	{"commit", "/checkout", "payment intent"},

	{"ListSupportMessages", "/events", "the stream is open and reads again"},
	{"GetPrivacyPreferences", "/search/events", "without a known consent the search is not counted"},
	{"GetStoreForMail", "/newsletter/", "the mail is signed with a general name"},
	{"SELECT c.id,c.name", "/admin/flash-sales/", "the sale has changed; the answer is shorter"},
	{"AdminGetOrderStatus", "/orders/bulk/", "the answer lists the order as failed"},
	{"AdminUpdateOrderStatusIfAllowed", "/orders/bulk/", "the answer lists the order as failed"},
	{"HasWebhookEndpoint", "/admin/products", "the change is made, and its events are stored in any case"},
	{"IsOrderRefunded", "/orders/bulk/", "the answer lists the order as failed"},
	{"ListReversedOrders", "/orders/bulk/", "the answer lists the order as failed"},
	{"HasOpenRefund", "/orders/bulk/", "the answer lists the order as failed"},
	{"GetUserByEmail", "/auth/register", "the confirmation mail; the customer can ask for another"},
	{"CreateEmailVerification", "/auth/register", "as above"},
	{"GetStoreForMail", "/auth/register", "the mail is signed with a general name"},
	{"SELECT id, kind, idem_key", "/queue/dlq/replay", "the answer lists the task as failed"},
	{"SELECT COUNT(*) FROM queue_dlq", "/queue/stats", "only refreshes a metric"},
}

// repeatable are routes that may leave a part of their change behind when they fail,
// because the same request completes it.
var repeatable = map[string]string{
	"PATCH /api/v1/admin/settings":                      "stored before the settings are read for the answer",
	"POST /api/v1/admin/returns/{returnId}/refund":      "the refund is reserved before the gateway is asked; money moves once",
	"POST /api/v1/admin/webhook-deliveries/{id}/replay": "the delivery is reset first",
	"POST /api/v1/alerts":                               "subscribing twice is one subscription",
	"POST /api/v1/push/subscription":                    "subscribing twice is one subscription",
	"POST /api/v1/search/events":                        "a search is remembered once",
	"PUT /api/v1/admin/experiments/{key}":               "stored before the answer is put together",
	"PUT /api/v1/admin/loyalty/program":                 "stored before the answer is put together",
}

// TestDatabaseFaults fails every query of every request once. The answer has to be a
// general server error, and nothing may have changed: a request happens completely or
// not at all.
func TestDatabaseFaults(t *testing.T) {
	m := newMatrix(newContract(t))
	for i, r := range accessRoutes() {
		if r.fresh || r.file != nil || r.access == signed {
			continue
		}
		t.Run(fmt.Sprintf("%s#%d", r.op, i), func(t *testing.T) { m.in(t, m.tenant).checkFaults(r) })
	}
}

func (m *matrix) checkFaults(r route) {
	m.t.Helper()
	reads := strings.HasPrefix(r.op, "GET ")
	w := m.newWorld()
	defer func() { m.deleteStore(m.tenant) }()
	r.unchecked = true
	for at := 1; ; at++ {
		require.Less(m.t, at, 150, "the request never ends")
		if !reads && at > 1 {
			m.deleteStore(m.tenant)
			w = m.newWorld()
		}
		before := m.snapshot()
		m.faults.arm(at)
		res := m.send(r, w, m.rightful(r))
		query := m.faults.disarm()
		if query == "" {
			assert.Equal(m.t, r.want, res.status, "without a fault: %s", res.raw)
			return
		}
		name := queryName(query)
		assert.NotRegexp(m.t, leaks, string(res.raw), "%s failed", name)
		switch {
		case res.status >= http.StatusInternalServerError:
			var body map[string]any
			assert.NoError(m.t, json.Unmarshal(res.raw, &body), "%s failed: %s", name, res.raw)
			if reads {
				continue
			}
			if repeatable[r.op] != "" {
				assert.Less(m.t, m.send(r, w, m.rightful(r)).status, http.StatusMultipleChoices, "repeated after %s failed", name)
				continue
			}
			for table, rows := range m.snapshot() {
				assert.Equal(m.t, before[table], rows, "%s failed with %d, but rows of %s changed", name, res.status, table)
			}
		case !dispensable(name, r.op):
			assert.Fail(m.t, "a failed query is hidden", "%s failed, the answer is %d: %.200s", name, res.status, res.raw)
		}
	}
}

func dispensable(query, op string) bool {
	for _, b := range bestEffort {
		if strings.HasPrefix(query, b.query) && strings.Contains(op, b.on) {
			return true
		}
	}
	return false
}

func queryName(sql string) string {
	if _, rest, ok := strings.Cut(sql, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, " ")
		return name
	}
	return strings.Join(strings.Fields(fmt.Sprintf("%.90s", sql)), " ")
}
