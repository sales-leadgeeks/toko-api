package admin

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestProductIsSavedAsAWholeIntegration(t *testing.T) {
	d := fx.Open(t)
	h := &CatalogHandler{Q: d.Q, Pool: d.Pool}
	r := chi.NewRouter()
	r.Post("/products", h.CreateProduct)
	r.Patch("/products/{id}", h.UpdateProduct)
	user, _ := d.User()
	staff := web.Caller{Tenant: d.Tenant(), User: user, Role: rbac.RoleCatalog}

	created := web.Do(t, r, staff, http.MethodPost, "/products", `{"title":"Kaos","price":1000,"variants":[{"sku":"K-S","stock":1,"attributes":{"size":"S"}}]}`)
	require.Equal(t, http.StatusCreated, created.Status, created.Raw)
	id := created.Get(t, "data", "id").(string)
	variant := d.Str(`SELECT id::text FROM product_variants WHERE product_id = $1`, id)
	patch := func(body string) web.Response { return web.Do(t, r, staff, http.MethodPatch, "/products/"+id, body) }

	require.Equal(t, http.StatusNoContent, patch(`{"variants":[{"id":"`+variant+`","stock":7}]}`).Status)
	require.JSONEq(t, `{"size":"S"}`, d.Str(`SELECT attributes::text FROM product_variants WHERE id = $1`, variant), "attributes that are not sent stay")
	require.Equal(t, http.StatusNoContent, patch(`{"variants":[{"id":"`+variant+`","attributes":{"size":"M"}}]}`).Status)
	require.JSONEq(t, `{"size":"M"}`, d.Str(`SELECT attributes::text FROM product_variants WHERE id = $1`, variant))
	require.Equal(t, 7, d.Int(`SELECT stock FROM product_variants WHERE id = $1`, variant))

	conflict := patch(`{"title":"Kaos baru","specs":[{"key":"Bahan","value":"Katun"}],"variants":[{"sku":"K-S"}]}`)
	require.Equal(t, http.StatusConflict, conflict.Status, conflict.Raw)
	require.Equal(t, "Kaos", d.Str(`SELECT title FROM products WHERE id = $1`, id), "nothing of a refused change is saved")
	require.Zero(t, d.Int(`SELECT count(*) FROM product_specs WHERE product_id = $1`, id))
	require.Equal(t, http.StatusBadRequest, patch(`{"title":"X","variants":[{"id":"`+id+`","stock":1}]}`).Status, "no variant of this product")
	require.Equal(t, "Kaos", d.Str(`SELECT title FROM products WHERE id = $1`, id))

	refused := web.Do(t, r, staff, http.MethodPost, "/products", `{"title":"Kaos lain","price":1000,"variants":[{"sku":"K-S"}]}`)
	require.Equal(t, http.StatusConflict, refused.Status, refused.Raw)
	require.Equal(t, 1, d.Int(`SELECT count(*) FROM products WHERE tenant_id = $1`, staff.Tenant))
}
