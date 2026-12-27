// Package web sends JSON requests to a handler in tests. It is imported only from
// _test.go files.
package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// Caller is who sends the request. A zero User is a guest.
type Caller struct {
	Tenant pgtype.UUID
	User   pgtype.UUID
	Role   rbac.Role
}

// Response is a decoded answer.
type Response struct {
	Status int
	Header http.Header
	Raw    string
	Body   any
}

// Do sends one request with the caller on its context, as the tenant, auth and
// membership middlewares would leave it.
func Do(t testing.TB, h http.Handler, c Caller, method, path, body string) Response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := tenant.WithTenant(req.Context(), pgfixture.UUIDString(c.Tenant))
	if c.User.Valid {
		ctx = common.WithUserID(ctx, pgfixture.UUIDString(c.User))
		ctx = rbac.WithRole(ctx, c.Role)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	out := Response{Status: rec.Code, Header: rec.Header(), Raw: rec.Body.String()}
	if out.Raw != "" {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, out.Raw, err)
		}
	}
	return out
}

// Get walks the decoded body: string steps are object keys, int steps are array
// indexes.
func (r Response) Get(t testing.TB, steps ...any) any {
	t.Helper()
	value := r.Body
	for _, step := range steps {
		switch s := step.(type) {
		case string:
			object, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("%v: no object at %q in %s", steps, s, r.Raw)
			}
			value = object[s]
		case int:
			list, ok := value.([]any)
			if !ok || s >= len(list) {
				t.Fatalf("%v: no element %d in %s", steps, s, r.Raw)
			}
			value = list[s]
		}
	}
	return value
}

// Code is the error code of an error answer.
func (r Response) Code(t testing.TB) string {
	t.Helper()
	code, _ := r.Get(t, "error", "code").(string)
	return code
}
