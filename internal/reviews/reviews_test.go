package reviews_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/reviews"
	"github.com/noah-isme/backend-toko/internal/testutil/mediafixture"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	d       *fx.DB
	h       http.Handler
	storage *mediafixture.Storage
	svc     *reviews.Service
	tenant  pgtype.UUID
	path    string
}

func newEnv(t *testing.T) env {
	d := fx.Open(t)
	storage := &mediafixture.Storage{}
	h := &reviews.Handler{Svc: &reviews.Service{Q: d.Q, Pool: d.Pool, Media: &media.Service{Pool: d.Pool, Q: d.Q, Storage: storage}}}
	r := chi.NewRouter()
	r.Get("/products/{id}/reviews", h.List)
	r.Get("/products/{id}/reviews/stats", h.Stats)
	r.Post("/products/{id}/reviews", h.Create)
	r.Delete("/products/{id}/reviews", h.Delete)
	r.Post("/reviews/{id}/vote", h.Vote)
	r.Get("/admin/reviews", h.AdminList)
	r.Delete("/admin/reviews/{id}", h.AdminDelete)
	_, err := d.Pool.Exec(context.Background(), `DELETE FROM media_deletions`) // of earlier tests
	require.NoError(t, err)
	e := env{d: d, h: r, storage: storage, svc: h.Svc, tenant: d.Tenant()}
	product, _ := d.Variant(e.tenant, 1)
	e.path = "/products/" + fx.UUIDString(product) + "/reviews"
	return e
}

func (e env) caller() web.Caller {
	user, _ := e.d.User()
	return web.Caller{Tenant: e.tenant, User: user, Role: rbac.RoleCustomer}
}

func (e env) review(t *testing.T, c web.Caller, body string) string {
	t.Helper()
	res := web.Do(t, e.h, c, http.MethodPost, e.path, body)
	require.Equal(t, http.StatusCreated, res.Status, res.Raw)
	return res.Get(t, "id").(string)
}

func vote(id string) string { return "/reviews/" + id + "/vote" }

func TestReviewVotes(t *testing.T) {
	e := newEnv(t)
	author, reader, guest := e.caller(), e.caller(), web.Caller{Tenant: e.tenant}
	id := e.review(t, author, `{"rating":5,"comment":"Bagus sekali"}`)

	for range 2 {
		res := web.Do(t, e.h, reader, http.MethodPost, vote(id), `{"dir":"up"}`)
		require.Equal(t, http.StatusOK, res.Status, res.Raw)
		require.Equal(t, map[string]any{"helpfulCount": 1.0, "myVote": "up"}, res.Body)
	}
	for caller, want := range map[web.Caller]any{reader: "up", author: nil, guest: nil} {
		res := web.Do(t, e.h, caller, http.MethodGet, e.path, "")
		require.Equal(t, 1.0, res.Get(t, 0, "helpful_count"))
		require.Equal(t, want, res.Get(t, 0, "my_vote"))
	}
	for range 2 {
		res := web.Do(t, e.h, reader, http.MethodPost, vote(id), `{"direction":"clear"}`)
		require.Equal(t, map[string]any{"helpfulCount": 0.0, "myVote": nil}, res.Body)
	}

	other := newEnv(t).caller()
	for name, tc := range map[string]struct {
		caller web.Caller
		path   string
		body   string
		status int
		code   string
	}{
		"own review":     {author, vote(id), `{"dir":"up"}`, 403, "OWN_REVIEW"},
		"guest":          {guest, vote(id), `{"dir":"up"}`, 401, "UNAUTHORIZED"},
		"another store":  {other, vote(id), `{"dir":"up"}`, 404, "NOT_FOUND"},
		"unknown review": {reader, vote(fx.UUIDString(e.tenant)), `{"dir":"up"}`, 404, "NOT_FOUND"},
		"malformed id":   {reader, vote("nope"), `{"dir":"up"}`, 404, "NOT_FOUND"},
		"unknown value":  {reader, vote(id), `{"dir":"down"}`, 400, "VALIDATION_ERROR"},
	} {
		res := web.Do(t, e.h, tc.caller, http.MethodPost, tc.path, tc.body)
		require.Equal(t, tc.status, res.Status, "%s: %s", name, res.Raw)
		require.Equal(t, tc.code, res.Code(t), name)
	}
	require.Equal(t, 0, e.d.Int(`SELECT count(*) FROM review_votes WHERE review_id = $1`, id))
}

func TestConcurrentReviewVotesAreAllCounted(t *testing.T) {
	e := newEnv(t)
	id := e.review(t, e.caller(), `{"rating":4}`)
	callers := make([]web.Caller, 12)
	for i := range callers {
		callers[i] = e.caller()
	}
	var wg sync.WaitGroup
	for _, c := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			web.Do(t, e.h, c, http.MethodPost, vote(id), `{"dir":"up"}`)
		}()
	}
	wg.Wait()
	require.Equal(t, len(callers), e.d.Int(`SELECT helpful_count FROM reviews WHERE id = $1`, id))
}

func TestReviewListAndWrites(t *testing.T) {
	e := newEnv(t)
	first, second, voter := e.caller(), e.caller(), e.caller()
	low := e.review(t, first, `{"rating":2}`)
	high := e.review(t, second, `{"rating":5,"comment":"  Mantap  "}`)
	web.Do(t, e.h, voter, http.MethodPost, vote(low), `{"dir":"up"}`)

	list := func(query string) web.Response { return web.Do(t, e.h, voter, http.MethodGet, e.path+query, "") }
	require.Equal(t, high, list("?sort=rating").Get(t, 0, "id"))
	require.Equal(t, low, list("?sort=helpful").Get(t, 0, "id"))
	require.Len(t, list("?limit=1").Body, 1)
	require.Equal(t, []any{}, list("?page=9").Body)
	// The storefront reads comment as text, also when there is none.
	require.Equal(t, "", list("?sort=helpful").Get(t, 0, "comment"))
	require.Equal(t, "Mantap", list("?sort=rating").Get(t, 0, "comment"))

	stats := web.Do(t, e.h, voter, http.MethodGet, e.path+"/stats", "")
	require.Equal(t, 2.0, stats.Get(t, "total_reviews"))
	require.Equal(t, 3.5, stats.Get(t, "average_rating"))

	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{`{"rating":5}`, "REVIEW_EXISTS", 409},
		{`{"rating":0}`, "VALIDATION_ERROR", 400},
		{`{"rating":6}`, "VALIDATION_ERROR", 400},
		{`{"rating":3,"comment":"` + strings.Repeat("a", 2001) + `"}`, "VALIDATION_ERROR", 400},
		{`nope`, "INVALID_BODY", 400},
	} {
		res := web.Do(t, e.h, first, http.MethodPost, e.path, tc.body)
		require.Equal(t, tc.status, res.Status, res.Raw)
		require.Equal(t, tc.code, res.Code(t))
	}

	foreign := newEnv(t).caller()
	require.Equal(t, 404, web.Do(t, e.h, foreign, http.MethodGet, e.path, "").Status)
	require.Equal(t, 404, web.Do(t, e.h, foreign, http.MethodPost, e.path, `{"rating":1}`).Status)
	require.Equal(t, 404, web.Do(t, e.h, foreign, http.MethodDelete, e.path, "").Status)
	require.Equal(t, 204, web.Do(t, e.h, first, http.MethodDelete, e.path, "").Status)
	require.Equal(t, 404, web.Do(t, e.h, first, http.MethodDelete, e.path, "").Status)
	require.Equal(t, 1.0, web.Do(t, e.h, voter, http.MethodGet, e.path+"/stats", "").Get(t, "total_reviews"))
}

func TestReviewPhotos(t *testing.T) {
	e := newEnv(t)
	photo := func(content []byte) web.File { return web.File{Field: "photos", Name: "foto.jpg", Content: content} }
	jpeg := photo(mediafixture.JPEG(600, 400))
	post := func(c web.Caller, rating string, files ...web.File) web.Response {
		return web.Upload(t, e.h, c, e.path, map[string]string{"rating": rating, "comment": " Sesuai foto "}, files...)
	}
	author := e.caller()
	created := post(author, "5", jpeg, jpeg)
	require.Equal(t, http.StatusCreated, created.Status, created.Raw)
	require.Equal(t, "Sesuai foto", created.Get(t, "comment"))
	require.Len(t, created.Get(t, "photos"), 2)
	require.Equal(t, 6, e.storage.Len())
	require.Equal(t, created.Get(t, "photos"), web.Do(t, e.h, web.Caller{Tenant: e.tenant}, http.MethodGet, e.path, "").Get(t, 0, "photos"))
	e.review(t, e.caller(), `{"rating":4,"comment":"Tanpa foto"}`)
	require.Equal(t, []any{}, web.Do(t, e.h, author, http.MethodGet, e.path, "").Get(t, 0, "photos"))

	for name, tc := range map[string]struct {
		rating string
		files  []web.File
		status int
		code   string
	}{
		"six photos":  {"5", []web.File{jpeg, jpeg, jpeg, jpeg, jpeg, jpeg}, 400, "VALIDATION_ERROR"},
		"no rating":   {"", []web.File{jpeg}, 400, "VALIDATION_ERROR"},
		"not a photo": {"5", []web.File{photo([]byte("<html>"))}, 415, "UNSUPPORTED_MEDIA_TYPE"},
		"too large":   {"5", []web.File{photo(make([]byte, media.MaxFileBytes+1))}, 413, "PAYLOAD_TOO_LARGE"},
	} {
		res := post(e.caller(), tc.rating, tc.files...)
		require.Equal(t, tc.status, res.Status, "%s: %s", name, res.Raw)
		require.Equal(t, tc.code, res.Code(t), name)
	}
	require.Equal(t, http.StatusConflict, post(author, "5", jpeg).Status, "one review per customer")
	require.Equal(t, 3, e.d.Int(`SELECT count(*) FROM media_deletions WHERE delete_after > now()`), "the photo of the refused review is cleaned up later")

	require.Equal(t, http.StatusNoContent, web.Do(t, e.h, author, http.MethodDelete, e.path, "").Status)
	require.Equal(t, 6, e.d.Int(`SELECT count(*) FROM media_deletions WHERE delete_after <= now()`))

	e.svc.Media = nil
	require.Equal(t, "STORAGE_UNAVAILABLE", post(e.caller(), "5", jpeg).Code(t))
	require.Equal(t, http.StatusCreated, post(e.caller(), "5").Status, "a form without photos needs no storage")
}
