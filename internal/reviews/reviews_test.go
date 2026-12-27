package reviews_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/reviews"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	d      *fx.DB
	h      http.Handler
	tenant pgtype.UUID
	path   string
}

func newEnv(t *testing.T) env {
	d := fx.Open(t)
	h := &reviews.Handler{Svc: &reviews.Service{Q: d.Q, Pool: d.Pool}}
	r := chi.NewRouter()
	r.Get("/products/{id}/reviews", h.List)
	r.Get("/products/{id}/reviews/stats", h.Stats)
	r.Post("/products/{id}/reviews", h.Create)
	r.Delete("/products/{id}/reviews", h.Delete)
	r.Post("/reviews/{id}/vote", h.Vote)
	e := env{d: d, h: r, tenant: d.Tenant()}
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
