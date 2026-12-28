package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/config"
	"github.com/noah-isme/backend-toko/internal/redisclient"
	"github.com/noah-isme/backend-toko/internal/testutil/openapitest"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// TestOpenAPIContract calls the real router on Postgres and Redis and checks
// every answer against openapi.yaml: the status must be documented, a body
// must match its schema, and an undocumented property, content type or body is
// an error. Accepted request bodies are checked the same way.
//
// An endpoint counts as covered once a scenario gets a 2xx or 3xx from it.
// Adding an endpoint therefore means calling it in one of the scenarios
// (contract_scenarios_*_test.go), or listing it in notExercised with a reason.
//
// It needs TEST_DATABASE_URL (migrated) and REDIS_URL, and skips without them.
func TestOpenAPIContract(t *testing.T) {
	c := newContract(t)
	for _, s := range []struct {
		name string
		run  func(*contract)
	}{
		{"operations", (*contract).operations},
		{"accounts", (*contract).accounts},
		{"two-factor", (*contract).twoFactor},
		{"storefront", (*contract).storefront},
		{"engagement", (*contract).engagement},
		{"shopping", (*contract).shopping},
		{"staff catalog", (*contract).staffCatalog},
		{"store", (*contract).store},
		{"experiments", (*contract).experiments},
		{"platform operations", (*contract).platformOperations},
		{"empty store", (*contract).emptyStore},
		{"access", (*contract).access},
	} {
		t.Run(s.name, func(t *testing.T) { s.run(c.with(t)) })
	}
	if t.Failed() {
		t.Log("coverage is checked once every scenario passes")
		return
	}
	t.Run("coverage", func(t *testing.T) { c.with(t).checkCoverage() })
}

// notExercised lists the operations no scenario can complete, and why. An
// entry whose operation is exercised after all fails the test.
var notExercised = map[string]string{
	"POST /api/v1/push/send-test": "a 200 needs a real push service to accept the message; the 401 and 404 answers are checked",
}

// knownMismatches lists operations whose handler, not the document, has to
// change. Their mismatches are logged instead of failing; an entry without a
// mismatch fails the test, so it is removed together with the fix.
var knownMismatches = map[string]string{}

type contract struct {
	t      *testing.T
	spec   *openapitest.Spec
	router chi.Router
	db     *pgfixture.DB
	mail   *mailbox
	faults *faults
	// run makes names and keys of this run unique.
	run string

	tenant                    string
	owner, customer, platform account

	exercised map[string]bool
	mismatch  map[string]string
}

// with returns c reporting to t; the coverage bookkeeping stays shared.
func (c *contract) with(t *testing.T) *contract {
	sub := *c
	sub.t = t
	return &sub
}

type account struct {
	id, email, password, token string
}

// mailbox records transactional mail instead of sending it.
type mailbox struct {
	mu   sync.Mutex
	sent map[string][]string // recipient -> last body
}

func (m *mailbox) Send(to, _, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent[to] = append(m.sent[to], body)
	return nil
}

// take returns the last mail to an address that has text in it, and forgets those.
func (m *mailbox) take(to, text string) (body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent[to] = slices.DeleteFunc(m.sent[to], func(sent string) bool {
		found := strings.Contains(sent, text)
		if found {
			body = sent
		}
		return found
	})
	return body
}

// newContract runs the API with its optional features on. overrides are settings as
// "KEY=value".
func newContract(t *testing.T, overrides ...string) *contract {
	t.Helper()
	db := pgfixture.Open(t) // skips without TEST_DATABASE_URL
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		t.Skip("REDIS_URL not set; skipping the contract test")
	}
	run := pgfixture.RandSuffix()
	bucket := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})) // takes every file
	t.Cleanup(bucket.Close)
	tenant := pgfixture.UUIDString(db.Tenant())
	vapidPrivate, vapidPublic, err := webpush.GenerateVAPIDKeys()
	require.NoError(t, err)
	for k, v := range map[string]string{
		"APP_ENV":                       "development",
		"DATABASE_URL":                  db.URL,
		"JWT_SECRET":                    "contract",
		"PUBLIC_BASE_URL":               "http://localhost:3000",
		"REDIS_CACHE_PREFIX":            "contract-cache-" + run,
		"SEARCH_TRENDING_CACHE_SEC":     "0",
		"QUEUE_REDIS_PREFIX":            "contract-queue-" + run,
		"RATE_LIMIT_REDIS_PREFIX":       "contract-rl-" + run + ":",
		"RATE_LIMIT_GLOBAL_MAX":         "100000",
		"RATE_LIMIT_IP_MAX":             "100000",
		"RATE_LIMIT_USER_MAX":           "100000",
		"RATE_LIMIT_STAFF_MAX":          "100000",
		"RATE_LIMIT_STAFF_ADDRESS_MAX":  "100000",
		"RATE_LIMIT_LOGIN_MAX":          "100000",
		"RATE_LIMIT_REGISTER_MAX":       "100000",
		"RATE_LIMIT_ACCOUNT_MAIL_MAX":   "100000",
		"RATE_LIMIT_NEWSLETTER_MAX":     "100000",
		"NEWSLETTER_DOUBLE_OPT_IN":      "true",
		"API_PUBLIC_BASE_URL":           "https://api.example.test",
		"STAFF_2FA_ENABLED":             "true",
		"ORDER_EVENTS_ENABLED":          "true",
		"SUPPORT_CHAT_ENABLED":          "true",
		"BUNDLES_ENABLED":               "true",
		"QUANTITY_PRICING_ENABLED":      "true",
		"LOYALTY_PROGRAM_ENABLED":       "true",
		"LOYALTY_PROGRAM_STORES":        tenant,
		"REFERRALS_ENABLED":             "true",
		"MEDIA_STORAGE_ENABLED":         "true",
		"MEDIA_S3_ENDPOINT":             bucket.URL,
		"MEDIA_S3_BUCKET":               "media",
		"MEDIA_S3_ACCESS_KEY_ID":        "contract",
		"MEDIA_S3_SECRET_ACCESS_KEY":    "contract",
		"MEDIA_PUBLIC_BASE_URL":         "https://cdn.example.test",
		"TWO_FACTOR_ENCRYPTION_KEY":     base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32)),
		"RATE_LIMIT_PUSH_TEST_MAX":      "100000",
		"RATE_LIMIT_SHIPPING_QUOTE_MAX": "100000",
		"STORE_SIGNUP_ENABLED":          "true",
		"CHECKOUT_MAX_UNPAID_ORDERS":    "0",
		"CHECKOUT_MAX_ORDERS_PER_DAY":   "0",
		"RATE_LIMIT_DATA_EXPORT_MAX":    "100000",
		"SHIPPING_PROVIDER":             "rajaongkir-mock",
		"SHIPPING_WEBHOOK_SECRET":       "contract",
		"PAYMENT_PROVIDER":              "stub",
		"MIDTRANS_SERVER_KEY":           "contract",
		"PAYMENT_BANK_NAME":             "BCA",
		"PAYMENT_BANK_ACCOUNT_NAME":     "Toko",
		"PAYMENT_BANK_ACCOUNT_NUMBER":   "1234567890",
		"PUSH_VAPID_PUBLIC_KEY":         vapidPublic,
		"PUSH_VAPID_PRIVATE_KEY":        vapidPrivate,
		"RECOMMENDATIONS_V2_ENABLED":    "true",
		"EXPERIMENTS_ENABLED":           "true",
	} {
		t.Setenv(k, v)
	}
	for _, override := range overrides {
		k, v, _ := strings.Cut(override, "=")
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	require.NoError(t, err)
	rdb, err := redisclient.New(redisURL, redisclient.NewBreaker())
	require.NoError(t, err)
	require.NoError(t, rdb.Ping(context.Background()).Err())
	t.Cleanup(func() {
		ctx := context.Background()
		iter := rdb.Scan(ctx, 0, "contract-*-"+run+"*", 500).Iterator()
		for iter.Next(ctx) {
			rdb.Del(ctx, iter.Val())
		}
		_ = rdb.Close()
	})

	mail, failing := &mailbox{sent: map[string][]string{}}, &faults{}
	api, err := New(context.Background(), Deps{
		Config: cfg, Logger: zerolog.New(zerolog.NewTestWriter(t)).Level(zerolog.ErrorLevel),
		Pool: failing.pool(t, db), Redis: rdb, Mailer: mail,
		MetricsEnabled: true,
	})
	require.NoError(t, err)

	c := &contract{
		t: t, spec: loadSpec(t), router: api.Router, db: db, mail: mail, faults: failing, run: run,
		tenant:    tenant,
		exercised: map[string]bool{},
		mismatch:  map[string]string{},
	}
	t.Cleanup(c.deleteEverything) // before the fixture deletes the tenant
	c.customer = c.register("customer")
	c.owner = c.register("owner")
	c.exec(`UPDATE tenant_memberships SET role = 'OWNER' WHERE user_id = $1`, c.owner.id)
	c.platform = c.register("platform")
	c.exec(`UPDATE tenant_memberships SET role = 'OWNER' WHERE user_id = $1`, c.platform.id)
	c.exec(`UPDATE users SET roles = '{customer,admin}' WHERE id = $1`, c.platform.id)
	return c
}

// register creates an account through the API and signs it in.
func (c *contract) register(name string) account {
	c.t.Helper()
	a := account{email: name + "-" + c.run + "@example.test", password: "Contract-pass-1"}
	a.id = c.call(request{op: "POST /api/v1/auth/register", want: 201, body: obj{
		"name": "Contract " + name, "email": a.email, "password": a.password,
	}}).str("data.id")
	return c.signIn(a)
}

func (c *contract) signIn(a account) account {
	c.t.Helper()
	a.token = c.call(request{op: "POST /api/v1/auth/login", want: 200, body: obj{
		"email": a.email, "password": a.password,
	}}).str("data.accessToken")
	return a
}

func (c *contract) exec(sql string, args ...any) {
	c.t.Helper()
	_, err := c.db.Pool.Exec(context.Background(), sql, args...)
	require.NoError(c.t, err, sql)
}

// deleteEverything removes what the scenarios created, from this tenant and
// from the tables shared by all tenants.
func (c *contract) deleteEverything() {
	c.deleteStore(c.tenant)
	for _, stmt := range []string{
		`DELETE FROM audit_logs WHERE user_agent = 'contract-' || $1::text`,
		`DELETE FROM queue_dlq WHERE kind = 'contract-' || $1::text`,
		`DELETE FROM loyalty_rewards WHERE name = 'contract-' || $1::text`,
		`DELETE FROM tenants WHERE slug LIKE 'contract-' || $1::text || '%' OR slug LIKE $1::text || '-%'`,
		`DELETE FROM users WHERE email LIKE '%-' || $1::text || '@example.test'`,
	} {
		c.exec(stmt, c.run)
	}
}

// deleteStore removes the rows of one tenant that the fixture does not know.
func (c *contract) deleteStore(tenant string) {
	for _, stmt := range []string{
		`DELETE FROM domain_events WHERE tenant_id = $1`,
		`DELETE FROM product_alert_events WHERE tenant_id = $1`,
		`DELETE FROM product_questions WHERE tenant_id = $1`,
		`DELETE FROM orders WHERE tenant_id = $1`,
		`DELETE FROM vouchers WHERE tenant_id = $1`,
		`DELETE FROM carts WHERE tenant_id = $1`,
		`DELETE FROM flash_sale_campaigns WHERE tenant_id = $1`,
		`DELETE FROM products WHERE tenant_id = $1`,
		`DELETE FROM categories WHERE tenant_id = $1`,
		`DELETE FROM brands WHERE tenant_id = $1`,
		`DELETE FROM webhook_endpoints WHERE tenant_id = $1`,
		`DELETE FROM saved_searches WHERE tenant_id = $1`, // a customer may have 50
		`DELETE FROM feature_flags WHERE tenant_id = $1`,
		`DELETE FROM experiments WHERE tenant_id = $1`,
	} {
		c.exec(stmt, tenant)
	}
}

type obj = map[string]any
type list = []any

// request is one call of a documented operation.
type request struct {
	// op names the operation as documented: "GET /api/v1/orders/{orderId}".
	op string
	// path holds the values of the path parameters, in order.
	path  []string
	query string
	// as signs the request; the zero account is anonymous.
	as   account
	body any // marshalled to JSON
	// raw sends a body that is not JSON.
	raw         []byte
	contentType string
	header      map[string]string
	cookies     []*http.Cookie
	// want is the expected status; 0 accepts every documented one.
	want int
	// unchecked: the answer is not one the document promises, such as a 500.
	unchecked bool
}

type response struct {
	t       *testing.T
	op      string
	request string // path and body
	status  int
	header  http.Header
	raw     []byte
	cookies []*http.Cookie
}

// call sends r, requires its status and checks it against the document.
func (c *contract) call(r request) response {
	c.t.Helper()
	method, path, ok := strings.Cut(r.op, " ")
	require.True(c.t, ok && c.spec.Has(r.op), "%q is not a documented operation", r.op)
	for _, v := range r.path {
		i, j := strings.IndexByte(path, '{'), strings.IndexByte(path, '}')
		require.True(c.t, i >= 0 && j > i, "%s has fewer path parameters than values", r.op)
		path = path[:i] + v + path[j+1:]
	}
	require.NotContains(c.t, path, "{", "%s: missing path values", r.op)
	if r.query != "" {
		path += "?" + r.query
	}

	body, contentType := r.raw, r.contentType
	if r.body != nil {
		var err error
		body, err = json.Marshal(r.body)
		require.NoError(c.t, err)
		contentType = "application/json"
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if method == http.MethodGet && strings.HasSuffix(path, "/events") { // a stream lasts until the client leaves
		ctx, leave := context.WithTimeout(req.Context(), 100*time.Millisecond)
		defer leave()
		req = req.WithContext(ctx)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("X-Tenant-ID", c.tenant)
	req.Header.Set("User-Agent", "contract-"+c.run)
	if r.as.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.as.token)
	} else {
		req.Header.Set("X-CSRF-Token", "contract")
		req.AddCookie(&http.Cookie{Name: "X-CSRF-Token", Value: "contract"})
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	for _, cookie := range r.cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)
	res := rec.Result()
	raw, err := io.ReadAll(res.Body)
	require.NoError(c.t, err)

	require.NotEmpty(c.t, res.Header.Get("X-Request-Id"), "%s has no request id", r.op)
	if err := c.spec.CheckResponse(r.op, res.StatusCode, res.Header, raw); err != nil && !r.unchecked {
		c.report(r.op, fmt.Sprintf("%s %s -> %d: %v\nbody: %s", method, path, res.StatusCode, err, raw))
	}
	if res.StatusCode < 400 {
		if err := c.spec.CheckRequest(r.op, contentType, body); err != nil {
			c.report(r.op, fmt.Sprintf("%s %s: %v\nrequest: %s", method, path, err, body))
		}
		c.exercised[r.op] = true
	}
	if r.want != 0 && res.StatusCode != r.want {
		c.t.Fatalf("%s %s -> %d, want %d: %s", method, path, res.StatusCode, r.want, raw)
	}
	return response{t: c.t, op: r.op, request: path + "\n" + string(body), status: res.StatusCode, header: res.Header, raw: raw, cookies: res.Cookies()}
}

func (c *contract) report(op, msg string) {
	c.t.Helper()
	if reason, ok := knownMismatches[op]; ok {
		c.mismatch[op] = msg
		c.t.Logf("known mismatch (%s): %s", reason, msg)
		return
	}
	c.t.Errorf("contract mismatch: %s", msg)
}

// at returns the value at a dotted path such as "data.items.0.id".
func (r response) at(path string) any {
	r.t.Helper()
	var cur any
	require.NoError(r.t, json.Unmarshal(r.raw, &cur), "%s: %s", r.op, r.raw)
	for _, part := range strings.Split(path, ".") {
		switch v := cur.(type) {
		case map[string]any:
			cur = v[part]
		case []any:
			i, err := strconv.Atoi(part)
			require.NoError(r.t, err)
			require.Less(r.t, i, len(v), "%s: %q is out of range in %s", r.op, path, r.raw)
			cur = v[i]
		default:
			cur = nil
		}
	}
	require.NotNil(r.t, cur, "%s: no %q in %s", r.op, path, r.raw)
	return cur
}

func (r response) str(path string) string {
	r.t.Helper()
	s, ok := r.at(path).(string)
	require.True(r.t, ok, "%s: %q is not a string in %s", r.op, path, r.raw)
	return s
}

// emptyStore reads every collection of a store without any data, where a list
// must still be a list. An empty answer says little about its items, so these
// calls do not count as coverage.
func (c *contract) emptyStore() {
	c.exercised = map[string]bool{}
	c.tenant = pgfixture.UUIDString(c.db.Tenant())
	c.t.Cleanup(func() { c.exec(`DELETE FROM domain_events WHERE tenant_id = $1`, c.tenant) })
	admin := c.register("empty")
	c.exec(`UPDATE tenant_memberships SET role = 'OWNER' WHERE user_id = $1`, admin.id)
	c.exec(`UPDATE users SET roles = '{customer,admin}' WHERE id = $1`, admin.id)
	query := map[string]string{"GET /api/v1/admin/queue/stats": "kind=webhook"}
	for _, op := range c.spec.Operations() {
		if !strings.HasPrefix(op, "GET ") || strings.Contains(op, "{") {
			continue
		}
		want := http.StatusOK
		if strings.HasSuffix(op, "/loyalty/profile") || strings.HasSuffix(op, "/loyalty/referral") || strings.HasSuffix(op, "/admin/loyalty/program") {
			want = 0 // the store may not have a loyalty program
		}
		c.call(request{op: op, query: query[op], as: admin, want: want})
	}
}

// access calls every protected operation without a token, and every staff
// operation as a customer: they must answer 401 and 403, as documented.
func (c *contract) access() {
	for _, op := range c.spec.Operations() {
		if !c.spec.RequiresAuth(op) {
			continue
		}
		path := make([]string, strings.Count(op, "{"))
		for i := range path {
			path[i] = unknownID
		}
		c.call(request{op: op, path: path, want: http.StatusUnauthorized})
		if strings.Contains(op, "/api/v1/admin/") || strings.Contains(op, "/api/v1/analytics/") {
			c.call(request{op: op, path: path, as: c.customer, want: http.StatusForbidden})
		}
	}
}

func (c *contract) checkCoverage() {
	for _, op := range c.spec.Operations() {
		_, listed := notExercised[op]
		switch {
		case c.exercised[op] && listed:
			c.t.Errorf("%s is exercised: remove it from notExercised", op)
		case !c.exercised[op] && !listed:
			c.t.Errorf("%s is not covered: call it in a scenario or list it in notExercised with a reason", op)
		}
	}
	for op, reason := range notExercised {
		if !c.spec.Has(op) || reason == "" {
			c.t.Errorf("notExercised entry %q must name a documented operation and give a reason", op)
		}
	}
	for op := range knownMismatches {
		if _, seen := c.mismatch[op]; !seen {
			c.t.Errorf("%s matches openapi.yaml now: remove it from knownMismatches", op)
		}
	}
}
