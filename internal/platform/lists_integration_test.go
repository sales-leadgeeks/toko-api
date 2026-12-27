package platform_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/platform"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

// Both lists answer in full without page and limit, and with one page and its meta
// otherwise.
func TestAdminListPages(t *testing.T) {
	d := fx.Open(t)
	h := &platform.Handler{Pool: d.Pool}
	store, other := d.Tenant(), d.Tenant()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := d.Pool.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	for i, stock := range []int{0, 3, 50} {
		_, variant := d.Variant(store, stock)
		exec(`UPDATE product_variants SET sku = $2 WHERE id = $1`, variant, []string{"ZERO_1", "FEW-2", "MANY-3"}[i]+fx.RandSuffix())
		d.Variant(other, 1)
	}
	var customers []pgtype.UUID
	for i := range 3 {
		user, _ := d.User()
		customers = append(customers, user)
		exec(`UPDATE users SET created_at = now() - make_interval(days => $2), name = $3 WHERE id = $1`, user, i, []string{"Ani", "Budi 100%", "Citra"}[i])
		for range 2 {
			d.Order(fx.OrderOpts{TenantID: store, UserID: user, Status: dbgen.OrderStatusPAID})
		}
	}
	stranger, _ := d.User()
	d.Order(fx.OrderOpts{TenantID: other, UserID: stranger, Status: dbgen.OrderStatusPAID})

	get := func(list http.HandlerFunc, query string) web.Response {
		t.Helper()
		res := web.Do(t, list, web.Caller{Tenant: store, User: customers[0]}, http.MethodGet, "/list"+query, "")
		require.Equal(t, http.StatusOK, res.Status, res.Raw)
		return res
	}
	rows := func(res web.Response) int { return len(res.Get(t, "data").([]any)) }

	for name, list := range map[string]http.HandlerFunc{"inventory": h.InventoryList, "customers": h.Customers} {
		all := get(list, "")
		require.Equal(t, 3, rows(all), name)
		require.NotContains(t, all.Raw, `"meta"`, name)
		page := get(list, "?page=2&limit=2")
		require.Equal(t, 1, rows(page), name)
		require.Equal(t, map[string]any{"page": 2.0, "limit": 2.0, "total": 3.0}, page.Get(t, "meta"), name)
		require.Equal(t, all.Get(t, "data", 2), page.Get(t, "data", 0), name)
		require.EqualValues(t, 200, get(list, "?limit=9999").Get(t, "meta", "limit"), name)
		require.Zero(t, rows(get(list, "?page=99999999999&limit=200")), name)
	}

	require.Equal(t, 1, rows(get(h.InventoryList, "?stockStatus=low")))
	low := get(h.InventoryList, "?lowStock=true&page=1")
	require.EqualValues(t, 1, low.Get(t, "meta", "total"))
	require.Equal(t, "low", low.Get(t, "data", 0, "stockStatus"))
	require.Equal(t, 1, rows(get(h.InventoryList, "?q=zero_1")), "an underscore is no wildcard")
	require.Equal(t, 0, rows(get(h.InventoryList, "?q=few_2")))

	require.Equal(t, "Ani", get(h.Customers, "").Get(t, "data", 0, "name"), "newest first, once each")
	require.EqualValues(t, 1, get(h.Customers, "?q=100%25&limit=5").Get(t, "meta", "total"))
}
