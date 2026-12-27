package platform

// This package owns the cross-cutting commerce workflows that are not product
// catalog resources: returns/refunds, customer support, tenant onboarding and
// operational inventory views. The SQL is intentionally transactional and
// tenant-scoped at every boundary.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/rbac"
	"github.com/noah-isme/backend-toko/internal/storefront"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

type Handler struct {
	Pool      *pgxpool.Pool
	Providers map[string]payment.Provider
	// Cache, when set, is invalidated after inventory writes.
	Cache *catalog.Cache
	// Events, when set, receives return.* events, and product.stock_changed events
	// from InventoryUpdate.
	Events *events.Bus
	// Alerts, when set, is kicked after inventory writes so the alerts runner
	// drains the outbox promptly. Kick never blocks.
	Alerts AlertKicker
}

// AlertKicker wakes the background alerts runner (alerts.Runner).
type AlertKicker interface {
	Kick()
}

type returnInput struct {
	Reason string `json:"reason"`
	Notes  string `json:"notes"`
}

type statusInput struct {
	Status string `json:"status"`
}

const (
	maxStoreName = 100
	// maxStoresPerOwner keeps one account from filling the server with stores.
	maxStoresPerOwner = 10
	// maxReturnText is the longest reason or note of a return.
	maxReturnText = 2000
)

type tenantCreateInput struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// CreateTenant provisions a new store for the authenticated user and returns
// the tenant id that the client should send as X-Tenant-ID for subsequent
// requests.
func (h *Handler) CreateTenant(w http.ResponseWriter, r *http.Request) {
	userIDString, ok := common.UserID(r.Context())
	if !ok {
		common.JSONError(w, 401, "UNAUTHORIZED", "authentication is required", nil)
		return
	}
	userID, err := cart.ToUUID(userIDString)
	if err != nil {
		common.JSONError(w, 401, "UNAUTHORIZED", "invalid user id", nil)
		return
	}
	var input tenantCreateInput
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	if input.Name == "" || utf8.RuneCountInString(input.Name) > maxStoreName || !validTenantSlug(input.Slug) {
		common.JSONError(w, 400, "BAD_REQUEST", "a name of at most 100 characters and a valid slug are required", nil)
		return
	}
	tx, err := h.Pool.Begin(r.Context())
	if err != nil {
		common.WriteError(w, r, err, "begin tenant onboarding")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	var owned int
	if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM tenant_memberships WHERE user_id=$1 AND role='OWNER'`, userID).Scan(&owned); err != nil {
		common.WriteError(w, r, err, "count stores")
		return
	}
	if owned >= maxStoresPerOwner {
		common.JSONError(w, 409, "LIMIT_REACHED", "this account already owns 10 stores", nil)
		return
	}
	var tenantID pgtype.UUID
	if err := tx.QueryRow(r.Context(), `INSERT INTO tenants(slug,name) VALUES($1,$2) RETURNING id`, input.Slug, input.Name).Scan(&tenantID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			common.JSONError(w, 409, "TENANT_EXISTS", "tenant slug is already in use", nil)
			return
		}
		common.WriteError(w, r, err, "create tenant")
		return
	}
	if _, err := tx.Exec(r.Context(), `INSERT INTO tenant_memberships(tenant_id,user_id,role,status) VALUES($1,$2,'OWNER','ACTIVE')`, tenantID, userID); err != nil {
		common.WriteError(w, r, err, "create tenant membership")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		common.WriteError(w, r, err, "commit tenant onboarding")
		return
	}
	w.Header().Set("X-Tenant-ID", cart.UUIDString(tenantID))
	common.JSON(w, 201, map[string]any{"data": map[string]any{"id": cart.UUIDString(tenantID), "slug": input.Slug, "name": input.Name, "role": "OWNER"}})
}

// reservedSlugs are subdomains of the platform itself. The slug of a store is its
// subdomain.
var reservedSlugs = map[string]bool{
	"admin": true, "api": true, "app": true, "assets": true, "cdn": true, "mail": true, "media": true, "smtp": true, "static": true, "www": true,
}

func validTenantSlug(value string) bool {
	if len(value) < 2 || len(value) > 63 || reservedSlugs[value] {
		return false
	}
	for i, char := range []byte(value) {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || (char == '-' && i > 0 && i < len(value)-1) {
			continue
		}
		return false
	}
	return true
}

func (h *Handler) ReturnCreate(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.identity(w, r)
	if !ok {
		return
	}
	orderID, err := cart.ToUUID(chi.URLParam(r, "orderId"))
	if err != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "invalid order id", nil)
		return
	}
	var input returnInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || strings.TrimSpace(input.Reason) == "" {
		common.JSONError(w, 400, "BAD_REQUEST", "reason is required", nil)
		return
	}
	if err := errors.Join(common.CheckLength("reason", input.Reason, maxReturnText), common.CheckLength("notes", input.Notes, maxReturnText)); err != nil {
		common.WriteError(w, r, err, "read the return")
		return
	}
	var exists pgtype.UUID
	var orderStatus string
	if err := h.Pool.QueryRow(r.Context(), `SELECT id, status::text FROM orders WHERE id=$1 AND user_id=$2 AND tenant_id=$3`, orderID, userID, tenantID).Scan(&exists, &orderStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, 404, "NOT_FOUND", "order not found", nil)
		} else {
			common.WriteError(w, r, err, "load order")
		}
		return
	}
	if orderStatus != "DELIVERED" && orderStatus != "PAID" && orderStatus != "SHIPPED" {
		common.JSONError(w, 409, "RETURN_NOT_ALLOWED", "order is not eligible for return", nil)
		return
	}
	var id pgtype.UUID
	var status string
	var created time.Time
	var requested dbgen.DomainEvent
	err = pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `INSERT INTO returns(tenant_id,order_id,user_id,reason,notes) VALUES($1,$2,$3,$4,NULLIF($5,'')) RETURNING id,status,created_at`, tenantID, orderID, userID, strings.TrimSpace(input.Reason), strings.TrimSpace(input.Notes)).Scan(&id, &status, &created); err != nil {
			return err
		}
		requested, err = h.recordReturn(r.Context(), tx, tenantID, id, events.TopicReturnRequested, status, nil)
		return err
	})
	if err != nil {
		if strings.Contains(err.Error(), "idx_returns_one_open_per_order") {
			common.JSONError(w, 409, "RETURN_EXISTS", "an active return already exists for this order", nil)
			return
		}
		common.WriteError(w, r, err, "create return")
		return
	}
	h.Events.DispatchLogged(r.Context(), requested)
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": cart.UUIDString(id), "orderId": cart.UUIDString(orderID), "status": status, "reason": input.Reason, "createdAt": created}})
}

// InventoryList handles GET /admin/inventory. Each variant carries its
// stockStatus (in|low|out) against the effective low-stock threshold (product
// override, else the tenant default from settings "inventory", else 5).
// Filters: stockStatus=in|low|out, lowStock=true (alias for stockStatus=low).
func (h *Handler) InventoryList(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("stockStatus")))
	if filter != "" && !catalog.ValidStockStatus(filter) {
		common.JSONError(w, 400, "BAD_REQUEST", "stockStatus must be in, low or out", nil)
		return
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("lowStock")); raw != "" {
		lowStock, err := strconv.ParseBool(raw)
		if err != nil {
			common.JSONError(w, 400, "BAD_REQUEST", "lowStock must be true or false", nil)
			return
		}
		if lowStock {
			if filter != "" && filter != catalog.StockStatusLow {
				common.JSONError(w, 400, "BAD_REQUEST", "lowStock=true conflicts with stockStatus", nil)
				return
			}
			filter = catalog.StockStatusLow
		}
	}
	ctx := r.Context()
	tenantDefault := catalog.DefaultLowStockThreshold
	var rawSetting []byte
	switch err := h.Pool.QueryRow(ctx, `SELECT value FROM tenant_settings WHERE tenant_id=$1 AND key=$2`, tenantID, catalog.InventorySettingsKey).Scan(&rawSetting); {
	case err == nil:
		tenantDefault = catalog.ParseLowStockThreshold(rawSetting)
	case errors.Is(err, pgx.ErrNoRows):
	default:
		common.WriteError(w, r, err, "load inventory settings")
		return
	}
	q, page := dbgen.New(h.Pool), common.OptionalPage(r)
	limit, offset := page.Bounds()
	search, status := common.SearchText(r), pgtype.Text{String: filter, Valid: filter != ""}
	rows, err := q.AdminListInventory(ctx, dbgen.AdminListInventoryParams{
		TenantID: tenantID, DefaultThreshold: tenantDefault, Search: search, StockStatus: status, LimitValue: limit, OffsetValue: offset,
	})
	if err != nil {
		common.WriteError(w, r, err, "list inventory")
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{
			"variantId": cart.UUIDString(row.ID), "productId": cart.UUIDString(row.ProductID), "sku": nullableText(row.Sku), "productTitle": row.Title,
			"price": row.Price, "stock": row.Stock, "stockStatus": row.StockStatus, "lowStockThreshold": row.Threshold,
		})
	}
	h.writePage(w, r, items, page, func() (int64, error) {
		return q.AdminCountInventory(ctx, dbgen.AdminCountInventoryParams{TenantID: tenantID, DefaultThreshold: tenantDefault, Search: search, StockStatus: status})
	})
}

// writePage answers with a list, and with its place in the whole one when the
// request asked for a page.
func (h *Handler) writePage(w http.ResponseWriter, r *http.Request, items any, page common.Page, count func() (int64, error)) {
	body := map[string]any{"data": items}
	if !page.All {
		total, err := count()
		if err != nil {
			common.WriteError(w, r, err, "count the list")
			return
		}
		body["meta"] = page.Meta(total)
	}
	common.JSON(w, http.StatusOK, body)
}

func (h *Handler) InventoryUpdate(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	id, err := cart.ToUUID(chi.URLParam(r, "variantId"))
	if err != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "invalid variant id", nil)
		return
	}
	var input struct {
		Stock *int32 `json:"stock"`
		Delta *int32 `json:"delta"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.WriteError(w, r, common.BodyError(err, "stock or delta is required"), "read stock")
		return
	}
	if input.Stock == nil && input.Delta == nil {
		common.JSONError(w, 400, "BAD_REQUEST", "stock or delta is required", nil)
		return
	}
	if input.Stock != nil && (*input.Stock < 0 || *input.Stock > common.MaxStock) {
		common.JSONError(w, 400, "BAD_REQUEST", "stock must be between 0 and 1000000000", nil)
		return
	}
	ctx := r.Context()
	var oldStock, stock int32
	var productID pgtype.UUID
	var sku pgtype.Text
	var slug string
	// Another change of the product can hold the same rows the other way round.
	err = txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
			// Lock the variant first so the old value reported in the
			// product.stock_changed event is the one this update replaced.
			if err := tx.QueryRow(ctx, `SELECT v.stock,v.product_id,v.sku,p.slug FROM product_variants v JOIN products p ON p.id=v.product_id WHERE v.id=$1 AND p.tenant_id=$2 FOR UPDATE OF v`, id, tenantID).Scan(&oldStock, &productID, &sku, &slug); errors.Is(err, pgx.ErrNoRows) {
				return common.ErrNotFound("variant not found")
			} else if err != nil {
				return err
			}
			if input.Stock != nil {
				stock = *input.Stock
			} else {
				stock = int32(min(max(int64(oldStock)+int64(*input.Delta), 0), common.MaxStock))
			}
			if _, err := tx.Exec(ctx, `UPDATE product_variants v SET stock=$1 FROM products p WHERE v.id=$2 AND p.id=v.product_id AND p.tenant_id=$3`, stock, id, tenantID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE products SET in_stock=EXISTS(SELECT 1 FROM product_variants WHERE product_id=products.id AND stock>0),updated_at=now() WHERE id=$1 AND tenant_id=$2`, productID, tenantID)
			return err
		})
	})
	if err != nil {
		common.WriteError(w, r, err, "update inventory")
		return
	}
	if h.Cache != nil {
		h.Cache.InvalidateProduct(context.WithoutCancel(ctx), slug)
	}
	if h.Events != nil {
		catalog.EmitProductChanges(ctx, h.Events, tenantID, catalog.ChangeSourceSingle, []catalog.ProductChange{{
			ProductID: productID, VariantID: id, Slug: slug, SKU: sku.String,
			Field: catalog.FieldStock, Old: oldStock, New: stock,
		}})
	}
	if h.Alerts != nil {
		h.Alerts.Kick()
	}
	common.JSON(w, 200, map[string]any{"data": map[string]any{"variantId": cart.UUIDString(id), "stock": stock}})
}

func (h *Handler) Customers(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	q, page := dbgen.New(h.Pool), common.OptionalPage(r)
	limit, offset := page.Bounds()
	search := common.SearchText(r)
	rows, err := q.AdminListCustomers(r.Context(), dbgen.AdminListCustomersParams{TenantID: tenantID, Search: search, LimitValue: limit, OffsetValue: offset})
	if err != nil {
		common.WriteError(w, r, err, "list customers")
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{"id": cart.UUIDString(row.ID), "name": row.Name, "email": row.Email, "createdAt": row.CreatedAt.Time})
	}
	h.writePage(w, r, items, page, func() (int64, error) {
		return q.AdminCountOrderingCustomers(r.Context(), dbgen.AdminCountOrderingCustomersParams{TenantID: tenantID, Search: search})
	})
}

func (h *Handler) Tenant(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var id pgtype.UUID
	var slug, name, status string
	var settings []byte
	if err := h.Pool.QueryRow(r.Context(), `SELECT id,slug::text,name,status,metadata FROM tenants WHERE id=$1`, tenantID).Scan(&id, &slug, &name, &status, &settings); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = common.ErrNotFound("tenant not found")
		}
		common.WriteError(w, r, err, "load tenant")
		return
	}
	metadata := any(map[string]any{})
	if role, _ := rbac.RoleFromContext(r.Context()); role.IsStaff() { // notes about the store
		_ = json.Unmarshal(settings, &metadata)
	}
	common.JSON(w, 200, map[string]any{"data": map[string]any{"id": cart.UUIDString(id), "slug": slug, "name": name, "status": status, "metadata": metadata}})
}
func (h *Handler) SettingsGet(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	rows, err := h.Pool.Query(r.Context(), `SELECT key,value FROM tenant_settings WHERE tenant_id=$1 ORDER BY key`, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "load settings")
		return
	}
	defer rows.Close()
	settings := map[string]any{}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			common.WriteError(w, r, err, "read settings")
			return
		}
		var decoded any
		if json.Unmarshal(value, &decoded) == nil {
			settings[key] = decoded
		}
	}
	if err := rows.Err(); err != nil {
		common.WriteError(w, r, err, "load settings")
		return
	}
	common.JSON(w, 200, map[string]any{"data": settings})
}
func (h *Handler) SettingsUpdate(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var settings map[string]json.RawMessage
	if json.NewDecoder(r.Body).Decode(&settings) != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "settings must be an object", nil)
		return
	}
	if raw, ok := settings[catalog.InventorySettingsKey]; ok {
		if err := validateInventorySettings(raw); err != nil {
			common.WriteError(w, r, err, "read settings")
			return
		}
	}
	for key, raw := range settings {
		if err := storefront.ValidateSetting(key, raw); err != nil {
			common.WriteError(w, r, err, "read settings")
			return
		}
	}
	tx, err := h.Pool.Begin(r.Context())
	if err != nil {
		common.WriteError(w, r, err, "begin settings update")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	for key, value := range settings {
		if strings.TrimSpace(key) == "" {
			continue
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO tenant_settings(tenant_id,key,value,updated_at) VALUES($1,$2,$3,now()) ON CONFLICT(tenant_id,key) DO UPDATE SET value=EXCLUDED.value,updated_at=now()`, tenantID, key, []byte(value)); err != nil {
			common.WriteError(w, r, err, "save settings")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		common.WriteError(w, r, err, "commit settings")
		return
	}
	h.SettingsGet(w, r)
}
func (h *Handler) Onboarding(w http.ResponseWriter, r *http.Request) {
	tenantID, _, ok := h.identity(w, r)
	if !ok {
		return
	}
	var input map[string]json.RawMessage
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "onboarding payload must be an object", nil)
		return
	}
	if input == nil {
		input = map[string]json.RawMessage{}
	}
	input["completed"] = json.RawMessage(`true`)
	body, _ := json.Marshal(input)
	_, err := h.Pool.Exec(r.Context(), `INSERT INTO tenant_settings(tenant_id,key,value,updated_at) VALUES($1,'onboarding',$2,now()) ON CONFLICT(tenant_id,key) DO UPDATE SET value=EXCLUDED.value,updated_at=now()`, tenantID, body)
	if err != nil {
		common.WriteError(w, r, err, "save onboarding")
		return
	}
	common.JSON(w, 200, map[string]any{"data": map[string]any{"completed": true, "settings": input}})
}

func (h *Handler) identity(w http.ResponseWriter, r *http.Request) (pgtype.UUID, pgtype.UUID, bool) {
	if h == nil || h.Pool == nil {
		common.JSONError(w, 500, "INTERNAL", "platform service not configured", nil)
		return pgtype.UUID{}, pgtype.UUID{}, false
	}
	tenantID, hasTenant := tenant.FromContext(r.Context())
	userID, hasUser := common.UserID(r.Context())
	if !hasTenant || !hasUser {
		common.JSONError(w, 401, "UNAUTHORIZED", "authentication and tenant are required", nil)
		return pgtype.UUID{}, pgtype.UUID{}, false
	}
	tID, err := cart.ToUUID(tenantID)
	if err != nil {
		common.JSONError(w, 400, "BAD_REQUEST", "invalid tenant id", nil)
		return pgtype.UUID{}, pgtype.UUID{}, false
	}
	uID, err := cart.ToUUID(userID)
	if err != nil {
		common.JSONError(w, 401, "UNAUTHORIZED", "invalid user id", nil)
		return pgtype.UUID{}, pgtype.UUID{}, false
	}
	return tID, uID, true
}
func nullableText(value pgtype.Text) any {
	if value.Valid {
		return value.String
	}
	return nil
}

// validateInventorySettings checks the "inventory" settings document:
// {"lowStockThreshold": integer 0..1000000}. Other keys are kept as sent.
func validateInventorySettings(raw json.RawMessage) error {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return common.ErrBadRequest("inventory must be an object")
	}
	if raw, ok := doc["lowStockAlerts"]; ok {
		var on bool
		if err := json.Unmarshal(raw, &on); err != nil || string(raw) == "null" {
			return common.ErrBadRequest("inventory.lowStockAlerts must be true or false")
		}
	}
	value, ok := doc["lowStockThreshold"]
	if !ok {
		return nil
	}
	var threshold float64
	if err := json.Unmarshal(value, &threshold); err != nil || threshold != float64(int64(threshold)) || !catalog.ValidLowStockThreshold(int64(threshold)) {
		return common.ErrBadRequest(fmt.Sprintf("inventory.lowStockThreshold must be an integer between 0 and %d", catalog.MaxLowStockThreshold))
	}
	return nil
}
