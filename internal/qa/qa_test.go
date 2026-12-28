package qa_test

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

	"github.com/noah-isme/backend-toko/internal/qa"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	d       *fx.DB
	h       http.Handler
	tenant  pgtype.UUID
	product string
	asker   web.Caller
	staff   web.Caller
	guest   web.Caller
}

func newEnv(t *testing.T) env {
	d := fx.Open(t)
	h := &qa.Handler{Svc: &qa.Service{Q: d.Q, Pool: d.Pool}}
	r := chi.NewRouter()
	r.Get("/products/{id}/questions", h.List)
	r.Post("/products/{id}/questions", h.Create)
	r.Post("/products/{id}/questions/{questionId}/answer", rbac.RequireAny(h.Answer, rbac.PermSupportWrite, rbac.PermCatalogWrite))
	r.Post("/products/{id}/questions/{questionId}/vote", h.Vote)
	e := env{d: d, h: r, tenant: d.Tenant()}
	product, _ := d.Variant(e.tenant, 1)
	e.product = fx.UUIDString(product)
	e.asker, e.staff = e.caller(rbac.RoleCustomer), e.caller(rbac.RoleSupport)
	e.guest = web.Caller{Tenant: e.tenant}
	return e
}

func (e env) caller(role rbac.Role) web.Caller {
	user, _ := e.d.User()
	return web.Caller{Tenant: e.tenant, User: user, Role: role}
}

func (e env) path(parts ...string) string {
	return "/products/" + e.product + "/questions" + strings.Join(parts, "")
}

func (e env) ask(t *testing.T, text string) string {
	t.Helper()
	res := web.Do(t, e.h, e.asker, http.MethodPost, e.path(), `{"question":"`+text+`"}`)
	require.Equal(t, http.StatusCreated, res.Status, res.Raw)
	require.Equal(t, "pending", res.Get(t, "status"))
	return res.Get(t, "id").(string)
}

func TestQuestionLifecycle(t *testing.T) {
	e := newEnv(t)
	id := e.ask(t, "Apakah garansinya resmi?")

	res := web.Do(t, e.h, e.asker, http.MethodPost, e.path("/", id, "/vote"), `{"direction":"up"}`)
	require.Equal(t, map[string]any{"helpfulCount": 1.0, "myVote": "up"}, res.Body)
	res = web.Do(t, e.h, e.staff, http.MethodPost, e.path("/", id, "/vote"), `{"dir":"up"}`)
	require.Equal(t, 2.0, res.Get(t, "helpfulCount"))
	res = web.Do(t, e.h, e.staff, http.MethodPost, e.path("/", id, "/vote"), `{"dir":"up"}`)
	require.Equal(t, 2.0, res.Get(t, "helpfulCount"), "a repeated vote counts once")

	res = web.Do(t, e.h, e.staff, http.MethodPost, e.path("/", id, "/answer"), `{"answer":"Ya, garansi resmi 1 tahun."}`)
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	require.Equal(t, "answered", res.Get(t, "status"))
	require.Equal(t, fx.UUIDString(e.staff.User), res.Get(t, "answered_by"))

	for caller, vote := range map[web.Caller]any{e.asker: "up", e.guest: nil} {
		res = web.Do(t, e.h, caller, http.MethodGet, e.path(), "")
		require.Equal(t, http.StatusOK, res.Status, res.Raw)
		require.Equal(t, 2.0, res.Get(t, "data", 0, "helpful_count"))
		require.Equal(t, vote, res.Get(t, "data", 0, "my_vote"))
		require.Equal(t, map[string]any{"page": 1.0, "limit": 10.0, "total": 1.0, "total_pages": 1.0}, res.Get(t, "meta"))
	}

	res = web.Do(t, e.h, e.asker, http.MethodPost, e.path("/", id, "/vote"), `{"direction":"clear"}`)
	require.Equal(t, map[string]any{"helpfulCount": 1.0, "myVote": nil}, res.Body)
}

func TestQuestionListPagesAndSorts(t *testing.T) {
	e := newEnv(t)
	empty := web.Do(t, e.h, e.guest, http.MethodGet, e.path(), "")
	require.Equal(t, []any{}, empty.Get(t, "data"))
	require.Equal(t, 0.0, empty.Get(t, "meta", "total"))

	ids := []string{e.ask(t, "pertanyaan pertama"), e.ask(t, "pertanyaan kedua"), e.ask(t, "pertanyaan ketiga")}
	for i, id := range ids { // distinct, increasing times
		_, err := e.d.Pool.Exec(context.Background(), `UPDATE product_questions SET created_at = now() - make_interval(mins => $2) WHERE id = $1`, id, 10-i)
		require.NoError(t, err)
	}
	web.Do(t, e.h, e.staff, http.MethodPost, e.path("/", ids[2], "/answer"), `{"answer":"jawaban staf toko"}`)
	web.Do(t, e.h, e.staff, http.MethodPost, e.path("/", ids[0], "/vote"), `{"direction":"up"}`)
	order := func(query string) []string {
		res := web.Do(t, e.h, e.guest, http.MethodGet, e.path(query), "")
		var out []string
		for i := range res.Get(t, "data").([]any) {
			out = append(out, res.Get(t, "data", i, "id").(string))
		}
		return out
	}
	require.Equal(t, []string{ids[2], ids[1], ids[0]}, order(""))
	require.Equal(t, []string{ids[0], ids[2], ids[1]}, order("?sort=popular"))
	require.Equal(t, []string{ids[1], ids[0], ids[2]}, order("?sort=unanswered"))
	require.Equal(t, []string{ids[0]}, order("?page=2&limit=2"))
	require.Equal(t, 2.0, web.Do(t, e.h, e.guest, http.MethodGet, e.path("?limit=2"), "").Get(t, "meta", "total_pages"))
}

// Every way to reach a question from outside its store or product.
func TestQuestionScope(t *testing.T) {
	e := newEnv(t)
	id := e.ask(t, "Apakah garansinya resmi?")
	sibling, _ := e.d.Variant(e.tenant, 1)
	other := newEnv(t)
	foreign := other.staff

	for name, tc := range map[string]struct {
		caller web.Caller
		path   string
	}{
		"another store, its own product":  {foreign, "/products/" + other.product + "/questions/" + id},
		"another store, this product":     {foreign, e.path("/", id)},
		"this store, another product":     {e.staff, "/products/" + fx.UUIDString(sibling) + "/questions/" + id},
		"this store, unknown question":    {e.staff, e.path("/", e.product)},
		"this store, malformed question":  {e.staff, e.path("/nope")},
		"this store, unknown product ref": {e.staff, "/products/no-such-slug/questions/" + id},
	} {
		for action, body := range map[string]string{"/vote": `{"direction":"up"}`, "/answer": `{"answer":"jawaban dari luar"}`} {
			res := web.Do(t, e.h, tc.caller, http.MethodPost, tc.path+action, body)
			require.Equal(t, http.StatusNotFound, res.Status, "%s %s: %s", name, action, res.Raw)
			require.Equal(t, "NOT_FOUND", res.Code(t))
		}
	}
	res := web.Do(t, e.h, foreign, http.MethodGet, e.path(), "")
	require.Equal(t, http.StatusNotFound, res.Status)
	require.Equal(t, 0, e.d.Int(`SELECT count(*) FROM question_votes WHERE question_id = $1`, id))
	require.Equal(t, 1, e.d.Int(`SELECT count(*) FROM product_questions WHERE id = $1 AND answer IS NULL`, id))
}

func TestOnlyStaffAnswers(t *testing.T) {
	e := newEnv(t)
	id := e.ask(t, "Apakah garansinya resmi?")
	for role, want := range map[rbac.Role]int{
		rbac.RoleCustomer: 403, rbac.RoleAnalyst: 403, rbac.RoleFulfillment: 403,
		rbac.RoleSupport: 200, rbac.RoleCatalog: 200, rbac.RoleManager: 200, rbac.RoleAdmin: 200, rbac.RoleOwner: 200,
	} {
		res := web.Do(t, e.h, e.caller(role), http.MethodPost, e.path("/", id, "/answer"), `{"answer":"Ya, garansi resmi."}`)
		require.Equal(t, want, res.Status, "%s: %s", role, res.Raw)
		if want == 403 {
			require.Equal(t, "FORBIDDEN", res.Code(t))
		}
	}
}

func TestQuestionValidation(t *testing.T) {
	e := newEnv(t)
	id := e.ask(t, "Apakah garansinya resmi?")
	for _, tc := range []struct{ path, body, code string }{
		{e.path(), `{"question":"pendek"}`, "VALIDATION_ERROR"},
		{e.path(), `{"question":"` + strings.Repeat("a", 501) + `"}`, "VALIDATION_ERROR"},
		{e.path(), `{`, "INVALID_BODY"},
		{e.path("/", id, "/answer"), `{"answer":"ya"}`, "VALIDATION_ERROR"},
		{e.path("/", id, "/vote"), `{"direction":"down"}`, "VALIDATION_ERROR"},
		{e.path("/", id, "/vote"), `{}`, "VALIDATION_ERROR"},
	} {
		res := web.Do(t, e.h, e.staff, http.MethodPost, tc.path, tc.body)
		require.Equal(t, http.StatusBadRequest, res.Status, "%s: %s", tc.body, res.Raw)
		require.Equal(t, tc.code, res.Code(t))
	}
	require.Equal(t, http.StatusUnauthorized, web.Do(t, e.h, e.guest, http.MethodPost, e.path(), `{"question":"Apakah ada warna lain?"}`).Status)
}

func TestConcurrentQuestionVotesAreAllCounted(t *testing.T) {
	e := newEnv(t)
	id := e.ask(t, "Apakah garansinya resmi?")
	callers := make([]web.Caller, 12)
	for i := range callers {
		callers[i] = e.caller(rbac.RoleCustomer)
	}
	var wg sync.WaitGroup
	statuses := make([]string, len(callers))
	for i, c := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = fmt.Sprint(web.Do(t, e.h, c, http.MethodPost, e.path("/", id, "/vote"), `{"direction":"up"}`).Status)
		}()
	}
	wg.Wait()
	require.Equal(t, strings.Repeat("200", len(callers)), strings.Join(statuses, ""))
	require.Equal(t, len(callers), e.d.Int(`SELECT helpful_count FROM product_questions WHERE id = $1`, id))
}
