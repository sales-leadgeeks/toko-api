package search_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/privacy"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/search"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	t      *testing.T
	d      *fx.DB
	h      http.Handler
	tenant pgtype.UUID
}

func newEnv(t *testing.T) env {
	d := fx.Open(t)
	consent := (&privacy.Service{Pool: d.Pool, Q: d.Q}).AllowsAnalytics
	h := &search.Handler{Svc: &search.Service{Q: d.Q, VisitorKey: []byte("k"), Consent: consent}}
	r := chi.NewRouter()
	r.Route("/search", func(r chi.Router) {
		h.MountPublic(r, func(next http.Handler) http.Handler { return next })
		h.MountCustomer(r, func(next http.Handler) http.Handler { return next })
	})
	return env{t: t, d: d, h: r, tenant: d.Tenant()}
}

func (e env) exec(sql string, args ...any) {
	e.t.Helper()
	_, err := e.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(e.t, err)
}

func (e env) customer() web.Caller {
	user, _ := e.d.User()
	e.exec(`INSERT INTO tenant_memberships(tenant_id, user_id, role, status) VALUES ($1, $2, 'CUSTOMER', 'ACTIVE') ON CONFLICT DO NOTHING`, e.tenant, user)
	e.exec(`INSERT INTO user_privacy_preferences(user_id, data_processing, analytics_tracking) VALUES ($1, true, true)`, user)
	return web.Caller{Tenant: e.tenant, User: user, Role: rbac.RoleCustomer}
}

func (e env) guest() web.Caller { return web.Caller{Tenant: e.tenant} }

func (e env) do(c web.Caller, method, path, body string) web.Response {
	e.t.Helper()
	return web.Do(e.t, e.h, c, method, path, body)
}

// product adds a published product; category and brand are created by slug.
func (e env) product(title, category, brand string, price int) string {
	e.t.Helper()
	ref := func(table, slug string) *string {
		if slug == "" {
			return nil
		}
		id := e.d.Str(`WITH found AS (SELECT id FROM `+table+` WHERE tenant_id = $1 AND slug = $2),
			made AS (INSERT INTO `+table+`(tenant_id, name, slug) SELECT $1, initcap($2), $2 WHERE NOT EXISTS (SELECT 1 FROM found) RETURNING id)
			SELECT id::text FROM found UNION ALL SELECT id::text FROM made`, e.tenant, slug)
		return &id
	}
	return e.d.Str(`INSERT INTO products(tenant_id, title, slug, price, category_id, brand_id, in_stock) VALUES ($1, $2, $3, $4, $5, $6, true) RETURNING id::text`,
		e.tenant, title, strings.ReplaceAll(strings.ToLower(title), " ", "-")+"-"+fx.RandSuffix(), price, ref("categories", category), ref("brands", brand))
}

func TestSavedSearchLifecycle(t *testing.T) {
	e := newEnv(t)
	c, other := e.customer(), e.customer()
	require.Equal(t, []any{}, e.do(c, http.MethodGet, "/search/saved", "").Body)

	filters := `{"query":"sepatu lari","brands":["adira"],"priceRange":[0,500000],"sortBy":"relevance","attributes":{"color":["red"]}}`
	res := e.do(c, http.MethodPost, "/search/saved", `{"name":" Sepatu ","filters":`+filters+`,"alertEnabled":true}`)
	require.Equal(t, http.StatusCreated, res.Status, res.Raw)
	require.Equal(t, "Sepatu", res.Get(t, "name"))
	require.Equal(t, true, res.Get(t, "alertEnabled"))
	require.Equal(t, []any{"red"}, res.Get(t, "filters", "attributes", "color"), "fields alerts do not use are kept")
	id := res.Get(t, "id").(string)

	list := e.do(c, http.MethodGet, "/search/saved", "")
	require.Len(t, list.Body, 1)
	require.Equal(t, res.Body, list.Get(t, 0))
	require.Equal(t, []any{}, e.do(other, http.MethodGet, "/search/saved", "").Body)

	res = e.do(c, http.MethodPatch, "/search/saved/"+id+"/alert", `{"alertEnabled":false}`)
	require.Equal(t, false, res.Get(t, "alertEnabled"))

	foreign := web.Caller{Tenant: e.d.Tenant(), User: c.User, Role: rbac.RoleCustomer}
	for _, caller := range []web.Caller{other, foreign} {
		require.Equal(t, http.StatusNotFound, e.do(caller, http.MethodPatch, "/search/saved/"+id+"/alert", `{"alertEnabled":true}`).Status)
		require.Equal(t, http.StatusNotFound, e.do(caller, http.MethodDelete, "/search/saved/"+id, "").Status)
	}
	require.Equal(t, http.StatusNoContent, e.do(c, http.MethodDelete, "/search/saved/"+id, "").Status)
	require.Equal(t, http.StatusNotFound, e.do(c, http.MethodDelete, "/search/saved/"+id, "").Status)
}

func TestSavedSearchValidation(t *testing.T) {
	e := newEnv(t)
	c := e.customer()
	for body, code := range map[string]string{
		`{"name":"","filters":{}}`:                                 "VALIDATION_ERROR",
		`{"name":"` + strings.Repeat("a", 101) + `","filters":{}}`: "VALIDATION_ERROR",
		`{"name":"a"}`:                              "VALIDATION_ERROR",
		`{"name":"a","filters":[]}`:                 "VALIDATION_ERROR",
		`{"name":"a","filters":{"brands":"adira"}}`: "VALIDATION_ERROR",
		`{"name":"a","filters":{"x":"` + strings.Repeat("a", 5000) + `"}}`: "VALIDATION_ERROR",
		`{`: "INVALID_BODY",
	} {
		res := e.do(c, http.MethodPost, "/search/saved", body)
		require.Equal(t, http.StatusBadRequest, res.Status, res.Raw)
		require.Equal(t, code, res.Code(t))
	}
	require.Equal(t, http.StatusUnauthorized, e.do(e.guest(), http.MethodPost, "/search/saved", `{"name":"a","filters":{}}`).Status)

	e.exec(`INSERT INTO saved_searches(tenant_id, user_id, name, filters) SELECT $1, $2, 'n', '{}' FROM generate_series(1, 49)`, e.tenant, c.User)
	require.Equal(t, http.StatusCreated, e.do(c, http.MethodPost, "/search/saved", `{"name":"50","filters":{}}`).Status)
	res := e.do(c, http.MethodPost, "/search/saved", `{"name":"51","filters":{}}`)
	require.Equal(t, http.StatusConflict, res.Status)
	require.Equal(t, "LIMIT_REACHED", res.Code(t))
	require.Equal(t, 50.0, res.Get(t, "error", "details", "limit"))
}

func TestPopularQueriesNeedSeveralVisitors(t *testing.T) {
	e := newEnv(t)
	e.product("Sepatu Lari Adira", "sepatu", "adira", 250000)
	record := func(c web.Caller, query string) {
		require.Equal(t, http.StatusNoContent, e.do(c, http.MethodPost, "/search/events", `{"query":"`+query+`"}`).Status)
	}
	a, b := e.customer(), e.customer()
	record(a, "  Sepatu   LARI ")
	record(a, "sepatu lari") // the same visitor again
	record(b, "sepatu lari")
	require.Equal(t, []any{}, e.do(a, http.MethodGet, "/search/trending", "").Body, "two visitors are not enough")
	record(e.guest(), "sepatu lari")
	for range 3 {
		record(e.customer(), "kata tanpa hasil")
	}
	// A customer without consent is not counted, but keeps the own history.
	silent := e.customer()
	e.exec(`UPDATE user_privacy_preferences SET analytics_tracking = false WHERE user_id = $1`, silent.User)
	record(silent, "sepatu lari")
	require.Len(t, e.do(silent, http.MethodGet, "/search/recent", "").Body, 1)
	require.Equal(t, 3, e.d.Int(`SELECT count(*) FROM search_query_visitors WHERE tenant_id = $1 AND query = 'sepatu lari'`, e.tenant))

	want := map[string]any{"type": "query", "value": "sepatu lari", "label": "sepatu lari", "count": 4.0}
	require.Equal(t, []any{want}, e.do(e.guest(), http.MethodGet, "/search/trending", "").Body)
	require.Equal(t, want, e.do(e.guest(), http.MethodGet, "/search/suggestions?q=SEP", "").Get(t, 0))
	require.Equal(t, []any{}, e.do(web.Caller{Tenant: e.d.Tenant()}, http.MethodGet, "/search/trending", "").Body)

	// Recent searches are the customer's own, matching or not.
	record(a, "tas")
	require.Equal(t, "tas", e.do(a, http.MethodGet, "/search/recent", "").Get(t, 0, "value"))
	require.Len(t, e.do(a, http.MethodGet, "/search/recent", "").Body, 2)
	require.Len(t, e.do(a, http.MethodGet, "/search/recent?limit=1", "").Body, 1)
	require.Equal(t, http.StatusNoContent, e.do(a, http.MethodDelete, "/search/recent", "").Status)
	require.Equal(t, []any{}, e.do(a, http.MethodGet, "/search/recent", "").Body)
	require.Len(t, e.do(b, http.MethodGet, "/search/recent", "").Body, 1)
	require.Equal(t, http.StatusUnauthorized, e.do(e.guest(), http.MethodGet, "/search/recent", "").Status)

	// No visitor can be read back from the stored rows.
	require.Equal(t, 0, e.d.Int(`SELECT count(*) FROM search_query_visitors WHERE tenant_id = $1 AND visitor LIKE '%' || $2 || '%'`, e.tenant, fx.UUIDString(a.User)[:8]))
}

// The list adds up a month of searches, so it is not made for every request.
func TestTrendingIsKeptForAWhile(t *testing.T) {
	e := newEnv(t)
	add := func(query string) {
		e.exec(`INSERT INTO search_query_visitors(tenant_id, query, visitor) SELECT $1, $2, 'v' || n FROM generate_series(1, 3) n`, e.tenant, query)
	}
	svc := &search.Service{Q: e.d.Q, TrendingFor: time.Hour}
	list := func(limit int) (out []string) {
		found, err := svc.Trending(t.Context(), e.tenant, limit)
		require.NoError(t, err)
		for _, s := range found {
			out = append(out, s.Value)
		}
		return out
	}
	require.Empty(t, list(5))
	add("kaos")
	require.Equal(t, []string{"kaos"}, list(5), "nothing is not kept")
	add("jaket")
	require.Equal(t, []string{"kaos"}, list(5))
	svc.TrendingFor = time.Nanosecond
	require.Equal(t, []string{"jaket", "kaos"}, list(5))
	svc.TrendingFor = time.Hour
	require.Equal(t, []string{"jaket"}, list(1), "a shorter list of the same")
}

func TestSuggestions(t *testing.T) {
	e := newEnv(t)
	for i := range 4 {
		e.product(fmt.Sprintf("Sepatu Lari %d", i), "sepatu", "sepadan", 1000)
	}
	e.product("Kaos 100% Katun", "kaos", "", 1000)
	hidden := e.product("Sepatu Rahasia", "sepatu", "", 1000)
	e.exec(`UPDATE products SET status = 'draft' WHERE id = $1`, hidden)

	types := func(res web.Response) (out []string) {
		for i := range res.Body.([]any) {
			out = append(out, res.Get(t, i, "type").(string))
		}
		return out
	}
	res := e.do(e.guest(), http.MethodGet, "/search/suggestions?q=sepa", "")
	require.Equal(t, []string{"category", "brand", "product", "product", "product", "product"}, types(res))
	require.Equal(t, map[string]any{"type": "category", "value": "sepatu", "label": "Sepatu", "count": 4.0}, res.Get(t, 0))
	require.NotContains(t, res.Raw, "Rahasia")
	require.Len(t, e.do(e.guest(), http.MethodGet, "/search/suggestions?q=sepa&limit=3", "").Body, 3)
	require.Equal(t, []string{"product"}, types(e.do(e.guest(), http.MethodGet, "/search/suggestions?q=0%25", "")), "wildcards are plain text")
	for _, q := range []string{"", "s", "%25%25", "zzz"} {
		require.Equal(t, []any{}, e.do(e.guest(), http.MethodGet, "/search/suggestions?q="+q, "").Body, q)
	}
	require.Equal(t, []any{}, e.do(web.Caller{Tenant: e.d.Tenant()}, http.MethodGet, "/search/suggestions?q=sepa", "").Body)
}

func TestSavedSearchAlerts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	c := e.customer()
	save := func(filters string, on bool) string {
		return e.do(c, http.MethodPost, "/search/saved", fmt.Sprintf(`{"name":"S","filters":%s,"alertEnabled":%t}`, filters, on)).Get(t, "id").(string)
	}
	e.product("Sepatu Lama", "sepatu", "adira", 100000) // before the alert
	match := save(`{"query":"sepatu","categories":["sepatu","sandal"],"brands":["adira"],"priceRange":[50000,200000],"inStockOnly":true}`, true)
	open := save(`{"priceRange":[0,10000000],"categories":["sepatu","tas"]}`, true) // an alert needs a criterion, and this range is none
	save(`{}`, false)
	cheap := save(`{"priceRange":[0,50000]}`, true)

	alerts := &search.Alerts{Pool: e.d.Pool, Q: e.d.Q, BatchSize: 2}
	run := func(at time.Time) {
		alerts.Now = func() time.Time { return at }
		counts, err := alerts.Run(ctx)
		require.NoError(t, err)
		require.Zero(t, counts.Failed)
	}
	sent := func(id string) int {
		return e.d.Int(`SELECT count(*) FROM notifications WHERE user_id = $1 AND tenant_id = $2 AND type = 'saved_search.match' AND data->>'savedSearchId' = $3`, c.User, e.tenant, id)
	}
	now := time.Now().Add(time.Minute)
	run(now)
	require.Zero(t, sent(match)+sent(open)+sent(cheap), "nothing new yet")

	e.product("Sepatu Baru", "sepatu", "adira", 150000)
	e.product("Sepatu Mahal", "sepatu", "adira", 900000)
	e.product("Tas Baru", "tas", "adira", 150000)
	draft := e.product("Sepatu Draf", "sepatu", "adira", 150000)
	e.exec(`UPDATE products SET status = 'draft', first_published_at = NULL WHERE id = $1`, draft)
	e.exec(`UPDATE products SET first_published_at = $2 WHERE tenant_id = $1 AND status = 'published' AND title <> 'Sepatu Lama'`, e.tenant, now.Add(time.Minute))
	other := e.d.Tenant()
	e.exec(`INSERT INTO products(tenant_id, title, slug, price, in_stock) VALUES ($1, 'Sepatu Toko Lain', 'x', 100000, true)`, other)

	now = now.Add(time.Hour)
	run(now)
	run(now.Add(time.Hour)) // the same day
	require.Equal(t, 1, sent(match))
	require.Equal(t, 1, sent(open))
	require.Zero(t, sent(cheap))
	require.Equal(t, "Sepatu Baru", e.d.Str(`SELECT body FROM notifications WHERE data->>'savedSearchId' = $1`, match))
	require.Equal(t, 3, e.d.Int(`SELECT (data->>'count')::int FROM notifications WHERE data->>'savedSearchId' = $1`, open))

	// A product published during the quiet day is announced the next day.
	e.exec(`UPDATE products SET status = 'published' WHERE id = $1`, draft)
	e.exec(`UPDATE products SET first_published_at = $2 WHERE id = $1`, draft, now.Add(2*time.Hour))
	run(now.Add(3 * time.Hour))
	require.Equal(t, 1, sent(match))
	run(now.Add(25 * time.Hour))
	require.Equal(t, 2, sent(match))
	run(now.Add(50 * time.Hour))
	require.Equal(t, 2, sent(match), "each product is announced once")

	// A customer who left the store is not notified.
	e.exec(`UPDATE tenant_memberships SET status = 'SUSPENDED' WHERE user_id = $1`, c.User)
	late := e.product("Sepatu Akhir", "sepatu", "adira", 100000)
	e.exec(`UPDATE products SET first_published_at = $2 WHERE id = $1`, late, now.Add(60*time.Hour))
	run(now.Add(80 * time.Hour))
	require.Equal(t, 2, sent(match))
}

func TestPruneDeletesOldActivity(t *testing.T) {
	e := newEnv(t)
	c := e.customer()
	e.exec(`INSERT INTO search_query_visitors(tenant_id, query, visitor, searched_at) VALUES ($1, 'lama', 'v', now() - interval '31 days'), ($1, 'baru', 'v', now())`, e.tenant)
	e.exec(`INSERT INTO search_history(tenant_id, user_id, query, searched_at) VALUES ($1, $2, 'lama', now() - interval '181 days'), ($1, $2, 'baru', now())`, e.tenant, c.User)
	_, err := (&search.Alerts{Pool: e.d.Pool, Q: e.d.Q}).Prune(context.Background())
	require.NoError(t, err)
	require.Equal(t, "baru", e.d.Str(`SELECT string_agg(query, ',') FROM search_query_visitors WHERE tenant_id = $1`, e.tenant))
	require.Equal(t, "baru", e.d.Str(`SELECT string_agg(query, ',') FROM search_history WHERE tenant_id = $1`, e.tenant))
}

func TestFirstPublishedAt(t *testing.T) {
	e := newEnv(t)
	at := func(id string) string {
		return e.d.Str(`SELECT COALESCE(first_published_at::text, 'none') FROM products WHERE id = $1`, id)
	}
	id := e.product("Topi", "", "", 1000)
	first := at(id)
	require.NotEqual(t, "none", first)
	e.exec(`UPDATE products SET status = 'archived' WHERE id = $1`, id)
	e.exec(`UPDATE products SET status = 'published' WHERE id = $1`, id)
	require.Equal(t, first, at(id), "publishing again keeps the first time")

	draft := e.d.Str(`INSERT INTO products(tenant_id, title, slug, price, status) VALUES ($1, 'Draf', 'draf', 1, 'draft') RETURNING id::text`, e.tenant)
	require.Equal(t, "none", at(draft))
}
