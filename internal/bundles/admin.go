// Package bundles lets staff manage bundles and quantity prices. What they do to a
// cart is in internal/cart (Pricer).
package bundles

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
)

const (
	maxName    = 120
	minItems   = 2
	maxItems   = 10
	maxItemQty = 99
	maxPrice   = 1_000_000_000_000
	maxTiers   = 10
	maxTierQty = 10_000
	maxLimit   = 100
)

// Handler serves /admin/bundles and /admin/products/{id}/price-tiers. The routes
// check the permission first.
type Handler struct {
	Q    *dbgen.Queries
	Pool *pgxpool.Pool
}

type item struct {
	ProductID string `json:"productId"`
	VariantID string `json:"variantId"`
	SKU       string `json:"sku"`
	Title     string `json:"title"`
	Slug      string `json:"slug"`
	Qty       int32  `json:"qty"`
	UnitPrice int64  `json:"unitPrice"`
	Stock     int32  `json:"stock"`
	Published bool   `json:"published"`
}

type bundle struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Price     int64      `json:"price"`
	Savings   int64      `json:"savings"`
	Active    bool       `json:"active"`
	StartsAt  *time.Time `json:"startsAt"`
	EndsAt    *time.Time `json:"endsAt"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	Items     []item     `json:"items"`
}

type itemInput struct {
	VariantID string `json:"variantId"`
	Qty       int32  `json:"qty"`
}

// input is the body of a create, and of an update where absent fields stay as they
// are. A null time removes the limit.
type input struct {
	Name     *string         `json:"name"`
	Price    *int64          `json:"price"`
	Active   *bool           `json:"active"`
	StartsAt json.RawMessage `json:"startsAt"`
	EndsAt   json.RawMessage `json:"endsAt"`
	Items    *[]itemInput    `json:"items"`
}

func errNotFound() error { return common.ErrNotFound("bundle not found") }

// List handles GET /admin/bundles.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	tenant, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), "list bundles")
		return
	}
	page, limit := common.ParsePagination(r, 20)
	limit = min(limit, maxLimit)
	page = min(page, 1_000_000)
	rows, err := h.Q.AdminListBundles(r.Context(), dbgen.AdminListBundlesParams{TenantID: tenant, LimitValue: int32(limit), OffsetValue: int32((page - 1) * limit)})
	var total int64
	list := make([]bundle, 0, len(rows))
	for _, row := range rows {
		total = row.Total
		list = append(list, newBundle(dbgen.AdminGetBundleRow{
			ID: row.ID, Name: row.Name, Price: row.Price, Active: row.Active, StartsAt: row.StartsAt, EndsAt: row.EndsAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		}))
	}
	if err == nil {
		err = fillItems(r.Context(), h.Q, tenant, list)
	}
	if err != nil {
		common.WriteError(w, r, err, "list bundles")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": list, "meta": map[string]any{"page": page, "limit": limit, "total": total}})
}

// Get handles GET /admin/bundles/{id}.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	tenant, id, err := target(r)
	var b bundle
	if err == nil {
		b, err = load(r.Context(), h.Q, tenant, id)
	}
	answer(w, r, http.StatusOK, b, err, "load bundle")
}

// Create handles POST /admin/bundles.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	tenant, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), "create bundle")
		return
	}
	var in input
	err := common.DecodeJSON(r, &in)
	switch {
	case err != nil:
	case in.Name == nil:
		err = common.ErrValidation("name", "name is required")
	case in.Price == nil:
		err = common.ErrValidation("price", "price is required")
	case in.Items == nil:
		err = common.ErrValidation("items", "items are required")
	}
	var out bundle
	if err == nil {
		err = h.inTx(r.Context(), func(q *dbgen.Queries) error {
			row := dbgen.AdminGetBundleRow{Active: true}
			if err := in.applyTo(&row); err != nil {
				return err
			}
			id, err := q.AdminCreateBundle(r.Context(), dbgen.AdminCreateBundleParams{
				TenantID: tenant, Name: row.Name, Price: row.Price, Active: row.Active, StartsAt: row.StartsAt, EndsAt: row.EndsAt,
			})
			if err != nil {
				return err
			}
			out, err = finish(r.Context(), q, tenant, id, in.Items)
			return err
		})
	}
	answer(w, r, http.StatusCreated, out, err, "create bundle")
}

// Update handles PATCH /admin/bundles/{id}.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	tenant, id, err := target(r)
	var in input
	if err == nil {
		err = common.DecodeJSON(r, &in)
	}
	var out bundle
	if err == nil {
		err = h.inTx(r.Context(), func(q *dbgen.Queries) error {
			locked, err := q.AdminLockBundle(r.Context(), dbgen.AdminLockBundleParams{ID: id, TenantID: tenant})
			if errors.Is(err, pgx.ErrNoRows) {
				return errNotFound()
			}
			if err != nil {
				return err
			}
			row := dbgen.AdminGetBundleRow(locked)
			if err := in.applyTo(&row); err != nil {
				return err
			}
			if err := q.AdminUpdateBundle(r.Context(), dbgen.AdminUpdateBundleParams{
				ID: id, TenantID: tenant, Name: row.Name, Price: row.Price, Active: row.Active, StartsAt: row.StartsAt, EndsAt: row.EndsAt,
			}); err != nil {
				return err
			}
			out, err = finish(r.Context(), q, tenant, id, in.Items)
			return err
		})
	}
	answer(w, r, http.StatusOK, out, err, "update bundle")
}

// Delete handles DELETE /admin/bundles/{id}. Orders keep what the bundle saved.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	tenant, id, err := target(r)
	if err == nil {
		var n int64
		n, err = h.Q.AdminDeleteBundle(r.Context(), dbgen.AdminDeleteBundleParams{ID: id, TenantID: tenant})
		if err == nil && n == 0 {
			err = errNotFound()
		}
	}
	if err != nil {
		common.WriteError(w, r, err, "delete bundle")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) inTx(ctx context.Context, run func(*dbgen.Queries) error) error {
	return txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error { return run(h.Q.WithTx(tx)) })
	})
}

func target(r *http.Request) (tenant, id pgtype.UUID, err error) {
	tenant, ok := common.TenantUUID(r)
	if !ok {
		return tenant, id, common.ErrMissingTenant()
	}
	if id, ok = common.ParseUUID(chi.URLParam(r, "id")); !ok {
		return tenant, id, common.ErrBadRequest("invalid id")
	}
	return tenant, id, nil
}

func answer(w http.ResponseWriter, r *http.Request, status int, data any, err error, action string) {
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, status, map[string]any{"data": data})
}

// applyTo checks the input and puts it into the row.
func (in input) applyTo(row *dbgen.AdminGetBundleRow) error {
	if in.Name != nil {
		row.Name = strings.TrimSpace(*in.Name)
	}
	if in.Price != nil {
		row.Price = *in.Price
	}
	if in.Active != nil {
		row.Active = *in.Active
	}
	for field, change := range map[string]struct {
		raw json.RawMessage
		to  *pgtype.Timestamptz
	}{"startsAt": {in.StartsAt, &row.StartsAt}, "endsAt": {in.EndsAt, &row.EndsAt}} {
		if change.raw == nil {
			continue
		}
		var at *time.Time
		if err := json.Unmarshal(change.raw, &at); err != nil {
			return common.ErrValidation(field, field+" must be an RFC 3339 time with a timezone, or null")
		}
		*change.to = pgtype.Timestamptz{}
		if at != nil {
			*change.to = pgtype.Timestamptz{Time: *at, Valid: true}
		}
	}
	switch {
	case row.Name == "" || utf8.RuneCountInString(row.Name) > maxName:
		return common.ErrValidation("name", "name must have 1 to 120 characters")
	case row.Price <= 0 || row.Price > maxPrice:
		return common.ErrValidation("price", "price must be positive")
	case row.StartsAt.Valid && row.EndsAt.Valid && !row.EndsAt.Time.After(row.StartsAt.Time):
		return common.ErrValidation("endsAt", "endsAt must be after startsAt")
	}
	return nil
}

// finish writes the items, when they were sent, and returns the bundle. It refuses a
// bundle that saves nothing at the prices of today.
func finish(ctx context.Context, q *dbgen.Queries, tenant, id pgtype.UUID, items *[]itemInput) (bundle, error) {
	if items != nil {
		if err := writeItems(ctx, q, tenant, id, *items); err != nil {
			return bundle{}, err
		}
	}
	b, err := load(ctx, q, tenant, id)
	if err != nil {
		return b, err
	}
	if b.Savings <= 0 {
		return b, common.ErrValidation("price", "price must be lower than the sum of the items")
	}
	return b, nil
}

func writeItems(ctx context.Context, q *dbgen.Queries, tenant, id pgtype.UUID, items []itemInput) error {
	if len(items) < minItems || len(items) > maxItems {
		return common.ErrValidation("items", "a bundle has 2 to 10 items")
	}
	if err := q.AdminClearBundleItems(ctx, dbgen.AdminClearBundleItemsParams{BundleID: id, TenantID: tenant}); err != nil {
		return err
	}
	seen := map[pgtype.UUID]bool{}
	for position, in := range items {
		variant, ok := common.ParseUUID(in.VariantID)
		switch {
		case !ok:
			return common.ErrValidation("items", "variantId must be an id")
		case seen[variant]:
			return common.ErrValidation("items", "a variant can be in a bundle once")
		case in.Qty < 1 || in.Qty > maxItemQty:
			return common.ErrValidation("items", "qty must be between 1 and 99")
		}
		seen[variant] = true
		n, err := q.AdminAddBundleItem(ctx, dbgen.AdminAddBundleItemParams{BundleID: id, TenantID: tenant, VariantID: variant, Qty: in.Qty, Position: int32(position)})
		if err != nil {
			return err
		}
		if n == 0 {
			return common.ErrValidation("items", "unknown variant")
		}
	}
	return nil
}

func load(ctx context.Context, q *dbgen.Queries, tenant, id pgtype.UUID) (bundle, error) {
	row, err := q.AdminGetBundle(ctx, dbgen.AdminGetBundleParams{ID: id, TenantID: tenant})
	if errors.Is(err, pgx.ErrNoRows) {
		return bundle{}, errNotFound()
	}
	if err != nil {
		return bundle{}, err
	}
	list := []bundle{newBundle(row)}
	err = fillItems(ctx, q, tenant, list)
	return list[0], err
}

func newBundle(row dbgen.AdminGetBundleRow) bundle {
	b := bundle{ID: row.ID.String(), Name: row.Name, Price: row.Price, Active: row.Active, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time, Items: []item{}}
	if row.StartsAt.Valid {
		b.StartsAt = &row.StartsAt.Time
	}
	if row.EndsAt.Valid {
		b.EndsAt = &row.EndsAt.Time
	}
	return b
}

// fillItems adds the items and what a bundle saves at the prices of today.
func fillItems(ctx context.Context, q *dbgen.Queries, tenant pgtype.UUID, list []bundle) error {
	ids, byID := make([]pgtype.UUID, 0, len(list)), map[string]*bundle{}
	for i := range list {
		id, _ := common.ParseUUID(list[i].ID)
		ids, byID[list[i].ID] = append(ids, id), &list[i]
		list[i].Savings = -list[i].Price
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.AdminListBundleItems(ctx, dbgen.AdminListBundleItemsParams{TenantID: tenant, BundleIds: ids})
	if err != nil {
		return err
	}
	for _, row := range rows {
		b := byID[row.BundleID.String()]
		b.Items = append(b.Items, item{
			ProductID: row.ProductID.String(), VariantID: row.VariantID.String(), SKU: row.Sku.String, Title: row.Title, Slug: row.Slug,
			Qty: row.Qty, UnitPrice: row.Price, Stock: row.Stock, Published: row.Status == "published",
		})
		b.Savings += int64(row.Qty) * row.Price
	}
	for i := range list {
		list[i].Savings = max(list[i].Savings, 0)
	}
	return nil
}
