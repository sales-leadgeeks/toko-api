package storefront

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/features"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
	"github.com/noah-isme/backend-toko/internal/testutil/web"
)

func TestValidateSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		key, doc string
		ok       bool
	}{
		"branding":        {"branding", `{"logoUrl":"https://cdn.example.com/logo.png","primaryColor":"#2563eb","tagline":"Murah"}`, true},
		"cleared":         {"branding", `{"logoUrl":null,"tagline":""}`, true},
		"plain http":      {"branding", `{"logoUrl":"http://cdn.example.com/logo.png"}`, false},
		"script link":     {"social", `{"instagram":"javascript:alert(1)"}`, false},
		"login in a link": {"social", `{"instagram":"https://user:pw@example.com"}`, false},
		"css in a colour": {"branding", `{"primaryColor":"red;background:url(//x)"}`, false},
		"number":          {"branding", `{"primaryColor":123456}`, false},
		"phone":           {"contact", `{"whatsapp":"+62 812-3456-7890","email":"halo@example.com"}`, true},
		"no phone":        {"contact", `{"phone":"call me"}`, false},
		"unknown field":   {"social", `{"myspace":"https://example.com"}`, false},
		"not an object":   {"contact", `"x"`, false},
		"null":            {"contact", `null`, false},
		"another setting": {"theme", `"dark"`, true},
	} {
		err := ValidateSetting(tc.key, json.RawMessage(tc.doc))
		require.Equal(t, tc.ok, err == nil, "%s: %v", name, err)
	}
}

func TestConfigShowsOnlyPublicSettings(t *testing.T) {
	d := fx.Open(t)
	store, other := d.Tenant(), d.Tenant()
	set := func(key, value string) {
		t.Helper()
		_, err := d.Pool.Exec(t.Context(), `INSERT INTO tenant_settings(tenant_id, key, value) VALUES ($1, $2, $3)`, store, key, value)
		require.NoError(t, err)
	}
	set("storeName", `"Toko Kios"`)
	set("contactEmail", `"halo@example.com"`)
	set("branding", `{"primaryColor":"#112233","logoUrl":"javascript:alert(1)","internalNote":"secret"}`)
	set("contact", `{"phone":"+62 812 0000"}`)
	set("payment", `{"key":"secret"}`)

	h := &Handler{Q: dbgen.New(d.Pool), Features: features.Set{Bundles: true}, Currency: "IDR"}
	res := web.Do(t, http.HandlerFunc(h.Config), web.Caller{Tenant: store}, http.MethodGet, "/storefront/config", "")
	require.Equal(t, http.StatusOK, res.Status, res.Raw)
	require.NotContains(t, res.Raw, "secret")
	require.NotContains(t, res.Raw, "javascript")
	require.Equal(t, "public, max-age=60", res.Header.Get("Cache-Control"))
	require.Equal(t, "X-Tenant-ID", res.Header.Get("Vary"))
	data := res.Get(t, "data").(map[string]any)
	require.Equal(t, "Toko Kios", data["tenant"].(map[string]any)["name"])
	require.Equal(t, map[string]any{"primaryColor": "#112233", "logoUrl": nil, "faviconUrl": nil, "tagline": nil}, data["branding"])
	require.Equal(t, map[string]any{"email": "halo@example.com", "phone": "+62 812 0000", "whatsapp": nil, "address": nil}, data["contact"])
	require.Equal(t, true, data["features"].(map[string]any)["bundles"])
	require.Equal(t, false, data["features"].(map[string]any)["supportChat"])

	res = web.Do(t, http.HandlerFunc(h.Config), web.Caller{Tenant: other}, http.MethodGet, "/storefront/config", "")
	require.NotContains(t, res.Raw, "Toko Kios")
}
