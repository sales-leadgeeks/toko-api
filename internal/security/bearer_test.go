package security

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBearerToken(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		token, header string
		want          int
	}{
		{"", "", 200},
		{"secret", "", 401},
		{"secret", "Bearer other", 401},
		{"secret", "secret", 401},
		{"secret", "Bearer secret", 200},
	} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", tc.header)
		rec := httptest.NewRecorder()
		BearerToken(tc.token, ok).ServeHTTP(rec, req)
		require.Equal(t, tc.want, rec.Code, "token %q, header %q", tc.token, tc.header)
	}
}
