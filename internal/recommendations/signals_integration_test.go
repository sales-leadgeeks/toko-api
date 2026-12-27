package recommendations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/privacy"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/recommendations"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type shop struct {
	*testing.T
	d       *fx.DB
	store   pgtype.UUID
	privacy *privacy.Service
	pairs   *recommendations.Pairs
	http.Handler
	// names maps the product ids of the test to short names.
	names map[string]string
}

func newShop(t *testing.T) *shop {
	d := fx.Open(t)
	s := &shop{T: t, d: d, store: d.Tenant(), privacy: &privacy.Service{Pool: d.Pool, Q: d.Q}, pairs: &recommendations.Pairs{Pool: d.Pool, Q: d.Q}, names: map[string]string{}}
	h := recommendations.NewHandler(recommendations.HandlerConfig{Service: &recommendations.Signals{Q: d.Q, Consent: s.privacy.AllowsAnalytics}})
	views := &recommendations.Views{Q: d.Q, VisitorKey: []byte("test"), Consent: s.privacy.AllowsAnalytics}
	r := chi.NewRouter()
	r.Get("/personalized", h.Personalized)
	r.Get("/trending", h.Trending)
	r.Get("/products/{id}/bought", h.FrequentlyBoughtTogether)
	r.Get("/products/{id}/viewed", h.CustomersAlsoViewed)
	r.Post("/view", views.Record)
	s.Handler = r
	return s
}

func (s *shop) exec(sql string, args ...any) {
	s.Helper()
	_, err := s.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(s, err, sql)
}

// product creates a published product that sold units, in stock unless state says so.
func (s *shop) product(name string, units int, state ...string) pgtype.UUID {
	s.Helper()
	id, _ := s.d.Variant(s.store, 5)
	s.names[fx.UUIDString(id)] = name
	if units > 0 {
		s.exec(`INSERT INTO product_sales(product_id, tenant_id, units_sold) VALUES ($1, $2, $3)`, id, s.store, units)
	}
	for _, st := range state {
		switch st {
		case "sold out":
			s.exec(`UPDATE products SET in_stock = false WHERE id = $1`, id)
		default:
			s.exec(`UPDATE products SET status = $2 WHERE id = $1`, id, st)
		}
	}
	return id
}

func (s *shop) order(status dbgen.OrderStatus, age time.Duration, products ...pgtype.UUID) {
	s.Helper()
	order := s.d.Order(fx.OrderOpts{TenantID: s.store, Status: status, CreatedAt: time.Now().Add(-age)})
	for _, p := range products {
		s.exec(`INSERT INTO order_items(order_id, product_id, title, slug, qty, unit_price, subtotal) VALUES ($1, $2, 'x', 'x', 1, 1, 1)`, order.ID, p)
	}
}

func (s *shop) customer(analytics bool) pgtype.UUID {
	s.Helper()
	user, _ := s.d.User()
	s.track(user, analytics)
	return user
}

func (s *shop) track(user pgtype.UUID, analytics bool) {
	s.Helper()
	choice := privacy.Defaults()
	choice.AnalyticsTracking = analytics
	require.NoError(s, s.privacy.Save(context.Background(), user, choice))
}

// view sends a product view and requires that the answer tells nothing.
func (s *shop) view(who web.Caller, product pgtype.UUID, anonID string) {
	s.Helper()
	res := web.Do(s, s, who, http.MethodPost, "/view", `{"productId":"`+fx.UUIDString(product)+`","anonId":"`+anonID+`"}`)
	require.Equal(s, http.StatusNoContent, res.Status, res.Raw)
	require.Empty(s, res.Raw)
}

func (s *shop) guest() web.Caller { return web.Caller{Tenant: s.store} }

func (s *shop) signedIn(user pgtype.UUID) web.Caller {
	return web.Caller{Tenant: s.store, User: user, Role: rbac.RoleCustomer}
}

func (s *shop) rebuild() recommendations.PairCounts {
	s.Helper()
	counts, err := s.pairs.Rebuild(context.Background())
	require.NoError(s, err)
	return counts
}

// list returns "name:reason" of every product in an answer.
func (s *shop) list(who web.Caller, path string) string {
	s.Helper()
	res := web.Do(s, s, who, http.MethodGet, path, "")
	require.Equal(s, http.StatusOK, res.Status, res.Raw)
	var out []string
	for _, item := range res.Get(s, "data").([]any) {
		product := item.(map[string]any)
		name, known := s.names[product["id"].(string)]
		require.True(s, known, "a product of somebody else: %v", product)
		out = append(out, name+":"+product["reason"].(string))
	}
	return strings.Join(out, " ")
}

func (s *shop) countPairs(table string) int {
	return s.d.Int(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, s.store)
}

func TestSignalsLists(t *testing.T) {
	s := newShop(t)
	page := func(p pgtype.UUID, list string) string { return "/products/" + fx.UUIDString(p) + "/" + list }
	require.Equal(t, "", s.list(s.guest(), "/trending"), "a store without products")

	coffee, filter, kettle := s.product("coffee", 0), s.product("filter", 0), s.product("kettle", 0)
	cup := s.product("cup", 0, "sold out")
	s.product("best", 90)
	s.product("second", 50)
	secret, old := s.product("secret", 999, "draft"), s.product("old", 998, "archived")
	const day = 24 * time.Hour
	s.order(dbgen.OrderStatusPAID, day, coffee, filter, secret, old)
	s.order(dbgen.OrderStatusDELIVERED, 2*day, coffee, filter, cup)
	s.order(dbgen.OrderStatusSHIPPED, 2*day, coffee, cup)
	s.order(dbgen.OrderStatusPACKED, 2*day, coffee, cup)
	for _, visitor := range []string{"a", "b"} {
		for _, p := range []pgtype.UUID{coffee, filter, kettle, secret} {
			s.exec(`INSERT INTO guest_product_views(tenant_id, visitor, product_id) VALUES ($1, $2, $3)`, s.store, visitor, p)
		}
	}
	// The same products in another store say nothing about this one.
	elsewhere := *s
	elsewhere.store = s.d.Tenant()
	foreign, _ := s.d.Variant(elsewhere.store, 5)
	elsewhere.order(dbgen.OrderStatusPAID, day, foreign, coffee)
	s.rebuild()

	bought := s.list(s.guest(), page(coffee, "bought"))
	require.Equal(t, "filter:co_purchase kettle:browsing best:popular second:popular cup:co_purchase", bought)
	require.Equal(t, bought, s.list(s.guest(), "/products/"+s.d.Str(`SELECT slug FROM products WHERE id = $1`, coffee)+"/bought"), "by slug")
	viewed := s.list(s.guest(), page(coffee, "viewed"))
	require.Len(t, strings.Fields(viewed), 5, viewed)
	require.Subset(t, strings.Fields(viewed)[:2], []string{"filter:browsing", "kettle:browsing"})
	require.Equal(t, "cup:co_purchase", strings.Fields(viewed)[4], "not in stock")
	require.Equal(t, "best:popular second:popular", strings.Join(strings.Fields(s.list(s.guest(), page(cup, "viewed")))[2:4], " "))

	require.Equal(t, "best:popular second:popular", s.list(s.guest(), "/trending?limit=2"))
	require.Len(t, strings.Fields(s.list(s.guest(), "/trending")), 6, "every published product, in stock or not")
	for _, unknown := range []pgtype.UUID{secret, old, foreign} {
		require.Equal(t, "", s.list(s.guest(), page(unknown, "bought")), "unpublished, or of another store")
	}

	// A customer who agreed gets a list of their own; without consent it is the popular one.
	agreed, declined := s.customer(true), s.customer(false)
	s.view(s.signedIn(agreed), coffee, "")
	s.view(s.signedIn(declined), coffee, "")
	require.Equal(t, "filter:co_purchase kettle:browsing", s.list(s.signedIn(agreed), "/personalized?limit=2"))
	require.Equal(t, "best:popular second:popular", s.list(s.signedIn(declined), "/personalized?limit=2"))
	require.Equal(t, "best:popular second:popular", s.list(s.guest(), "/personalized?limit=2"))
	full := s.list(s.signedIn(agreed), "/personalized")
	require.Equal(t, "filter:co_purchase kettle:browsing best:popular second:popular coffee:popular cup:co_purchase", full, "a small store still fills the list")
	s.track(agreed, false)
	require.Equal(t, "best:popular second:popular", s.list(s.signedIn(agreed), "/personalized?limit=2"), "at once")
}

func TestPairsAreCountedFromSalesAndViews(t *testing.T) {
	s := newShop(t)
	a, b, c := s.product("a", 0), s.product("b", 0), s.product("c", 0)
	const day = 24 * time.Hour
	count := func(table string, x, y pgtype.UUID) int {
		return s.d.Int(`SELECT COALESCE(max(pair_count), 0) FROM `+table+` WHERE tenant_id = $1 AND product_id_a = LEAST($2::uuid, $3::uuid) AND product_id_b = GREATEST($2::uuid, $3::uuid)`, s.store, x, y)
	}
	s.order(dbgen.OrderStatusPAID, day, a, b, b) // two variants of b
	s.order(dbgen.OrderStatusOUTFORDELIVERY, 179*day, a, b)
	for _, status := range []dbgen.OrderStatus{dbgen.OrderStatusPENDINGPAYMENT, dbgen.OrderStatusCANCELLED, dbgen.OrderStatusEXPIRED} {
		s.order(status, day, a, c)
	}
	s.order(dbgen.OrderStatusDELIVERED, 181*day, a, c)
	large := make([]pgtype.UUID, 0, 51)
	for range 49 {
		large = append(large, a)
	}
	s.order(dbgen.OrderStatusDELIVERED, day, append(large, b, c)...)

	// Views: two guests and one customer looked at a and b, one guest at b and c.
	for _, v := range []string{"g1", "g2"} {
		s.view(s.guest(), a, v)
		s.view(s.guest(), b, v)
	}
	s.view(s.guest(), c, "g2")
	customer := s.customer(true)
	s.view(s.signedIn(customer), a, "")
	s.view(s.signedIn(customer), b, "")

	s.rebuild()
	require.Equal(t, 2, count("order_product_pairs", a, b))
	require.Equal(t, 1, s.countPairs("order_product_pairs"))
	require.Equal(t, 3, count("product_view_pairs", a, b))
	require.Equal(t, 1, s.countPairs("product_view_pairs"), "a pair of one visitor stays private")

	// Running again changes nothing, also when two runs meet each other and new orders.
	written := s.d.Str(`SELECT max(updated_at)::text FROM order_product_pairs WHERE tenant_id = $1`, s.store)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.pairs.Rebuild(context.Background())
			require.NoError(t, err)
		}()
	}
	for range 10 {
		s.order(dbgen.OrderStatusPAID, day, b, c)
	}
	wg.Wait()
	s.rebuild()
	require.Equal(t, 2, count("order_product_pairs", a, b))
	require.Equal(t, 10, count("order_product_pairs", b, c))
	require.Equal(t, written, s.d.Str(`SELECT min(updated_at)::text FROM order_product_pairs WHERE tenant_id = $1`, s.store), "an unchanged row is not written")

	// A customer who withdraws no longer counts, and a pair without orders goes.
	s.track(customer, false)
	s.exec(`UPDATE orders SET created_at = now() - interval '181 days' WHERE tenant_id = $1`, s.store)
	s.exec(`UPDATE guest_product_views SET viewed_at = now() - interval '31 days' WHERE tenant_id = $1 AND product_id = $2 AND visitor = (SELECT min(visitor) FROM guest_product_views WHERE tenant_id = $1)`, s.store, a)
	s.rebuild()
	require.Zero(t, s.countPairs("order_product_pairs"))
	require.Zero(t, s.countPairs("product_view_pairs"))
}

// The job gives way to staff who delete a product at the same moment.
func TestPairsWaitForNobody(t *testing.T) {
	s, ctx := newShop(t), context.Background()
	a, b := s.product("a", 0), s.product("b", 0)
	s.order(dbgen.OrderStatusPAID, time.Hour, a, b)
	tx, err := s.d.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `DELETE FROM products WHERE id = $1`, b)
	require.NoError(t, err)
	started := time.Now()
	require.Equal(t, 1, s.rebuild().Deferred)
	require.Less(t, time.Since(started), 5*time.Second)
	require.NoError(t, tx.Commit(ctx))
	require.Zero(t, s.rebuild().Deferred)
	require.Zero(t, s.countPairs("order_product_pairs"))
}

func TestProductViews(t *testing.T) {
	s := newShop(t)
	coffee, draft := s.product("coffee", 0), s.product("draft", 0, "draft")
	foreign, _ := s.d.Variant(s.d.Tenant(), 1)
	guests := func() int { return s.d.Int(`SELECT count(*) FROM guest_product_views`) }
	customers := func(user pgtype.UUID) int {
		return s.d.Int(`SELECT count(*) FROM user_product_views WHERE user_id = $1`, user)
	}
	before := guests()

	s.view(s.guest(), coffee, "visitor-1")
	s.view(s.guest(), coffee, " visitor-1 ")
	require.Equal(t, before+1, guests())
	require.Zero(t, s.d.Int(`SELECT count(*) FROM guest_product_views WHERE visitor LIKE '%visitor%'`), "only the hash is stored")
	s.view(s.guest(), coffee, "")
	unknown := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	for _, p := range []pgtype.UUID{draft, foreign, unknown} {
		s.view(s.guest(), p, "visitor-1")
	}
	require.Equal(t, before+1, guests())

	// The account decides for a customer, whatever else the request holds.
	agreed, declined := s.customer(true), s.customer(false)
	undecided, _ := s.d.User()
	for _, user := range []pgtype.UUID{agreed, declined, undecided} {
		s.view(s.signedIn(user), coffee, "visitor-2")
		s.view(s.signedIn(user), draft, "")
	}
	require.Equal(t, before+1, guests())
	require.Equal(t, []int{1, 0, 0}, []int{customers(agreed), customers(declined), customers(undecided)})
	expired := httptest.NewRequest(http.MethodPost, "/view", strings.NewReader(`{"productId":"`+fx.UUIDString(coffee)+`","anonId":"visitor-3"}`))
	expired.Header.Set("Authorization", "Bearer expired")
	require.Equal(t, http.StatusNoContent, web.Send(t, s, s.guest(), expired).Status)
	require.Equal(t, before+1, guests(), "nobody knows whose choice counts")

	s.view(s.signedIn(agreed), coffee, "")
	require.Equal(t, 2, s.d.Int(`SELECT view_count FROM user_product_views WHERE user_id = $1`, agreed))
	s.track(agreed, false)
	require.Zero(t, customers(agreed), "withdrawing consent deletes the views")

	for body, code := range map[string]string{`[`: "INVALID_BODY", `{}`: "VALIDATION_ERROR", `{"productId":"kopi"}`: "VALIDATION_ERROR", `{"productId":"` + fx.UUIDString(coffee) + `","anonId":"` + strings.Repeat("x", 129) + `"}`: "VALIDATION_ERROR"} {
		res := web.Do(t, s, s.guest(), http.MethodPost, "/view", body)
		require.Equal(t, http.StatusBadRequest, res.Status, body)
		require.Equal(t, code, res.Code(t), body)
	}
}

// One visitor cannot fill the tables: only the latest views stay.
func TestProductViewsPerVisitorAreBounded(t *testing.T) {
	s := newShop(t)
	user := s.customer(true)
	var last pgtype.UUID
	for range 55 {
		last = s.product("p", 0)
		s.view(s.signedIn(user), last, "")
		s.view(s.guest(), last, "visitor")
	}
	for _, table := range []string{"user_product_views", "guest_product_views"} {
		require.Equal(t, 50, s.d.Int(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, s.store), table)
		require.Equal(t, 1, s.d.Int(`SELECT count(*) FROM `+table+` WHERE tenant_id = $1 AND product_id = $2`, s.store, last), table)
	}
}

// A view that is being stored while the customer withdraws consent, or deletes the
// account, does not survive it.
func TestWithdrawalWinsOverViewsUnderWay(t *testing.T) {
	s, ctx := newShop(t), context.Background()
	products := make([]pgtype.UUID, 20)
	for i := range products {
		products[i] = s.product("p", 0)
	}
	for round := range 10 {
		user := s.customer(true)
		var wg sync.WaitGroup
		for _, p := range products {
			wg.Add(1)
			go func() { defer wg.Done(); s.view(s.signedIn(user), p, "") }()
		}
		if round%2 == 0 {
			s.track(user, false)
		} else {
			require.NoError(t, s.privacy.Delete(ctx, user))
		}
		wg.Wait()
		require.Zero(t, s.d.Int(`SELECT count(*) FROM user_product_views WHERE user_id = $1`, user), "round %d", round)
	}
}

// A guest id is whatever the client sends, so a store keeps only so many views.
func TestSurplusGuestViewsAreDeleted(t *testing.T) {
	s := newShop(t)
	product := s.product("p", 0)
	for age := range 5 {
		s.exec(`INSERT INTO guest_product_views(tenant_id, visitor, product_id, viewed_at) VALUES ($1, $2::int::text, $3, now() - make_interval(hours => $2::int))`, s.store, age, product)
	}
	keep := func(n int32) string {
		_, err := s.d.Q.DeleteSurplusGuestViews(context.Background(), dbgen.DeleteSurplusGuestViewsParams{TenantID: s.store, Keep: n})
		require.NoError(t, err)
		return s.d.Str(`SELECT string_agg(visitor, '' ORDER BY visitor) FROM guest_product_views WHERE tenant_id = $1`, s.store)
	}
	require.Equal(t, "01234", keep(5))
	require.Equal(t, "012", keep(3))
}
