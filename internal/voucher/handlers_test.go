package voucher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// fakeVoucherStore embeds the nil interface and overrides only what the admin
// voucher handlers call; anything else panics, which flags unexpected queries.
type fakeVoucherStore struct {
	dbgen.Querier
	created      []dbgen.CreateVoucherParams
	updated      []dbgen.UpdateVoucherParams
	existsCalls  []dbgen.AdminVoucherExistsForTenantParams
	existsResult bool
	updateErr    error
}

func (f *fakeVoucherStore) CreateVoucher(_ context.Context, arg dbgen.CreateVoucherParams) (dbgen.Voucher, error) {
	f.created = append(f.created, arg)
	return dbgen.Voucher{Code: arg.Code, TenantID: arg.TenantID}, nil
}

func (f *fakeVoucherStore) UpdateVoucher(_ context.Context, arg dbgen.UpdateVoucherParams) (dbgen.Voucher, error) {
	f.updated = append(f.updated, arg)
	if f.updateErr != nil {
		return dbgen.Voucher{}, f.updateErr
	}
	return dbgen.Voucher{Code: arg.Code, TenantID: arg.TenantID}, nil
}

func (f *fakeVoucherStore) AdminVoucherExistsForTenant(_ context.Context, arg dbgen.AdminVoucherExistsForTenantParams) (bool, error) {
	f.existsCalls = append(f.existsCalls, arg)
	return f.existsResult, nil
}

func serveVoucher(h *Handler, method, path, pattern string, handler http.HandlerFunc, tenantID, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Method(method, pattern, handler)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if tenantID != "" {
		req = req.WithContext(tenant.WithTenant(req.Context(), tenantID))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCreateSetsTenantFromContext(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeVoucherStore{}
	h := &Handler{Q: store}
	rec := serveVoucher(h, http.MethodPost, "/admin/vouchers", "/admin/vouchers", h.Create, tenantID.String(),
		`{"code":"NEW10","kind":"fixed_amount","value":1000}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	if len(store.created) != 1 {
		t.Fatalf("CreateVoucher calls = %d, want 1", len(store.created))
	}
	want := pgtype.UUID{Bytes: tenantID, Valid: true}
	if store.created[0].TenantID != want {
		t.Fatalf("TenantID = %v, want %v", store.created[0].TenantID, want)
	}
}

func TestCreateWithoutTenant400(t *testing.T) {
	store := &fakeVoucherStore{}
	h := &Handler{Q: store}
	rec := serveVoucher(h, http.MethodPost, "/admin/vouchers", "/admin/vouchers", h.Create, "",
		`{"code":"NEW10","kind":"fixed_amount","value":1000}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if len(store.created) != 0 {
		t.Fatal("CreateVoucher must not be called without a tenant")
	}
}

func TestUpdatePassesTenant(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeVoucherStore{}
	h := &Handler{Q: store}
	rec := serveVoucher(h, http.MethodPut, "/admin/vouchers/A-ONLY", "/admin/vouchers/{code}", h.Update, tenantID.String(),
		`{"code":"IGNORED","kind":"fixed_amount","value":2000}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if len(store.updated) != 1 || store.updated[0].TenantID != (pgtype.UUID{Bytes: tenantID, Valid: true}) || store.updated[0].Code != "A-ONLY" {
		t.Fatalf("unexpected update params: %+v", store.updated)
	}
}

func TestUpdateForeignVoucher404(t *testing.T) {
	store := &fakeVoucherStore{updateErr: pgx.ErrNoRows}
	h := &Handler{Q: store}
	rec := serveVoucher(h, http.MethodPut, "/admin/vouchers/B-ONLY", "/admin/vouchers/{code}", h.Update, uuid.NewString(),
		`{"code":"IGNORED","kind":"fixed_amount","value":2000}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestPreviewUnknownVoucherInTenant404(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeVoucherStore{existsResult: false}
	// Svc only needs to be non-nil; the handler must return before using it.
	h := &Handler{Q: store, Svc: &Service{}}
	rec := serveVoucher(h, http.MethodPost, "/admin/vouchers/preview", "/admin/vouchers/preview", h.Preview, tenantID.String(),
		`{"code":"B-ONLY","cartTotal":10000,"items":[{"subtotal":10000}]}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	if len(store.existsCalls) != 1 || store.existsCalls[0].TenantID != (pgtype.UUID{Bytes: tenantID, Valid: true}) || store.existsCalls[0].Code != "B-ONLY" {
		t.Fatalf("unexpected exists calls: %+v", store.existsCalls)
	}
}

// Create and update store the discount the request describes, so both refuse
// one that cannot work, naming the field.
func TestVoucherDiscountValidation(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		field string // "" = accepted
	}{
		{"percent lowest", `{"code":"V","kind":"percent","percentBps":1}`, ""},
		{"percent highest", `{"code":"V","kind":"percent","percentBps":10000,"value":0}`, ""},
		{"percent without bps", `{"code":"V","kind":"percent","value":10}`, "percentBps"},
		{"percent null bps", `{"code":"V","kind":"percent","percentBps":null}`, "percentBps"},
		{"percent zero", `{"code":"V","kind":"percent","percentBps":0}`, "percentBps"},
		{"percent negative", `{"code":"V","kind":"percent","percentBps":-1}`, "percentBps"},
		{"percent above 100%", `{"code":"V","kind":"percent","percentBps":10001}`, "percentBps"},
		{"fixed positive", `{"code":"V","kind":"fixed_amount","value":1}`, ""},
		{"fixed ignores percentBps", `{"code":"V","kind":"fixed_amount","value":1,"percentBps":null}`, ""},
		{"fixed without value", `{"code":"V","kind":"fixed_amount"}`, "value"},
		{"fixed zero", `{"code":"V","kind":"fixed_amount","value":0}`, "value"},
		{"fixed negative", `{"code":"V","kind":"fixed_amount","value":-5}`, "value"},
		{"default kind is fixed", `{"code":"V","percentBps":1000}`, "value"},
	}
	for _, tc := range cases {
		for _, op := range []string{"create", "update"} {
			t.Run(tc.name+"/"+op, func(t *testing.T) {
				store := &fakeVoucherStore{}
				h := &Handler{Q: store}
				var rec *httptest.ResponseRecorder
				wantOK := http.StatusCreated
				if op == "create" {
					rec = serveVoucher(h, http.MethodPost, "/admin/vouchers", "/admin/vouchers", h.Create, uuid.NewString(), tc.body)
				} else {
					wantOK = http.StatusOK
					rec = serveVoucher(h, http.MethodPut, "/admin/vouchers/V", "/admin/vouchers/{code}", h.Update, uuid.NewString(), tc.body)
				}
				if tc.field == "" {
					if rec.Code != wantOK || len(store.created)+len(store.updated) != 1 {
						t.Fatalf("status = %d (%s), stored %d", rec.Code, rec.Body.String(), len(store.created)+len(store.updated))
					}
					return
				}
				var body struct {
					Error struct {
						Code    string            `json:"code"`
						Message string            `json:"message"`
						Details map[string]string `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if rec.Code != http.StatusBadRequest || body.Error.Code != "VALIDATION_ERROR" || body.Error.Details["field"] != tc.field || body.Error.Message == "" {
					t.Fatalf("status = %d body = %s, want 400 VALIDATION_ERROR for %s", rec.Code, rec.Body.String(), tc.field)
				}
				if len(store.created)+len(store.updated) != 0 {
					t.Fatal("an invalid voucher must not be stored")
				}
			})
		}
	}
}

// Other invalid input keeps its BAD_REQUEST code.
func TestVoucherOtherInputErrorsStayBadRequest(t *testing.T) {
	for _, body := range []string{`{"kind":"percent","percentBps":0}`, `{"code":"V","kind":"gift","value":1}`, `{"code":"V","kind":"fixed_amount","value":1,"productIds":["x"]}`, `{`} {
		store := &fakeVoucherStore{}
		h := &Handler{Q: store}
		rec := serveVoucher(h, http.MethodPost, "/admin/vouchers", "/admin/vouchers", h.Create, uuid.NewString(), body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"BAD_REQUEST"`) || len(store.created) != 0 {
			t.Fatalf("%s: status = %d body = %s", body, rec.Code, rec.Body.String())
		}
	}
}
