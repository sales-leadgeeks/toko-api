package experiments_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/experiments"
	"github.com/noah-isme/backend-toko/internal/privacy"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

type env struct {
	*testing.T
	d     *fx.DB
	svc   *experiments.Service
	store pgtype.UUID
	http.Handler
}

func newEnv(t *testing.T) *env {
	d := fx.Open(t)
	svc := &experiments.Service{Pool: d.Pool, Q: d.Q, SubjectKey: []byte("test"), Consent: (&privacy.Service{Q: d.Q}).AllowsAnalytics, Enabled: true}
	h, r := &experiments.Handler{Svc: svc}, chi.NewRouter()
	r.Get("/features", h.Features)
	r.Post("/experiments/{key}/exposure", h.Expose)
	r.Get("/admin/features", h.AdminFlags)
	r.Put("/admin/features/{key}", h.AdminSaveFlag)
	r.Get("/admin/experiments", h.AdminExperiments)
	r.Put("/admin/experiments/{key}", h.AdminSaveExperiment)
	return &env{T: t, d: d, svc: svc, store: d.Tenant(), Handler: r}
}

// as returns e sending its requests to another store.
func (e *env) as(store pgtype.UUID) *env {
	other := *e
	other.store = store
	return &other
}

func (e *env) call(user pgtype.UUID, method, path, body string, want int) web.Response {
	e.Helper()
	res := web.Do(e, e, web.Caller{Tenant: e.store, User: user, Role: rbac.RoleOwner}, method, path, body)
	require.Equal(e, want, res.Status, "%s %s %s: %s", method, path, body, res.Raw)
	return res
}

func (e *env) experiment(key, status, variants string, want int) web.Response {
	e.Helper()
	return e.call(pgtype.UUID{}, http.MethodPut, "/admin/experiments/"+key, `{"status":"`+status+`","description":"CTA","variants":`+variants+`}`, want)
}

// variant is the variant a guest gets, or nil.
func (e *env) variant(key, anonID string) any {
	e.Helper()
	res := e.call(pgtype.UUID{}, http.MethodGet, "/features?anonId="+anonID, "", http.StatusOK)
	if assigned, ok := res.Get(e, "data", "experiments", key).(map[string]any); ok {
		return assigned["variant"]
	}
	return nil
}

func (e *env) expose(key, variant, anonID string, want int) web.Response {
	e.Helper()
	return e.call(pgtype.UUID{}, http.MethodPost, "/experiments/"+key+"/exposure", `{"variant":"`+variant+`","anonId":"`+anonID+`"}`, want)
}

const (
	halves = `[{"key":"a","weight":50},{"key":"b","weight":50}]`
	other  = `[{"key":"a","weight":40},{"key":"b","weight":60}]`
)

var nobody pgtype.UUID

func TestFlagsIntegration(t *testing.T) {
	e := newEnv(t)
	flag := func(key, body string, want int) web.Response {
		t.Helper()
		return e.call(nobody, http.MethodPut, "/admin/features/"+key, body, want)
	}
	require.Equal(t, `{"data":{"flags":{},"experiments":{}}}`+"\n", e.call(nobody, http.MethodGet, "/features", "", 200).Raw)
	saved := flag("new-card", `{"enabled":true,"rolloutBps":10000,"description":"New card"}`, 200)
	require.Equal(t, "New card", saved.Get(t, "data", "description"))
	flag("half", `{"enabled":true,"rolloutBps":5000}`, 200)
	flag("none", `{"enabled":true,"rolloutBps":0}`, 200)
	flag("off", `{"enabled":false,"rolloutBps":10000}`, 200)

	unknown := e.call(nobody, http.MethodGet, "/features", "", 200)
	require.Equal(t, map[string]any{"new-card": true, "none": false, "off": false}, unknown.Get(t, "data", "flags"), "a partial rollout needs a visitor")
	require.Equal(t, "no-store", unknown.Header.Get("Cache-Control"))
	user, _ := e.d.User()
	on := map[any]bool{}
	for n := range 50 {
		on[e.call(nobody, http.MethodGet, fmt.Sprintf("/features?anonId=g%d", n), "", 200).Get(t, "data", "flags", "half")] = true
	}
	require.Equal(t, map[any]bool{true: true, false: true}, on, "half of the guests")
	first := e.call(user, http.MethodGet, "/features", "", 200)
	require.NotNil(t, first.Get(t, "data", "flags", "half"))
	require.Equal(t, first.Raw, e.call(user, http.MethodGet, "/features?anonId=whatever", "", 200).Raw, "the account decides")

	for _, bad := range [][3]string{
		{"New", `{"enabled":true,"rolloutBps":1}`, "key"},
		{strings.Repeat("a", 65), `{"enabled":true,"rolloutBps":1}`, "key"},
		{"x", `{"rolloutBps":1}`, "enabled"},
		{"x", `{"enabled":true}`, "rolloutBps"},
		{"x", `{"enabled":true,"rolloutBps":10001}`, "rolloutBps"},
		{"x", `{"enabled":true,"rolloutBps":-1}`, "rolloutBps"},
		{"x", `{"enabled":true,"rolloutBps":1,"description":"` + strings.Repeat("é", 501) + `"}`, "description"},
	} {
		require.Equal(t, bad[2], flag(bad[0], bad[1], 400).Get(t, "error", "details", "field"), "%v", bad)
	}
	require.Equal(t, "INVALID_BODY", flag("x", `{"enabled":true,"rolloutBps":0.5}`, 400).Code(t))
	e.call(nobody, http.MethodGet, "/features?anonId="+strings.Repeat("x", 129), "", 400)

	// Every store has its own flags.
	require.Len(t, e.call(nobody, http.MethodGet, "/admin/features", "", 200).Get(t, "data"), 4)
	require.Empty(t, e.as(e.d.Tenant()).call(nobody, http.MethodGet, "/admin/features", "", 200).Get(t, "data"))

	// The same answers for handlers.
	ctx := context.Background()
	for key, want := range map[string]bool{"new-card": true, "half": first.Get(t, "data", "flags", "half").(bool), "none": false, "off": false, "unknown": false} {
		got, err := e.svc.FlagOn(ctx, e.store, key, experiments.Customer(user))
		require.NoError(t, err)
		require.Equal(t, want, got, key)
	}
	got, err := e.svc.FlagOn(ctx, e.store, "half", experiments.Guest(""))
	require.NoError(t, err)
	require.False(t, got)
	e.svc.Enabled = false
	got, err = e.svc.FlagOn(ctx, e.store, "new-card", experiments.Customer(user))
	require.NoError(t, err)
	require.False(t, got, "the feature is off")
}

func TestExperimentsIntegration(t *testing.T) {
	e := newEnv(t)
	created := e.experiment("checkout-cta", "draft", halves, 200)
	require.Equal(t, "draft", created.Get(t, "data", "status"))
	require.Nil(t, e.variant("checkout-cta", "g1"), "a draft is not shown")
	e.expose("checkout-cta", "a", "g1", 404)
	e.experiment("checkout-cta", "draft", other, 200)
	e.experiment("checkout-cta", "running", halves, 200)

	// Guests by anonId, customers by account, and nobody else.
	guests := map[string]string{}
	for n := range 20 {
		anonID := fmt.Sprintf("g%d", n)
		guests[anonID] = e.variant("checkout-cta", anonID).(string)
		require.Equal(t, guests[anonID], e.variant("checkout-cta", anonID))
	}
	require.Nil(t, e.variant("checkout-cta", ""))
	user, _ := e.d.User()
	own := e.call(user, http.MethodGet, "/features?anonId=g1", "", 200).Get(t, "data", "experiments", "checkout-cta", "variant").(string)
	require.Equal(t, own, e.call(user, http.MethodGet, "/features?anonId=g2", "", 200).Get(t, "data", "experiments", "checkout-cta", "variant"))

	// An exposure counts once, whatever is sent again, and only for the own variant.
	wrong := map[string]string{"a": "b", "b": "a"}
	count := map[string]int{}
	for anonID, variant := range guests {
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() { defer wg.Done(); e.expose("checkout-cta", variant, anonID, 204) }()
		}
		wg.Wait()
		require.Equal(t, "VARIANT_MISMATCH", e.expose("checkout-cta", wrong[variant], anonID, 409).Code(t))
		e.expose("checkout-cta", "c", anonID, 409)
		count[variant]++
	}
	// A customer is counted only after agreeing to statistics.
	e.call(user, http.MethodPost, "/experiments/checkout-cta/exposure", `{"variant":"`+own+`"}`, 204)
	e.call(user, http.MethodPost, "/experiments/checkout-cta/exposure", `{"variant":"`+wrong[own]+`"}`, 409)
	require.Equal(t, len(guests), e.d.Int(`SELECT count(*) FROM experiment_exposures WHERE tenant_id = $1`, e.store))
	_, err := e.d.Pool.Exec(t.Context(), `INSERT INTO user_privacy_preferences(user_id, analytics_tracking, data_processing) VALUES ($1, true, true)`, user)
	require.NoError(t, err)
	e.call(user, http.MethodPost, "/experiments/checkout-cta/exposure", `{"variant":"`+own+`"}`, 204)
	count[own]++
	e.expose("checkout-cta", "a", "", 400)
	e.expose("checkout-cta", "", "g1", 400)
	e.expose("unknown", "a", "g1", 404)
	list := e.call(nobody, http.MethodGet, "/admin/experiments", "", 200)
	for i, key := range []string{"a", "b"} {
		require.Equal(t, key, list.Get(t, "data", 0, "variants", i, "key"))
		require.Equal(t, float64(count[key]), list.Get(t, "data", 0, "variants", i, "exposures"))
	}
	require.Zero(t, e.d.Int(`SELECT count(*) FROM experiment_exposures WHERE tenant_id = $1 AND (subject LIKE '%g1%' OR subject LIKE '%' || $2::text || '%')`, e.store, user), "only a hash is stored")

	// Another store sees nothing of it.
	elsewhere := e.as(e.d.Tenant())
	require.Nil(t, elsewhere.variant("checkout-cta", "g1"))
	elsewhere.expose("checkout-cta", guests["g1"], "g1", 404)
	require.Empty(t, elsewhere.call(nobody, http.MethodGet, "/admin/experiments", "", 200).Get(t, "data"))

	// What would move visitors is refused; the rest may change.
	for _, status := range []string{"running", "stopped", "draft"} {
		require.Equal(t, "EXPERIMENT_LOCKED", e.experiment("checkout-cta", status, other, 409).Code(t), status)
	}
	e.experiment("checkout-cta", "running", `[{"key":"b","weight":50},{"key":"a","weight":50}]`, 409)
	stopped := e.experiment("checkout-cta", "stopped", halves, 200)
	require.Equal(t, float64(count["a"]), stopped.Get(t, "data", "variants", 0, "exposures"))
	require.Nil(t, e.variant("checkout-cta", "g1"))
	e.expose("checkout-cta", guests["g1"], "g1", 404)
	e.experiment("checkout-cta", "stopped", other, 409)
	e.experiment("checkout-cta", "running", halves, 200)
	require.Equal(t, guests["g1"], e.variant("checkout-cta", "g1"), "back to the same variant")

	for variants, field := range map[string]string{
		`[{"key":"a","weight":1}]`:              "variants",
		`null`:                                  "variants",
		`[` + strings.Repeat(`{},`, 10) + `{}]`: "variants",
		`[{"key":"a","weight":1},{"key":"a","weight":1}]`:     "variants.1.key",
		`[{"key":"a","weight":1},{"key":"B b","weight":1}]`:   "variants.1.key",
		`[{"key":"a","weight":0},{"key":"b","weight":1}]`:     "variants.0.weight",
		`[{"key":"a","weight":10001},{"key":"b","weight":1}]`: "variants.0.weight",
	} {
		require.Equal(t, field, e.experiment("new", "draft", variants, 400).Get(t, "error", "details", "field"), variants)
	}
	require.Equal(t, "status", e.experiment("new", "paused", halves, 400).Get(t, "error", "details", "field"))
	require.Equal(t, "key", e.experiment("New", "draft", halves, 400).Get(t, "error", "details", "field"))
}

// Staff give an experiment other variants while a visitor's exposure is on its way:
// the exposure waits for the change and is dropped, since its variant is gone.
func TestExposureDuringAChange(t *testing.T) {
	e, ctx := newEnv(t), context.Background()
	e.experiment("race", "running", halves, 200)
	variant := e.variant("race", "g1").(string)
	tx, err := e.d.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	q := e.d.Q.WithTx(tx)
	_, err = q.LockExperiment(ctx, dbgen.LockExperimentParams{TenantID: e.store, Key: "race"})
	require.NoError(t, err)

	done := make(chan int, 1)
	go func() {
		done <- web.Do(t, e, web.Caller{Tenant: e.store}, http.MethodPost, "/experiments/race/exposure", `{"variant":"`+variant+`","anonId":"g1"}`).Status
	}()
	require.Eventually(t, func() bool {
		return e.d.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0
	}, 5*time.Second, 10*time.Millisecond, "the exposure waits")
	_, err = q.UpdateExperiment(ctx, dbgen.UpdateExperimentParams{TenantID: e.store, Key: "race", Status: "running", Variants: []byte(`[{"key":"c","weight":1},{"key":"d","weight":1}]`)})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, http.StatusNoContent, <-done)
	require.Zero(t, e.d.Int(`SELECT count(*) FROM experiment_exposures WHERE tenant_id = $1`, e.store))
}
