package admin

import (
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
	fx "github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

func TestListExportsIntegration(t *testing.T) {
	d := fx.Open(t)
	store, other := d.Tenant(), d.Tenant()
	h := &ListExporter{Pool: d.Pool, Q: d.Q, Now: func() time.Time { return time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC) }}
	get := func(handler http.HandlerFunc, tenantID pgtype.UUID) (*httptest.ResponseRecorder, [][]string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		handler(rec, req.WithContext(tenant.WithTenant(req.Context(), fx.UUIDString(tenantID))))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), utf8BOM))).ReadAll()
		require.NoError(t, err)
		return rec, rows
	}
	user, email := d.User()
	_, err := d.Pool.Exec(t.Context(), `UPDATE users SET name = '=HYPERLINK("x")' WHERE id = $1`, user)
	require.NoError(t, err)
	for status, total := range map[dbgen.OrderStatus]int64{dbgen.OrderStatusDELIVERED: 5000, dbgen.OrderStatusCANCELLED: 9000} {
		d.Order(fx.OrderOpts{TenantID: store, UserID: user, Status: status, Total: total})
	}

	rec, rows := get(h.Customers, store)
	require.Equal(t, `attachment; filename="customers-20261227-080000.csv"`, rec.Header().Get("Content-Disposition"))
	require.Len(t, rows, 2)
	require.Equal(t, []string{fx.UUIDString(user), `'=HYPERLINK("x")`, email}, rows[1][:3], "no formula reaches the spreadsheet")
	require.Equal(t, []string{"false", "2", "5000"}, rows[1][4:7])
	_, rows = get(h.Customers, other)
	require.Len(t, rows, 1, "only the header")

	const variants = 10
	for range variants {
		product, _ := d.Variant(store, 2)
		_, err := d.Pool.Exec(t.Context(), `UPDATE products SET title = repeat('x', 100000) WHERE id = $1`, product)
		require.NoError(t, err)
	}
	_, rows = get(h.Inventory, store) // more than one chunk
	require.Len(t, rows, variants+1)
	require.Equal(t, []string{"2", "5", "low"}, rows[1][6:9])
	_, rows = get(h.Inventory, other)
	require.Len(t, rows, 1)
}
