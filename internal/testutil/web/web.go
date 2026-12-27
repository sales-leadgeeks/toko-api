// Package web sends JSON requests to a handler in tests. It is imported only from
// _test.go files.
package web

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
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

// Do sends a request with a JSON body.
func Do(t testing.TB, h http.Handler, c Caller, method, path, body string) Response {
	t.Helper()
	return Send(t, h, c, httptest.NewRequest(method, path, strings.NewReader(body)))
}

// File is one file of a form.
type File struct {
	Field, Name string
	Content     []byte
}

// Upload sends a multipart form.
func Upload(t testing.TB, h http.Handler, c Caller, path string, fields map[string]string, files ...File) Response {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		_ = form.WriteField(name, value)
	}
	for _, file := range files {
		part, err := form.CreateFormFile(file.Field, file.Name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(file.Content)
	}
	_ = form.Close()
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return Send(t, h, c, req)
}

// As puts the caller on the request's context, as the tenant, auth and membership
// middlewares would leave it.
func As(req *http.Request, c Caller) *http.Request {
	ctx := tenant.WithTenant(req.Context(), pgfixture.UUIDString(c.Tenant))
	if c.User.Valid {
		ctx = common.WithUserID(ctx, pgfixture.UUIDString(c.User))
		ctx = rbac.WithRole(ctx, c.Role)
	}
	return req.WithContext(ctx)
}

// Send sends one request as the caller.
func Send(t testing.TB, h http.Handler, c Caller, req *http.Request) Response {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, As(req, c))
	out := Response{Status: rec.Code, Header: rec.Header(), Raw: rec.Body.String()}
	if out.Raw != "" {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatalf("%s %s: decode %q: %v", req.Method, req.URL.Path, out.Raw, err)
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
