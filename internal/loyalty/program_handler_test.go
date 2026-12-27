package loyalty

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/features"
	"github.com/noah-isme/backend-toko/internal/rbac"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestProgramEndpoints(t *testing.T) {
	d := fx.Open(t)
	mine, other := d.Tenant(), d.Tenant()
	h := &Handler{Svc: &Service{Q: d.Q, Pool: d.Pool, Features: bothOn, Stores: []uuid.UUID{mine.Bytes}}}
	reward := "it-reward-" + fx.RandSuffix()
	_, err := d.Pool.Exec(t.Context(), `INSERT INTO loyalty_rewards(name, points_cost, description, active) VALUES ($1, 500, 'Voucher', true), ($1 || '-off', 500, NULL, false)`, reward)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = d.Pool.Exec(context.Background(), `DELETE FROM loyalty_rewards WHERE name LIKE $1 || '%'`, reward)
	})
	staff, _ := d.User()
	call := func(handler http.HandlerFunc, tenant pgtype.UUID, method, body string) web.Response {
		return web.Do(t, handler, web.Caller{Tenant: tenant, User: staff, Role: rbac.RoleOwner}, method, "/", body)
	}
	public := func(tenant pgtype.UUID) map[string]any {
		res := call(h.GetProgram, tenant, http.MethodGet, "")
		require.Equal(t, http.StatusOK, res.Status, res.Raw)
		require.Equal(t, "public, max-age=60", res.Header.Get("Cache-Control"))
		require.Equal(t, "X-Tenant-ID", res.Header.Get("Vary"))
		data := res.Get(t, "data").(map[string]any)
		require.NotContains(t, data, "referral")
		return data
	}

	defaults := public(mine)
	require.Equal(t, false, defaults["enabled"])
	require.Equal(t, map[string]any{"pointsPerAmount": 1.0, "amount": 1000.0}, defaults["earning"])
	require.Len(t, defaults["tiers"], 4)
	require.Equal(t, map[string]any{"name": "silver", "minLifetimePoints": 1000.0, "multiplierBps": 12500.0}, defaults["tiers"].([]any)[1])
	require.Contains(t, defaults["rewards"], map[string]any{
		"id": d.Str(`SELECT id::text FROM loyalty_rewards WHERE name = $1`, reward), "name": reward, "description": "Voucher", "pointsCost": 500.0,
	})
	res := call(h.AdminGetProgram, mine, http.MethodGet, "")
	require.Nil(t, res.Get(t, "data", "updatedAt"))
	require.Equal(t, false, res.Get(t, "data", "referral", "enabled"))

	valid := `{"enabled":true,"earning":{"pointsPerAmount":2,"amount":500},"tiers":[{"name":"bronze","minLifetimePoints":0,"multiplierBps":10000},{"name":"gold","minLifetimePoints":100,"multiplierBps":30000}],
		"referral":{"enabled":true,"rewardPoints":10,"minOrderAmount":2000,"holdDays":3,"limit":5}}`
	res = call(h.AdminSaveProgram, mine, http.MethodPut, valid)
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	require.NotNil(t, res.Get(t, "data", "updatedAt"))
	require.Equal(t, res.Get(t, "data"), call(h.AdminGetProgram, mine, http.MethodGet, "").Get(t, "data"))
	saved := public(mine)
	require.Equal(t, true, saved["enabled"])
	require.Len(t, saved["tiers"], 2)
	require.Equal(t, defaults, public(other), "the rules of another store")

	// Without referral the referral rules stay.
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(valid), &doc))
	delete(doc, "referral")
	body, err := json.Marshal(doc)
	require.NoError(t, err)
	res = call(h.AdminSaveProgram, mine, http.MethodPut, string(body))
	require.Equal(t, map[string]any{"enabled": true, "rewardPoints": 10.0, "minOrderAmount": 2000.0, "holdDays": 3.0, "limit": 5.0}, res.Get(t, "data", "referral"))

	for body, code := range map[string]string{
		`{`:                "INVALID_BODY",
		`{"enabled":true}`: "VALIDATION_ERROR",
		`{"earning":{"pointsPerAmount":2,"amount":500}}`:                           "VALIDATION_ERROR",
		`{"enabled":true,"earning":{"pointsPerAmount":1.5,"amount":500}}`:          "INVALID_BODY",
		`{"enabled":true,"earning":{"pointsPerAmount":1,"amount":1e30}}`:           "INVALID_BODY",
		`{"enabled":true,"earning":{"pointsPerAmount":1,"amount":500},"tiers":[]}`: "VALIDATION_ERROR",
	} {
		res := call(h.AdminSaveProgram, mine, http.MethodPut, body)
		require.Equal(t, http.StatusBadRequest, res.Status, body)
		require.Equal(t, code, res.Code(t), body)
	}
	require.Equal(t, saved, public(mine), "a refused change changes nothing")

	// Rules somebody broke by hand are an error, and can be replaced.
	_, err = d.Pool.Exec(t.Context(), `UPDATE loyalty_programs SET config = '{"earning":{"amount":0}}' WHERE tenant_id = $1`, mine)
	require.NoError(t, err)
	require.Equal(t, http.StatusInternalServerError, call(h.GetProgram, mine, http.MethodGet, "").Status)
	require.Equal(t, http.StatusOK, call(h.AdminSaveProgram, mine, http.MethodPut, valid).Status)

	for _, res := range []web.Response{call(h.AdminGetProgram, other, http.MethodGet, ""), call(h.AdminSaveProgram, other, http.MethodPut, valid)} {
		require.Equal(t, "FEATURE_DISABLED", res.Code(t), "a store that may not have a program")
	}
	h.Svc.Features = features.Set{}
	for _, res := range []web.Response{call(h.AdminGetProgram, mine, http.MethodGet, ""), call(h.AdminSaveProgram, mine, http.MethodPut, valid)} {
		require.Equal(t, http.StatusNotFound, res.Status)
		require.Equal(t, "FEATURE_DISABLED", res.Code(t))
	}
}
