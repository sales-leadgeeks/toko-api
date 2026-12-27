package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type errorAnswer struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

// TestErrorAnswers calls the router while neither Postgres nor Redis can be
// reached, so every read fails: the answer must be the error envelope with the
// request id and without a word of the cause.
func TestErrorAnswers(t *testing.T) {
	router := offlineRouter(t)
	send := func(t *testing.T, method, path string, header map[string]string) (*httptest.ResponseRecorder, errorAnswer) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var body errorAnswer
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "%s %s: %s", method, path, rec.Body)
		assert.NotEmpty(t, rec.Header().Get("X-Request-Id"))
		assert.NotEmpty(t, body.Error.Code)
		assert.NotEmpty(t, body.Error.Message)
		return rec, body
	}

	t.Run("server errors", func(t *testing.T) {
		csrf := map[string]string{"X-CSRF-Token": "t", "Cookie": "X-CSRF-Token=t", "X-Request-Id": "from-the-proxy-1"}
		id := []string{unknownID}
		for _, r := range accessRoutes() {
			method, path, _ := strings.Cut(r.op, " ")
			if r.access != public || strings.HasPrefix(path, "/health") || path == "/metrics" {
				continue
			}
			req := httptest.NewRequest(method, routeParam.ReplaceAllString(path, id[0]), strings.NewReader(`{"anonId":"a","email":"a@example.test","token":"t","newPassword":"long-enough","name":"A","password":"long-enough"}`))
			for k, v := range csrf {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			text := rec.Body.String()
			for _, internal := range []string{"127.0.0.1", "dial", "connect", "refused", "SQLSTATE", "pool", "rows", "UUID length"} {
				assert.NotContains(t, text, internal, r.op)
			}
			assert.Equal(t, "from-the-proxy-1", rec.Header().Get("X-Request-Id"), r.op)
			if rec.Code < http.StatusInternalServerError {
				continue
			}
			var body errorAnswer
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "%s: %s", r.op, text)
			assert.Equal(t, "from-the-proxy-1", body.Error.Details["requestId"], r.op)
		}
		rec, body := send(t, http.MethodGet, "/api/v1/categories", nil)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, rec.Header().Get("X-Request-Id"), body.Error.Details["requestId"])
	})

	t.Run("readiness", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.JSONEq(t, `{"db":"unavailable","redis":"unavailable"}`, rec.Body.String())
	})

	for name, tc := range map[string]struct {
		method, path string
		header       map[string]string
		status       int
		code         string
	}{
		"unknown endpoint":     {http.MethodGet, "/nowhere", nil, 404, "NOT_FOUND"},
		"unknown api endpoint": {http.MethodGet, "/api/v1/nowhere", nil, 404, "NOT_FOUND"},
		"wrong method":         {http.MethodPut, "/api/v1/orders", map[string]string{"Authorization": "Bearer x"}, 405, "METHOD_NOT_ALLOWED"},
		"no csrf token":        {http.MethodPost, "/api/v1/carts", nil, 403, "CSRF_FAILED"},
		"foreign origin":       {http.MethodOptions, "/api/v1/carts", map[string]string{"Origin": "https://example.test"}, 403, "CORS_FORBIDDEN"},
		"no token":             {http.MethodGet, "/api/v1/orders", nil, 401, "UNAUTHORIZED"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, body := send(t, tc.method, tc.path, tc.header)
			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.code, body.Error.Code)
			if tc.code == "CSRF_FAILED" {
				// The storefront looks for this word before it fetches a new token.
				assert.Contains(t, rec.Body.String(), "csrf")
			}
			if tc.status == http.StatusMethodNotAllowed {
				assert.Equal(t, []string{http.MethodGet}, rec.Header().Values("Allow"))
			}
		})
	}
}
