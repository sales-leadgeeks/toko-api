package checkout

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

func TestWriteErrorMapsLockConflictsToRetryable409(t *testing.T) {
	for _, code := range []string{"40P01", "55P03", "40001"} {
		t.Run(code, func(t *testing.T) {
			rec := httptest.NewRecorder()
			err := fmt.Errorf("reserve stock: %w", &pgconn.PgError{Code: code, Message: "deadlock detected"})
			(&Handler{}).writeError(rec, httptest.NewRequest(http.MethodPost, "/checkout", nil), err)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409", rec.Code)
			}
			body := rec.Body.String()
			if strings.Contains(body, "SQLSTATE") || strings.Contains(body, "deadlock") {
				t.Fatalf("body leaks driver error: %s", body)
			}
			var resp struct {
				Error struct {
					Code    string         `json:"code"`
					Details map[string]any `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v (%s)", err, body)
			}
			if resp.Error.Code != "CONFLICT" || resp.Error.Details["retryable"] != true {
				t.Fatalf("unexpected body: %s", body)
			}
		})
	}
}

func TestWriteErrorTellsClientErrorsFromServerErrors(t *testing.T) {
	item := dbgen.ListCartItemsRow{Title: "Shirt", Slug: "shirt"}
	for name, tc := range map[string]struct {
		err       error
		status    int
		body      string
		notInBody string
	}{
		"out of stock":     {errOutOfStock("insufficient stock for Shirt", item), 400, `"code":"OUT_OF_STOCK","message":"insufficient stock for Shirt"`, ""},
		"bad request":      {fmt.Errorf("checkout: %w", common.ErrBadRequest("cart is empty")), 400, `"code":"BAD_REQUEST","message":"cart is empty"`, "checkout:"},
		"unique violation": {&pgconn.PgError{Code: "23505", Message: "duplicate key"}, 500, `"code":"INTERNAL","message":"failed to check out"`, "duplicate key"},
		"no rows":          {fmt.Errorf("load cart: %w", pgx.ErrNoRows), 500, `"code":"INTERNAL"`, "no rows"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			(&Handler{}).writeError(rec, httptest.NewRequest(http.MethodPost, "/checkout", nil), tc.err)
			body := rec.Body.String()
			if rec.Code != tc.status || !strings.Contains(body, tc.body) {
				t.Fatalf("got %d %s, want %d with %s", rec.Code, body, tc.status, tc.body)
			}
			if tc.notInBody != "" && strings.Contains(body, tc.notInBody) {
				t.Fatalf("the answer holds the internal text %q: %s", tc.notInBody, body)
			}
		})
	}
}
