package admin

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type imageEnv struct {
	*testing.T
	d       *fx.DB
	h       http.Handler
	handler *ImageHandler
	storage *mediafixture.Storage
	staff   web.Caller
	product pgtype.UUID
}

func newImageEnv(t *testing.T) imageEnv {
	d := fx.Open(t)
	storage := &mediafixture.Storage{}
	handler := &ImageHandler{Pool: d.Pool, Q: d.Q, Media: &media.Service{Pool: d.Pool, Q: d.Q, Storage: storage}}
	r := chi.NewRouter()
	r.Get("/products/{id}/images", handler.List)
	r.Post("/products/{id}/images", handler.Create)
	r.Patch("/products/{id}/images/{imageId}", handler.Update)
	r.Delete("/products/{id}/images/{imageId}", handler.Delete)
	tenantID := d.Tenant()
	user, _ := d.User()
	product, _ := d.Variant(tenantID, 1)
	e := imageEnv{T: t, d: d, h: r, handler: handler, storage: storage, product: product,
		staff: web.Caller{Tenant: tenantID, User: user, Role: rbac.RoleCatalog}}
	_, err := d.Pool.Exec(context.Background(), `DELETE FROM media_deletions`) // of earlier tests
	require.NoError(t, err)
	return e
}

func (e imageEnv) path(parts ...string) string {
	return "/products/" + fx.UUIDString(e.product) + "/images" + strings.Join(append([]string{""}, parts...), "/")
}

func (e imageEnv) upload(file []byte, fields map[string]string) web.Response {
	e.Helper()
	return web.Upload(e, e.h, e.staff, e.path(), fields, web.File{Field: "file", Name: "a.jpg", Content: file})
}

func (e imageEnv) add(altText string, position ...int) string {
	e.Helper()
	fields := map[string]string{"altText": altText}
	if len(position) > 0 {
		fields["position"] = fmt.Sprint(position[0])
	}
	res := e.upload(mediafixture.JPEG(1000, 500), fields)
	require.Equal(e, http.StatusCreated, res.Status, res.Raw)
	return res.Get(e, "data", "id").(string)
}

// order is the alt texts in display order.
func (e imageEnv) order() string {
	e.Helper()
	res := web.Do(e, e.h, e.staff, http.MethodGet, e.path(), "")
	require.Equal(e, http.StatusOK, res.Status, res.Raw)
	var texts []string
	for i, image := range res.Get(e, "data").([]any) {
		require.Equal(e, float64(i), image.(map[string]any)["position"])
		texts = append(texts, image.(map[string]any)["altText"].(string))
	}
	return strings.Join(texts, " ")
}

func (e imageEnv) thumbnail() string {
	return e.d.Str(`SELECT COALESCE(thumbnail, '') FROM products WHERE id = $1`, e.product)
}

func TestProductImagesIntegration(t *testing.T) {
	e := newImageEnv(t)
	res := e.upload(mediafixture.JPEG(2000, 1000), map[string]string{"altText": " Tampak samping "})
	require.Equal(t, http.StatusCreated, res.Status, res.Raw)
	require.Equal(t, "Tampak samping", res.Get(t, "data", "altText"))
	require.Equal(t, 1600.0, res.Get(t, "data", "width"))
	require.Equal(t, 160.0, res.Get(t, "data", "variants", "thumb", "height"))
	require.Equal(t, res.Get(t, "data", "url"), res.Get(t, "data", "variants", "large", "url"))
	require.Equal(t, 3, e.storage.Len())
	require.Equal(t, res.Get(t, "data", "variants", "medium", "url"), e.thumbnail(), "the first image is the thumbnail")
	first := res.Get(t, "data", "id").(string)

	b, c := e.add("b"), e.add("c")
	e.add("a", 0)
	require.Equal(t, "a Tampak samping b c", e.order())
	patch := func(id, body string) web.Response {
		return web.Do(t, e.h, e.staff, http.MethodPatch, e.path(id), body)
	}
	moved := patch(c, `{"position":1,"altText":"C"}`)
	require.Equal(t, http.StatusOK, moved.Status, moved.Raw)
	require.Equal(t, 1.0, moved.Get(t, "data", "position"))
	require.Equal(t, "a C Tampak samping b", e.order())
	require.Equal(t, 3.0, patch(c, `{"position":99}`).Get(t, "data", "position"), "past the end is the end")
	require.Equal(t, http.StatusOK, patch(first, `{"position":0}`).Status)
	require.Equal(t, res.Get(t, "data", "variants", "medium", "url"), e.thumbnail())

	require.Equal(t, http.StatusNoContent, web.Do(t, e.h, e.staff, http.MethodDelete, e.path(first), "").Status)
	require.Equal(t, "a b C", e.order())
	require.NotEqual(t, res.Get(t, "data", "variants", "medium", "url"), e.thumbnail())
	require.Equal(t, http.StatusNotFound, patch(first, `{}`).Status)

	// The worker deletes the files, and only those of the deleted image.
	require.Equal(t, 12, e.storage.Len())
	deleted, err := e.handler.Media.DeleteLeftovers(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, deleted)
	require.Equal(t, 9, e.storage.Len())

	other := e.staff
	other.Tenant = e.d.Tenant()
	require.Equal(t, http.StatusNotFound, web.Do(t, e.h, other, http.MethodGet, e.path(), "").Status)
	require.Equal(t, http.StatusNotFound, web.Do(t, e.h, other, http.MethodPatch, e.path(b), `{"altText":"x"}`).Status)
	require.Equal(t, http.StatusNotFound, web.Do(t, e.h, other, http.MethodDelete, e.path(b), "").Status)
	require.Equal(t, http.StatusNotFound, web.Upload(t, e.h, other, e.path(), nil, web.File{Field: "file", Name: "a.jpg", Content: mediafixture.JPEG(9, 9)}).Status)

	_, err = e.d.Pool.Exec(context.Background(), `DELETE FROM products WHERE id = $1`, e.product)
	require.NoError(t, err)
	_, err = e.handler.Media.DeleteLeftovers(context.Background())
	require.NoError(t, err)
	require.Zero(t, e.storage.Len(), "a deleted product leaves no files")
}

func TestProductImageErrorsIntegration(t *testing.T) {
	e := newImageEnv(t)
	for name, tc := range map[string]struct {
		file   []byte
		fields map[string]string
		status int
		code   string
	}{
		"not an image":      {[]byte("<svg/>"), nil, 415, "UNSUPPORTED_MEDIA_TYPE"},
		"too many pixels":   {mediafixture.JPEG(6001, 1), nil, 400, "VALIDATION_ERROR"},
		"too large":         {make([]byte, media.MaxFileBytes+1), nil, 413, "PAYLOAD_TOO_LARGE"},
		"long text":         {mediafixture.JPEG(9, 9), map[string]string{"altText": strings.Repeat("é", 301)}, 400, "VALIDATION_ERROR"},
		"negative position": {mediafixture.JPEG(9, 9), map[string]string{"position": "-1"}, 400, "VALIDATION_ERROR"},
	} {
		res := e.upload(tc.file, tc.fields)
		require.Equal(t, tc.status, res.Status, "%s: %s", name, res.Raw)
		require.Equal(t, tc.code, res.Code(t), name)
	}
	require.Equal(t, http.StatusBadRequest, web.Upload(t, e.h, e.staff, e.path(), nil).Status, "no file")
	require.Equal(t, http.StatusBadRequest, web.Do(t, e.h, e.staff, http.MethodPost, e.path(), `{}`).Status, "not a form")

	e.storage.Fail = true
	res := e.upload(mediafixture.JPEG(9, 9), nil)
	require.Equal(t, http.StatusServiceUnavailable, res.Status)
	require.Equal(t, "STORAGE_UNAVAILABLE", res.Code(t))
	require.Empty(t, e.order())
	require.Equal(t, 3, e.d.Int(`SELECT count(*) FROM media_deletions WHERE delete_after > now()`), "an interrupted upload is cleaned up later")
	e.storage.Fail = false

	e.handler.Media = nil
	require.Equal(t, "STORAGE_UNAVAILABLE", e.upload(mediafixture.JPEG(9, 9), nil).Code(t), "switched off")
}

func TestProductImageLimitIntegration(t *testing.T) {
	e := newImageEnv(t)
	statuses := make([]int, 13)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func() { defer wg.Done(); statuses[i] = e.upload(mediafixture.JPEG(20, 20), nil).Status }()
	}
	wg.Wait()
	created := 0
	for _, status := range statuses {
		if status == http.StatusCreated {
			created++
			continue
		}
		require.Equal(t, http.StatusConflict, status)
	}
	require.Equal(t, maxProductImages, created)
	require.Equal(t, maxProductImages, e.d.Int(`SELECT count(DISTINCT sort_order) FROM product_images WHERE product_id = $1`, e.product))
}

// The product form sends the list of image addresses. Uploaded images in it keep
// their files and texts.
func TestReplacingImagesByAddressKeepsUploadsIntegration(t *testing.T) {
	e := newImageEnv(t)
	e.add("keep")
	e.add("drop")
	kept := e.d.Str(`SELECT url FROM product_images WHERE product_id = $1 AND alt_text = 'keep'`, e.product)
	ctx := tenant.WithTenant(context.Background(), fx.UUIDString(e.staff.Tenant))
	h := &CatalogHandler{Q: e.d.Q}
	payload := productPayload{Images: []string{"https://img.example.test/x.jpg", " " + kept + " ", ""}, fieldsPresent: map[string]bool{"images": true}}
	require.NoError(t, h.writeChildRows(ctx, e.product, payload, false))
	require.Equal(t, " keep", e.order())
	require.Equal(t, 3, e.d.Int(`SELECT count(*) FROM media_deletions`))
	rows, err := e.d.Q.ListImagesByProduct(ctx, e.product)
	require.NoError(t, err)
	external := media.FromRow(rows[0].ID, rows[0].Url, rows[0].AltText, 0, rows[0].Width, rows[0].Height, rows[0].Variants)
	require.Equal(t, media.Image{ID: fx.UUIDString(rows[0].ID), URL: "https://img.example.test/x.jpg", Variants: map[string]media.Variant{}}, external)
}
