package catalog_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/tenant"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

type termsEnv struct {
	*testing.T
	d      *fx.DB
	svc    *catalog.Service
	tenant pgtype.UUID
	ctx    context.Context
}

func newTermsEnv(t *testing.T) termsEnv {
	d := fx.Open(t)
	svc, err := catalog.NewService(catalog.ServiceConfig{Queries: d.Q, FuzzyRunner: catalog.PoolFuzzyRunner{Pool: d.Pool, StatementTimeout: 10 * time.Second, PassTimeout: 20 * time.Second}})
	require.NoError(t, err)
	e := termsEnv{T: t, d: d, svc: svc, tenant: d.Tenant()}
	e.ctx = tenant.WithTenant(context.Background(), fx.UUIDString(e.tenant))
	return e
}

func (e termsEnv) exec(sql string, args ...any) {
	e.Helper()
	_, err := e.d.Pool.Exec(context.Background(), sql, args...)
	require.NoError(e, err, sql)
}

func (e termsEnv) term(table, name string) string {
	e.Helper()
	return e.d.Str(`INSERT INTO `+table+`(tenant_id, name, slug) VALUES ($1, $2, lower(replace($2, ' ', '-'))) RETURNING id::text`, e.tenant, name)
}

func (e termsEnv) product(title, brand, category string, price int) string {
	e.Helper()
	return e.d.Str(`INSERT INTO products(tenant_id, title, slug, price, brand_id, category_id, in_stock, status, description)
		VALUES ($1, $2, lower(replace($2, ' ', '-')) || '-' || left(gen_random_uuid()::text, 8), $3, NULLIF($4, '')::uuid, NULLIF($5, '')::uuid, true, 'published', 'Nyaman dipakai') RETURNING id::text`,
		e.tenant, title, price, brand, category)
}

// find returns the titles for a query string, in order.
func (e termsEnv) find(query string) ([]string, catalog.ProductListResult) {
	e.Helper()
	values, err := url.ParseQuery(query)
	require.NoError(e, err)
	params, err := e.svc.ParseListParams(values)
	require.NoError(e, err)
	result, err := e.svc.ListProducts(e.ctx, params)
	require.NoError(e, err)
	titles := []string{}
	for _, item := range result.Items {
		titles = append(titles, item.Title)
	}
	require.Len(e, titles, int(result.Total))
	return titles, result
}

func (e termsEnv) titles(query string) []string {
	e.Helper()
	titles, _ := e.find(query)
	return titles
}

func TestSearchByBrandAndCategoryNamesIntegration(t *testing.T) {
	e := newTermsEnv(t)
	brand, parent := e.term("brands", "Adira"), e.term("categories", "Olahraga")
	category := e.term("categories", "Alas Kaki")
	e.exec(`UPDATE categories SET parent_id = $1 WHERE id = $2`, parent, category)
	run := e.product("Lari Cepat", brand, category, 100)
	e.product("Adira Kaos", "", "", 100)

	require.Equal(t, []string{"Adira Kaos", "Lari Cepat"}, e.titles("q=adira"), "the title counts more than the brand")
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=adira+lari"))
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=alas+kaki"))
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=olahraga+lari"))

	e.exec(`UPDATE brands SET name = 'Zenita' WHERE id = $1`, brand)
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=zenita"))
	_, result := e.find("q=adira+lari")
	require.Equal(t, catalog.SearchModeFuzzy, result.SearchMode, "the old name is no longer a term of the product")
	e.exec(`UPDATE categories SET name = 'Outdoor' WHERE id = $1`, parent)
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=outdoor"))
	e.exec(`UPDATE products SET brand_id = NULL WHERE id = $1`, run)
	require.Empty(t, e.titles("q=zenita"))

	// A product saved before the names were part of the text.
	e.exec(`UPDATE products SET brand_id = $2 WHERE id = $1`, run, brand)
	e.exec(`ALTER TABLE products DISABLE TRIGGER trg_products_search_vector_simple`)
	e.exec(`UPDATE products SET search_version = NULL, search_vector_simple = to_tsvector('simple', title) WHERE id = $1`, run)
	e.exec(`ALTER TABLE products ENABLE TRIGGER trg_products_search_vector_simple`)
	require.Empty(t, e.titles("q=zenita"))
	require.NoError(t, catalog.RefreshSearchTerms(e.ctx, e.d.Q))
	require.Equal(t, []string{"Lari Cepat"}, e.titles("q=zenita"))
	require.Zero(t, e.d.Int(`SELECT count(*) FROM products WHERE search_version IS NULL`))
}

func TestSearchFiltersIntegration(t *testing.T) {
	e := newTermsEnv(t)
	adira, bata := e.term("brands", "Adira"), e.term("brands", "Bata")
	shoes, bags := e.term("categories", "Sepatu"), e.term("categories", "Tas")
	a, b := e.product("A", adira, shoes, 100), e.product("B", bata, bags, 100)
	c := e.product("C", "", bags, 100)
	e.exec(`UPDATE products SET compare_at = 150 WHERE id = $1`, a)
	e.exec(`UPDATE products SET compare_at = 100 WHERE id = $1`, b)
	campaign := e.d.Str(`INSERT INTO flash_sale_campaigns(tenant_id, name, slug, status, starts_at, ends_at) VALUES ($1, 'S', 's', 'ACTIVE', now() - interval '1 hour', now() + interval '1 hour') RETURNING id::text`, e.tenant)
	e.exec(`INSERT INTO flash_sale_items(campaign_id, product_id, sale_price, stock_limit) VALUES ($1, $2, 50, 5)`, campaign, c)
	for product, ratings := range map[string][]int{a: {5, 4}, b: {3, 3}} {
		for _, rating := range ratings {
			user, _ := e.d.User()
			e.exec(`INSERT INTO reviews(tenant_id, product_id, user_id, rating) VALUES ($1, $2, $3, $4)`, e.tenant, product, user, rating)
		}
	}

	for query, want := range map[string][]string{
		"category=sepatu,tas":           {"A", "B", "C"},
		"category=sepatu&category=tas":  {"A", "B", "C"},
		"category=tas&brand=adira,bata": {"B"},
		"category=unknown":              {},
		"brand=adira,unknown":           {"A"},
		"minRating=4":                   {"A"},
		"minRating=4.5":                 {"A"},
		"minRating=3":                   {"A", "B"},
		"onSale=true":                   {"A", "C"},
		"onSale=false":                  {"A", "B", "C"},
		"onSale=true&category=tas":      {"C"},
	} {
		require.ElementsMatch(t, want, e.titles(query), query)
	}
	_, result := e.find("onSale=true&include=facets")
	require.Len(t, result.Facets.Categories, 2)
	require.Equal(t, int64(2), result.Facets.InStock.True)
	e.exec(`UPDATE flash_sale_campaigns SET ends_at = now() - interval '1 second' WHERE id = $1`, campaign)
	require.Equal(t, []string{"A"}, e.titles("onSale=true"))

	for _, query := range []string{"minRating=0", "minRating=6", "minRating=NaN", "minRating=x", "onSale=maybe", "brand=" + "a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,s,t,u"} {
		values, _ := url.ParseQuery(query)
		_, err := e.svc.ParseListParams(values)
		require.Error(t, err, query)
	}
}

func TestCorrectedQueryIntegration(t *testing.T) {
	e := newTermsEnv(t)
	e.product("Sepatu Lari Wanita", e.term("brands", "Adira"), "", 100)
	titles, result := e.find("q=Spatu+lari")
	require.Equal(t, []string{"Sepatu Lari Wanita"}, titles)
	require.Equal(t, catalog.SearchModeFuzzy, result.SearchMode)
	require.Equal(t, "sepatu lari", result.CorrectedQuery)
	_, result = e.find("q=sepatu")
	require.Empty(t, result.CorrectedQuery)
}
