package admin

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// ListExporter streams the customers and the inventory of a store as CSV.
type ListExporter struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
	Now  func() time.Time
}

// stream answers with the rows of a query. All are read before anything is sent, so a
// slow download holds no database connection, and a query that fails is an error answer.
func (h *ListExporter) stream(w http.ResponseWriter, r *http.Request, name string, columns []string, sql string, args []any, record func(pgx.Rows) ([]string, error)) {
	ctx := r.Context()
	rows, err := h.Pool.Query(ctx, sql, args...)
	if err != nil {
		common.WriteError(w, r, err, "export "+name)
		return
	}
	var file bytes.Buffer
	lines := csv.NewWriter(&file)
	lines.UseCRLF = true
	for err == nil && rows.Next() {
		var cells []string
		if cells, err = record(rows); err == nil {
			err = lines.Write(cells)
		}
	}
	rows.Close()
	lines.Flush()
	if err = errors.Join(err, rows.Err(), lines.Error()); err != nil {
		common.WriteError(w, r, err, "export "+name)
		return
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	out, err := newCSVStream(w, fmt.Sprintf("%s-%s.csv", name, now().UTC().Format(exportFileTimeLayout)), columns)
	for err == nil {
		if err = out.flush(); err != nil || file.Len() == 0 {
			break
		}
		_, err = w.Write(file.Next(256 << 10))
	}
	if err != nil { // the status is sent: the file is cut off
		zerolog.Ctx(ctx).Error().Err(err).Str("export", name).Msg("csv export truncated")
		panic(http.ErrAbortHandler)
	}
}

// Customers handles GET /admin/customers/export.
func (h *ListExporter) Customers(w http.ResponseWriter, r *http.Request) {
	h.stream(w, r, "customers", []string{"customer_id", "name", "email", "phone", "marketing_emails", "orders", "paid_total", "first_order_at", "last_order_at"}, `
		SELECT u.id, u.name, u.email::text, COALESCE(u.phone, ''), COALESCE(p.marketing_emails, false),
		       count(*), COALESCE(sum(o.pricing_total) FILTER (WHERE o.status IN ('PAID','PACKED','SHIPPED','OUT_FOR_DELIVERY','DELIVERED')), 0)::bigint,
		       min(o.created_at), max(o.created_at)
		FROM orders o
		JOIN users u ON u.id = o.user_id
		LEFT JOIN user_privacy_preferences p ON p.user_id = u.id
		WHERE o.tenant_id = $1
		GROUP BY u.id, p.marketing_emails
		ORDER BY max(o.created_at) DESC, u.id`, []any{tenantIDFromContext(r.Context())},
		func(rows pgx.Rows) ([]string, error) {
			var id pgtype.UUID
			var name, email, phone string
			var marketing bool
			var orders, total int64
			var first, last time.Time
			err := rows.Scan(&id, &name, &email, &phone, &marketing, &orders, &total, &first, &last)
			return []string{
				id.String(), csvSafeCell(name), csvSafeCell(email), csvSafeCell(phone), fmt.Sprint(marketing), csvInt(orders), csvInt(total),
				first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339),
			}, err
		})
}

// Inventory handles GET /admin/inventory/export.
func (h *ListExporter) Inventory(w http.ResponseWriter, r *http.Request) {
	tenantID := tenantIDFromContext(r.Context())
	threshold, err := catalog.ResolveTenantLowStockThreshold(r.Context(), h.Q, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "load inventory settings")
		return
	}
	h.stream(w, r, "inventory", []string{"sku", "title", "product_id", "variant_id", "status", "price", "stock", "low_stock_threshold", "stock_status"}, `
		SELECT COALESCE(v.sku, ''), p.title, p.id, v.id, p.status, v.price, v.stock, p.low_stock_threshold
		FROM product_variants v JOIN products p ON p.id = v.product_id
		WHERE p.tenant_id = $1
		ORDER BY p.title, v.sku, v.id`, []any{tenantID},
		func(rows pgx.Rows) ([]string, error) {
			var sku, title, status string
			var product, variant pgtype.UUID
			var price int64
			var stock int32
			var override pgtype.Int4
			err := rows.Scan(&sku, &title, &product, &variant, &status, &price, &stock, &override)
			limit := catalog.EffectiveThreshold(override, threshold)
			return []string{
				csvSafeCell(sku), csvSafeCell(title), product.String(), variant.String(), status, csvInt(price), csvInt(int64(stock)),
				csvInt(int64(limit)), catalog.StockStatus(1, stock, limit, true),
			}, err
		})
}
