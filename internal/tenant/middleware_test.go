package tenant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolver(t *testing.T) {
	asked := map[string]int{}
	r := NewResolver("", "Shop.example", "default-id")
	r.Lookup = func(_ context.Context, slug string) (string, error) {
		asked[slug]++
		switch slug {
		case "kios":
			return "kios-id", nil
		case "broken":
			return "", errors.New("database down")
		}
		return "", nil
	}
	r.Failed = func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusInternalServerError) }
	var got string
	h := r.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got, _ = FromContext(req.Context()) }))
	send := func(host, header string) int {
		got = ""
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if header != "" {
			req.Header.Set("X-Tenant-ID", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, tc := range []struct{ host, header, want string }{
		{"shop.example", "", "default-id"},
		{"localhost:8080", "", "default-id"},
		{"other.example", "", "default-id"},
		{"KIOS.shop.example:443", "", "kios-id"},
		{"api.shop.example", "", "default-id"}, // no store of that name
		{"kios.shop.example", "some-id", "some-id"},
	} {
		require.Equal(t, 200, send(tc.host, tc.header))
		require.Equal(t, tc.want, got, "%s %s", tc.host, tc.header)
	}
	require.Equal(t, 200, send("api.shop.example", ""))
	require.Equal(t, 1, asked["api"], "remembered, also that there is none")
	require.Equal(t, 500, send("broken.shop.example", ""), "not the default store by mistake")
	require.Equal(t, 500, send("broken.shop.example", ""))
	require.Equal(t, 2, asked["broken"])
}
