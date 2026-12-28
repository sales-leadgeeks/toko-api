package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
)

// CatalogHandler serves admin product, category, and brand management, plus
// the catalog operations (bulk updates, CSV export/import).
type CatalogHandler struct {
	Q     dbgen.Querier
	Cache *catalog.Cache
	// Alerts, when set, is kicked after stock or price writes so the alerts
	// runner drains the outbox promptly. Kick never blocks.
	Alerts AlertKicker
	// Pool runs the transactional catalog operations (bulk, import). Optional:
	// without it those endpoints answer 500 after validating the request.
	Pool TxBeginner
	// Events publishes product.* domain events. Optional.
	Events *events.Bus
	// AuditEnabled turns on the explicit per-operation audit rows written by
	// bulk and import (never sampled).
	AuditEnabled bool
	// ExportBatchSize is the number of products fetched per export page
	// (default 500). Tests lower it to exercise page boundaries.
	ExportBatchSize int
}

// AlertKicker wakes the background alerts runner (alerts.Runner).
type AlertKicker interface {
	Kick()
}

func (h *CatalogHandler) kickAlerts() {
	if h.Alerts != nil {
		h.Alerts.Kick()
	}
}

type productDTO struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Slug         string   `json:"slug"`
	Status       string   `json:"status"`
	Price        int64    `json:"price"`
	CompareAt    *int64   `json:"compareAt,omitempty"`
	InStock      bool     `json:"inStock"`
	Stock        int32    `json:"stock"`
	Thumbnail    *string  `json:"thumbnail,omitempty"`
	Badges       []string `json:"badges"`
	Description  *string  `json:"description,omitempty"`
	CategoryID   *string  `json:"categoryId,omitempty"`
	CategoryName *string  `json:"categoryName,omitempty"`
	BrandID      *string  `json:"brandId,omitempty"`
	BrandName    *string  `json:"brandName,omitempty"`
	VariantCount int32    `json:"variantCount"`
	SKU          *string  `json:"sku,omitempty"`
	StockStatus  string   `json:"stockStatus"`
	// LowStockThreshold is the product override; null means the tenant default.
	LowStockThreshold *int32 `json:"lowStockThreshold"`
	CreatedAt         string `json:"createdAt"`
	UpdatedAt         string `json:"updatedAt"`
}

type productImageDTO struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	SortOrder int32  `json:"sortOrder"`
}

type productSpecDTO struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type productVariantDTO struct {
	ID         string          `json:"id"`
	SKU        *string         `json:"sku,omitempty"`
	Price      int64           `json:"price"`
	Stock      int32           `json:"stock"`
	Attributes json.RawMessage `json:"attributes"`
	// WeightGram is the variant's own weight; null means the product's.
	WeightGram *int32 `json:"weightGram"`
}

type productDetailDTO struct {
	productDTO
	// WeightGram is the shipping weight of one unit; null means the store default.
	WeightGram *int32              `json:"weightGram"`
	Images     []productImageDTO   `json:"images"`
	Specs      []productSpecDTO    `json:"specs"`
	Variants   []productVariantDTO `json:"variants"`
}

type variantPayload struct {
	ID    *string `json:"id"`
	SKU   *string `json:"sku"`
	Price *int64  `json:"price"`
	Stock *int32  `json:"stock"`
	// StockBaseline is the stock the sender saw. Without it the server has to guess
	// whether a stock is meant or only repeated from a form (keepsSales).
	StockBaseline *int32          `json:"stockBaseline"`
	Attributes    json.RawMessage `json:"attributes"`
	// WeightGram: null clears it, a missing key leaves it unchanged.
	WeightGram weightField `json:"weightGram"`
}

// maxProductParts is the most variants, images or specs of one product.
const maxProductParts = 500

// validateVariants refuses prices and stocks below zero or out of range, and endless lists.
func (p productPayload) validateVariants() error {
	for field, count := range map[string]int{"variants": len(p.Variants), "images": len(p.Images), "specs": len(p.Specs)} {
		if count > maxProductParts {
			return common.ErrValidation(field, fmt.Sprintf("a product can have at most %d %s", maxProductParts, field))
		}
	}
	const tooDear = "a price can be at most 1000000000000"
	if p.Price != nil && *p.Price > common.MaxPrice {
		return common.ErrValidation("price", tooDear)
	}
	if p.CompareAt != nil && *p.CompareAt > common.MaxPrice {
		return common.ErrValidation("compareAt", tooDear)
	}
	for i, v := range p.Variants {
		if v.Price != nil && *v.Price < 0 {
			return common.ErrValidation(fmt.Sprintf("variants.%d.price", i), "price must be zero or greater")
		}
		if v.Price != nil && *v.Price > common.MaxPrice {
			return common.ErrValidation(fmt.Sprintf("variants.%d.price", i), tooDear)
		}
		if v.Stock != nil && *v.Stock < 0 {
			return common.ErrValidation(fmt.Sprintf("variants.%d.stock", i), "stock must be zero or greater")
		}
		if v.Stock != nil && *v.Stock > common.MaxStock {
			return common.ErrValidation(fmt.Sprintf("variants.%d.stock", i), "stock can be at most 1000000000")
		}
	}
	return nil
}

// withoutRepeatedPrices leaves out the prices of variants that were sent unchanged when the
// product gets a new price: the product form always sends them, and the variants that cost
// the same as the product follow it. When another variant was given a new price in the same
// form, nobody can tell which of the two is meant for those, so staff have to say.
func withoutRepeatedPrices(sent []variantPayload, before []dbgen.ProductVariant, oldPrice int64) ([]variantPayload, error) {
	stored := make(map[pgtype.UUID]int64, len(before))
	for _, b := range before {
		stored[b.ID] = b.Price
	}
	variants := slices.Clone(sent)
	changed, following := false, false
	for i, v := range sent {
		if v.ID == nil || v.Price == nil {
			continue
		}
		id, _ := common.ParseUUID(*v.ID)
		if price, ok := stored[id]; !ok || price != *v.Price {
			changed = true
			continue
		}
		following = following || *v.Price == oldPrice
		variants[i].Price = nil
	}
	if changed && following {
		return nil, &common.AppError{
			HTTPStatus: http.StatusConflict, Code: "PRICE_UNCLEAR",
			Message: "the product and a variant got new prices while other variants still have the old one: save the price of the product first, then those of the variants",
		}
	}
	return variants, nil
}

func (v variantPayload) lockOrder() string {
	if v.ID == nil || strings.TrimSpace(*v.ID) == "" {
		return "~" // after every id
	}
	return strings.ToLower(strings.TrimSpace(*v.ID))
}

type productPayload struct {
	Title       *string          `json:"title"`
	Slug        *string          `json:"slug"`
	Price       *int64           `json:"price"`
	CompareAt   *int64           `json:"compareAt"`
	InStock     *bool            `json:"inStock"`
	Thumbnail   *string          `json:"thumbnail"`
	Badges      []string         `json:"badges"`
	Description *string          `json:"description"`
	CategoryID  *string          `json:"categoryId"`
	BrandID     *string          `json:"brandId"`
	Images      []string         `json:"images"`
	Specs       []productSpecDTO `json:"specs"`
	Variants    []variantPayload `json:"variants"`
	Status      *string          `json:"status"`
	// LowStockThreshold: present-and-null clears the override on PATCH.
	LowStockThreshold *int64 `json:"lowStockThreshold"`
	// WeightGram: null clears it, a missing key leaves it unchanged.
	WeightGram weightField `json:"weightGram"`
	// fieldsPresent records which optional keys the client actually sent so
	// partial updates can distinguish "clear this" from "leave unchanged".
	fieldsPresent map[string]bool
}

func decodeProductPayload(r *http.Request) (productPayload, error) {
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		return productPayload{}, err
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		return productPayload{}, err
	}
	var payload productPayload
	if err := json.Unmarshal(buf, &payload); err != nil {
		return productPayload{}, err
	}
	payload.fieldsPresent = make(map[string]bool, len(raw))
	for key := range raw {
		payload.fieldsPresent[key] = true
	}
	return payload, nil
}

func (p productPayload) has(field string) bool {
	if p.fieldsPresent == nil {
		return false
	}
	return p.fieldsPresent[field]
}

// ListProducts handles GET /api/v1/admin/products.
func (h *CatalogHandler) ListProducts(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	page, limit, offset := parseListQuery(r)
	filters, sort, err := parseProductListFilters(r)
	if err != nil {
		common.WriteError(w, r, err, "read filters")
		return
	}

	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	threshold, err := catalog.ResolveTenantLowStockThreshold(ctx, h.Q, tenantID)
	if err != nil {
		common.WriteError(w, r, err, "load inventory settings")
		return
	}
	total, err := h.Q.AdminCountProducts(ctx, dbgen.AdminCountProductsParams{
		TenantID:         tenantID,
		Search:           filters.Search,
		CategorySlug:     filters.Category,
		BrandSlug:        filters.Brand,
		InStock:          filters.InStock,
		Status:           filters.Status,
		StockStatus:      filters.StockStatus,
		DefaultThreshold: threshold,
	})
	if err != nil {
		common.WriteError(w, r, err, "count products")
		return
	}
	rows, err := h.Q.AdminListProducts(ctx, dbgen.AdminListProductsParams{
		TenantID:         tenantID,
		Search:           filters.Search,
		CategorySlug:     filters.Category,
		BrandSlug:        filters.Brand,
		InStock:          filters.InStock,
		Status:           filters.Status,
		StockStatus:      filters.StockStatus,
		DefaultThreshold: threshold,
		Sort:             sort,
		LimitValue:       int32(limit),
		OffsetValue:      int32(offset),
	})
	if err != nil {
		common.WriteError(w, r, err, "list products")
		return
	}
	items := make([]productDTO, 0, len(rows))
	for _, row := range rows {
		items = append(items, productDTO{
			ID:           uuidString(row.ID),
			Title:        row.Title,
			Slug:         row.Slug,
			Status:       row.Status,
			Price:        row.Price,
			CompareAt:    nullableInt64(row.CompareAt),
			InStock:      row.InStock,
			Stock:        row.TotalStock,
			Thumbnail:    nullableString(row.Thumbnail),
			Badges:       normalizeBadges(row.Badges),
			Description:  nullableString(row.Description),
			CategoryID:   nullableUUID(row.CategoryID),
			CategoryName: nullableString(row.CategoryName),
			BrandID:      nullableUUID(row.BrandID),
			BrandName:    nullableString(row.BrandName),
			VariantCount: row.VariantCount,
			SKU:          nullableString(pgtype.Text{String: row.PrimarySku, Valid: row.PrimarySku != ""}),
			StockStatus:  row.StockStatus,

			LowStockThreshold: nullableInt32(row.LowStockThreshold),
			CreatedAt:         timestamp(row.CreatedAt).UTC().Format(timeLayout),
			UpdatedAt:         timestamp(row.UpdatedAt).UTC().Format(timeLayout),
		})
	}
	writePaginated(w, items, page, limit, total)
}

// GetProduct handles GET /api/v1/admin/products/{id}.
func (h *CatalogHandler) GetProduct(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	ctx := r.Context()
	id, err := h.resolveProductID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		common.WriteError(w, r, err, "find product")
		return
	}
	row, err := h.Q.AdminGetProduct(ctx, dbgen.AdminGetProductParams{ID: id, TenantID: tenantIDFromContext(ctx)})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "product not found", nil)
			return
		}
		common.WriteError(w, r, err, "load product")
		return
	}
	images, err := h.Q.ListImagesByProduct(ctx, id)
	if err != nil {
		common.WriteError(w, r, err, "load images")
		return
	}
	specs, err := h.Q.ListSpecsByProduct(ctx, id)
	if err != nil {
		common.WriteError(w, r, err, "load specs")
		return
	}
	variants, err := h.Q.ListVariantsByProduct(ctx, id)
	if err != nil {
		common.WriteError(w, r, err, "load variants")
		return
	}
	threshold, err := catalog.ResolveTenantLowStockThreshold(ctx, h.Q, tenantIDFromContext(ctx))
	if err != nil {
		common.WriteError(w, r, err, "load inventory settings")
		return
	}

	detail := productDetailDTO{
		productDTO: productDTO{
			ID:           uuidString(row.ID),
			Title:        row.Title,
			Slug:         row.Slug,
			Status:       row.Status,
			Price:        row.Price,
			CompareAt:    nullableInt64(row.CompareAt),
			InStock:      row.InStock,
			Stock:        row.TotalStock,
			Thumbnail:    nullableString(row.Thumbnail),
			Badges:       normalizeBadges(row.Badges),
			Description:  nullableString(row.Description),
			CategoryID:   nullableUUID(row.CategoryID),
			CategoryName: nullableString(row.CategoryName),
			BrandID:      nullableUUID(row.BrandID),
			BrandName:    nullableString(row.BrandName),
			VariantCount: int32(len(variants)),
			StockStatus: catalog.StockStatus(int32(len(variants)), row.TotalStock,
				catalog.EffectiveThreshold(row.LowStockThreshold, threshold), row.InStock),
			LowStockThreshold: nullableInt32(row.LowStockThreshold),
			CreatedAt:         timestamp(row.CreatedAt).UTC().Format(timeLayout),
			UpdatedAt:         timestamp(row.UpdatedAt).UTC().Format(timeLayout),
		},
		WeightGram: nullableInt32(row.WeightGram),

		Images:   make([]productImageDTO, 0, len(images)),
		Specs:    make([]productSpecDTO, 0, len(specs)),
		Variants: make([]productVariantDTO, 0, len(variants)),
	}
	for _, img := range images {
		detail.Images = append(detail.Images, productImageDTO{
			ID:        uuidString(img.ID),
			URL:       img.Url,
			SortOrder: img.SortOrder,
		})
	}
	for _, spec := range specs {
		detail.Specs = append(detail.Specs, productSpecDTO{Key: spec.Key, Value: spec.Value})
	}
	for _, variant := range variants {
		detail.Variants = append(detail.Variants, productVariantDTO{
			ID:         uuidString(variant.ID),
			SKU:        nullableString(variant.Sku),
			Price:      variant.Price,
			Stock:      variant.Stock,
			Attributes: rawJSON(variant.Attributes),
			WeightGram: nullableInt32(variant.WeightGram),
		})
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": detail})
}

// CreateProduct handles POST /api/v1/admin/products.
func (h *CatalogHandler) CreateProduct(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	payload, err := decodeProductPayload(r)
	if err != nil {
		common.WriteError(w, r, common.BodyError(err, "invalid payload"), "read product")
		return
	}
	title := strings.TrimSpace(derefString(payload.Title))
	if title == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "title is required", nil)
		return
	}
	if payload.Price == nil || *payload.Price < 0 {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "price must be zero or greater", nil)
		return
	}
	slug := slugify(derefString(payload.Slug))
	if slug == "" {
		slug = slugify(title)
	}
	if slug == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "slug could not be derived from title", nil)
		return
	}
	brandID, err := optionalUUID(payload.BrandID)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid brandId", nil)
		return
	}
	categoryID, err := optionalUUID(payload.CategoryID)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid categoryId", nil)
		return
	}
	inStock := true
	if payload.InStock != nil {
		inStock = *payload.InStock
	}
	status := productStatusPublished
	if payload.Status != nil {
		parsed, err := parseProductStatus(*payload.Status)
		if err != nil || !parsed.Valid {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "status must be draft, published or archived", nil)
			return
		}
		status = parsed.String
	}
	threshold, err := payloadLowStockThreshold(payload)
	if err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}
	if err := payload.validateWeights(); err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}
	if err := payload.validateVariants(); err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}

	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	if !h.catalogRefsOwned(w, r, tenantID, brandID, categoryID) {
		return
	}
	created := dbgen.AdminCreateProductParams{
		Title:       title,
		Slug:        slug,
		BrandID:     brandID,
		CategoryID:  categoryID,
		Price:       *payload.Price,
		CompareAt:   optionalInt64(payload.CompareAt),
		InStock:     inStock,
		Thumbnail:   optionalText(payload.Thumbnail),
		Badges:      normalizeBadges(payload.Badges),
		Description: optionalText(payload.Description),
		TenantID:    tenantID,
		Status:      status,

		LowStockThreshold: threshold,
		WeightGram:        payload.WeightGram.value,
	}
	var id pgtype.UUID
	err = h.inTx(ctx, func(q dbgen.Querier) (err error) {
		if id, err = q.AdminCreateProduct(ctx, created); err != nil {
			return productWriteError(err)
		}
		return writeChildRows(ctx, q, id, payload, true, created.Price)
	})
	if err != nil {
		common.WriteError(w, r, err, "create product")
		return
	}
	h.invalidate(ctx, slug)
	common.JSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": uuidString(id), "slug": slug}})
}

// UpdateProduct handles PATCH /api/v1/admin/products/{id}.
func (h *CatalogHandler) UpdateProduct(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	id, err := h.resolveProductID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		common.WriteError(w, r, err, "find product")
		return
	}
	existing, err := h.Q.AdminGetProduct(ctx, dbgen.AdminGetProductParams{ID: id, TenantID: tenantID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "product not found", nil)
			return
		}
		common.WriteError(w, r, err, "load product")
		return
	}
	payload, err := decodeProductPayload(r)
	if err != nil {
		common.WriteError(w, r, common.BodyError(err, "invalid payload"), "read product")
		return
	}
	brandID, err := optionalUUID(payload.BrandID)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid brandId", nil)
		return
	}
	categoryID, err := optionalUUID(payload.CategoryID)
	if err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid categoryId", nil)
		return
	}
	var status pgtype.Text
	if payload.has("status") {
		if payload.Status == nil {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "status must be draft, published or archived", nil)
			return
		}
		status, err = parseProductStatus(*payload.Status)
		if err != nil || !status.Valid {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "status must be draft, published or archived", nil)
			return
		}
	}
	threshold, err := payloadLowStockThreshold(payload)
	if err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}
	if err := payload.validateWeights(); err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}
	if err := payload.validateVariants(); err != nil {
		common.WriteError(w, r, err, "read product")
		return
	}
	if payload.Price != nil && *payload.Price < 0 {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "price must be zero or greater", nil)
		return
	}
	var checkBrand, checkCategory pgtype.UUID
	if payload.has("brandId") {
		checkBrand = brandID
	}
	if payload.has("categoryId") {
		checkCategory = categoryID
	}
	if !h.catalogRefsOwned(w, r, tenantID, checkBrand, checkCategory) {
		return
	}
	var slug pgtype.Text
	if payload.has("slug") {
		normalized := slugify(derefString(payload.Slug))
		if normalized == "" {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "slug cannot be empty", nil)
			return
		}
		slug = pgtype.Text{String: normalized, Valid: true}
	}
	params := dbgen.AdminUpdateProductParams{
		Title:          optionalText(payload.Title),
		SetBrand:       payload.has("brandId"),
		BrandID:        brandID,
		SetCategory:    payload.has("categoryId"),
		CategoryID:     categoryID,
		Price:          optionalInt64(payload.Price),
		SetCompareAt:   payload.has("compareAt"),
		CompareAt:      optionalInt64(payload.CompareAt),
		InStock:        optionalBool(payload.InStock),
		SetThumbnail:   payload.has("thumbnail"),
		Thumbnail:      optionalText(payload.Thumbnail),
		SetBadges:      payload.has("badges"),
		Badges:         normalizeBadges(payload.Badges),
		SetDescription: payload.has("description"),
		Description:    optionalText(payload.Description),
		Status:         status,
		ID:             id,
		TenantID:       tenantID,

		SetLowStockThreshold: payload.has("lowStockThreshold"),
		LowStockThreshold:    threshold,
		SetWeightGram:        payload.WeightGram.set,
		WeightGram:           payload.WeightGram.value,
	}
	var oldVariants, newVariants []dbgen.ProductVariant
	err = h.inTx(ctx, func(q dbgen.Querier) (err error) {
		// Another change of the price waits here, so the old one is the one that variants
		// follow.
		if existing.Price, err = q.AdminLockProductPrice(ctx, dbgen.AdminLockProductPriceParams{ID: id, TenantID: tenantID}); err != nil {
			return productWriteError(err)
		}
		price, saved := existing.Price, payload
		if payload.Price != nil {
			price = *payload.Price
		}
		repriced := price != existing.Price
		if len(payload.Variants) > 0 || repriced {
			if oldVariants, err = q.ListVariantsByProduct(ctx, id); err != nil {
				return fmt.Errorf("load variants: %w", err)
			}
		}
		if repriced {
			if saved.Variants, err = withoutRepeatedPrices(payload.Variants, oldVariants, existing.Price); err != nil {
				return err
			}
		}
		if _, err := q.AdminUpdateProduct(ctx, params); err != nil {
			return productWriteError(err)
		}
		if slug.Valid {
			if err := q.AdminSetProductSlug(ctx, dbgen.AdminSetProductSlugParams{ID: id, TenantID: tenantID, Slug: slug.String}); err != nil {
				return productWriteError(err)
			}
		}
		if repriced {
			if err := q.AdminFollowProductPrice(ctx, dbgen.AdminFollowProductPriceParams{ProductID: id, TenantID: tenantID, OldPrice: existing.Price, NewPrice: price}); err != nil {
				return fmt.Errorf("update variant prices: %w", err)
			}
		}
		if err := writeChildRows(ctx, q, id, saved, false, price); err != nil || len(oldVariants) == 0 {
			return err
		}
		newVariants, err = q.ListVariantsByProduct(ctx, id)
		return err
	})
	if err != nil {
		common.WriteError(w, r, err, "update product")
		return
	}
	newSlug := existing.Slug
	if slug.Valid {
		newSlug = slug.String
	}
	changes := productUpdateChanges(existing, params, newSlug)
	changes = append(changes, variantChanges(id, newSlug, oldVariants, newVariants)...)
	h.afterProductChanges(ctx, catalog.ChangeSourceSingle, changes, existing.Slug, newSlug)
	w.WriteHeader(http.StatusNoContent)
}

// DeleteProduct handles DELETE /api/v1/admin/products/{id}.
func (h *CatalogHandler) DeleteProduct(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	id, err := h.resolveProductID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		common.WriteError(w, r, err, "find product")
		return
	}
	existing, err := h.Q.AdminGetProduct(ctx, dbgen.AdminGetProductParams{ID: id, TenantID: tenantID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		common.WriteError(w, r, err, "load product")
		return
	}
	affected, err := h.Q.AdminDeleteProduct(ctx, dbgen.AdminDeleteProductParams{ID: id, TenantID: tenantID})
	if err != nil {
		if isForeignKeyViolation(err) {
			common.JSONError(w, http.StatusConflict, "CONFLICT", "product is referenced by existing orders", nil)
			return
		}
		common.WriteError(w, r, err, "delete product")
		return
	}
	if affected == 0 {
		common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "product not found", nil)
		return
	}
	h.invalidate(ctx, existing.Slug)
	w.WriteHeader(http.StatusNoContent)
}

type stockPayload struct {
	Stock   *int32 `json:"stock"`
	InStock *bool  `json:"inStock"`
}

// UpdateProductStock handles PATCH /api/v1/admin/products/{id}/stock. It writes
// the primary variant's stock (creating one when the product has none) and keeps
// the denormalized products.in_stock flag consistent.
func (h *CatalogHandler) UpdateProductStock(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Q == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "admin queries not configured", nil)
		return
	}
	ctx := r.Context()
	tenantID := tenantIDFromContext(ctx)
	id, err := h.resolveProductID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		common.WriteError(w, r, err, "find product")
		return
	}
	product, err := h.Q.AdminGetProduct(ctx, dbgen.AdminGetProductParams{ID: id, TenantID: tenantID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "product not found", nil)
			return
		}
		common.WriteError(w, r, err, "load product")
		return
	}
	var payload stockPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.WriteError(w, r, common.BodyError(err, "invalid payload"), "read stock")
		return
	}
	if payload.Stock == nil && payload.InStock == nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "stock or inStock is required", nil)
		return
	}
	if payload.Stock != nil && (*payload.Stock < 0 || *payload.Stock > common.MaxStock) {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "stock must be between 0 and 1000000000", nil)
		return
	}
	inStock := product.InStock
	switch {
	case payload.InStock != nil:
		inStock = *payload.InStock
	case payload.Stock != nil:
		inStock = *payload.Stock > 0
	}
	var changes []catalog.ProductChange
	err = h.inTx(ctx, func(q dbgen.Querier) error {
		changes = nil
		if payload.Stock != nil {
			change, err := setPrimaryStock(ctx, q, product, tenantID, *payload.Stock)
			if err != nil {
				return err
			}
			changes = append(changes, change)
		}
		if err := q.AdminSetProductStockFlag(ctx, dbgen.AdminSetProductStockFlagParams{InStock: inStock, ID: id, TenantID: tenantID}); err != nil {
			return fmt.Errorf("update stock flag: %w", err)
		}
		return nil
	})
	if err != nil {
		common.WriteError(w, r, err, "update stock")
		return
	}
	h.afterProductChanges(ctx, catalog.ChangeSourceSingle, changes, product.Slug)
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"id":      uuidString(id),
		"inStock": inStock,
		"stock":   payload.Stock,
	}})
}

// setPrimaryStock sets the stock of a product's first variant, and creates one for a
// product without variants.
func setPrimaryStock(ctx context.Context, q dbgen.Querier, product dbgen.AdminGetProductRow, tenantID pgtype.UUID, stock int32) (catalog.ProductChange, error) {
	change := catalog.ProductChange{ProductID: product.ID, Slug: product.Slug, Field: catalog.FieldStock, Old: int32(0), New: stock}
	variant, err := q.AdminGetPrimaryVariant(ctx, dbgen.AdminGetPrimaryVariantParams{ProductID: product.ID, TenantID: tenantID})
	switch {
	case err == nil:
		change.VariantID, change.SKU, change.Old = variant.ID, variant.Sku.String, variant.Stock
		_, err = q.AdminUpdateProductVariant(ctx, dbgen.AdminUpdateProductVariantParams{
			Stock: pgtype.Int4{Int32: stock, Valid: true}, ID: variant.ID, ProductID: product.ID, TenantID: tenantID,
		})
	case errors.Is(err, pgx.ErrNoRows):
		change.VariantID, err = q.AdminInsertProductVariant(ctx, dbgen.AdminInsertProductVariantParams{
			ProductID: product.ID, Price: product.Price, Stock: stock, Attributes: []byte(`{}`), TenantID: tenantID,
		})
	}
	if err != nil {
		return change, fmt.Errorf("set stock: %w", err)
	}
	return change, nil
}

// catalogRefsOwned rejects a brand or category id that does not belong to the
// tenant with the same 400 as an unknown id (the FKs alone accept any tenant's
// rows). Invalid (unset) ids are not checked. It writes the error response and
// returns false when the request must stop.
func (h *CatalogHandler) catalogRefsOwned(w http.ResponseWriter, r *http.Request, tenantID, brandID, categoryID pgtype.UUID) bool {
	ctx := r.Context()
	if brandID.Valid {
		ok, err := h.Q.AdminBrandBelongsToTenant(ctx, dbgen.AdminBrandBelongsToTenantParams{ID: brandID, TenantID: tenantID})
		if err != nil {
			common.WriteError(w, r, err, "check brand")
			return false
		}
		if !ok {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "unknown brand or category", nil)
			return false
		}
	}
	if categoryID.Valid {
		ok, err := h.Q.AdminCategoryBelongsToTenant(ctx, dbgen.AdminCategoryBelongsToTenantParams{ID: categoryID, TenantID: tenantID})
		if err != nil {
			common.WriteError(w, r, err, "check category")
			return false
		}
		if !ok {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "unknown brand or category", nil)
			return false
		}
	}
	return true
}

func (h *CatalogHandler) resolveProductID(ctx context.Context, raw string) (pgtype.UUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return pgtype.UUID{}, common.ErrNotFound("product not found")
	}
	if id, err := parsePGUUID(trimmed); err == nil {
		return id, nil
	}
	id, err := h.Q.AdminGetProductIDBySlug(ctx, dbgen.AdminGetProductIDBySlugParams{Slug: trimmed, TenantID: tenantIDFromContext(ctx)})
	if errors.Is(err, pgx.ErrNoRows) {
		return id, common.ErrNotFound("product not found")
	}
	return id, err
}

// writeChildRows replaces images/specs and upserts variants when the payload
// includes them. On create the caller passes replaceAll so absent collections
// still produce a consistent (empty) child set. A new variant without a price costs
// what the product does.
func writeChildRows(ctx context.Context, q dbgen.Querier, id pgtype.UUID, payload productPayload, isCreate bool, productPrice int64) error {
	tenantID := tenantIDFromContext(ctx)
	if payload.has("images") || (isCreate && len(payload.Images) > 0) {
		urls := make([]string, 0, len(payload.Images))
		for _, url := range payload.Images {
			if trimmed := strings.TrimSpace(url); trimmed != "" {
				urls = append(urls, trimmed)
			}
		}
		if err := q.AdminReplaceProductImages(ctx, dbgen.AdminReplaceProductImagesParams{ProductID: id, TenantID: tenantID, Urls: urls}); err != nil {
			return err
		}
		for i, trimmed := range urls {
			if err := q.AdminInsertProductImage(ctx, dbgen.AdminInsertProductImageParams{
				ProductID: id,
				Url:       trimmed,
				SortOrder: int32(i),
				TenantID:  tenantID,
			}); err != nil {
				return err
			}
		}
	}
	if payload.has("specs") || (isCreate && len(payload.Specs) > 0) {
		if err := q.AdminDeleteProductSpecs(ctx, dbgen.AdminDeleteProductSpecsParams{ProductID: id, TenantID: tenantID}); err != nil {
			return err
		}
		for _, spec := range payload.Specs {
			key := strings.TrimSpace(spec.Key)
			value := strings.TrimSpace(spec.Value)
			if key == "" || value == "" {
				continue
			}
			if err := q.AdminInsertProductSpec(ctx, dbgen.AdminInsertProductSpecParams{
				ProductID: id,
				Key:       key,
				Value:     value,
				TenantID:  tenantID,
			}); err != nil {
				return err
			}
		}
	}
	// Ascending by id, like every transaction that locks variants (internal/reservation).
	// New ones, which nobody else can lock, keep their order at the end.
	variants := slices.Clone(payload.Variants)
	slices.SortStableFunc(variants, func(a, b variantPayload) int { return cmp.Compare(a.lockOrder(), b.lockOrder()) })
	for _, variant := range variants {
		if string(variant.Attributes) == "null" {
			variant.Attributes = nil
		}
		if variant.ID != nil && strings.TrimSpace(*variant.ID) != "" {
			variantID, err := parsePGUUID(*variant.ID)
			if err != nil {
				return common.ErrBadRequest("invalid variant id")
			}
			stock, err := stockToSet(ctx, q, tenantID, id, variantID, variant)
			if err != nil {
				return variantWriteError(err)
			}
			if _, err := q.AdminUpdateProductVariant(ctx, dbgen.AdminUpdateProductVariantParams{
				Sku:        optionalText(variant.SKU),
				Price:      optionalInt64(variant.Price),
				Stock:      stock,
				Attributes: variant.Attributes, // left out: they stay
				ID:         variantID,
				ProductID:  id,
				TenantID:   tenantID,

				SetWeightGram: variant.WeightGram.set,
				WeightGram:    variant.WeightGram.value,
			}); err != nil {
				return variantWriteError(err)
			}
			continue
		}
		price := productPrice
		if variant.Price != nil {
			price = *variant.Price
		}
		stock := int32(0)
		if variant.Stock != nil {
			stock = *variant.Stock
		}
		attributes := variant.Attributes
		if len(attributes) == 0 {
			attributes = []byte(`{}`)
		}
		if _, err := q.AdminInsertProductVariant(ctx, dbgen.AdminInsertProductVariantParams{
			ProductID:  id,
			Sku:        optionalText(variant.SKU),
			Price:      price,
			Stock:      stock,
			Attributes: attributes,
			TenantID:   tenantID,
			WeightGram: variant.WeightGram.value,
		}); err != nil {
			return variantWriteError(err)
		}
	}
	return nil
}

// stockToSet is the stock to store for a variant that was sent, or nothing when it stays.
// Pieces that were sold while staff had the product open must not come back.
func stockToSet(ctx context.Context, q dbgen.Querier, tenantID, productID, variantID pgtype.UUID, sent variantPayload) (pgtype.Int4, error) {
	if sent.Stock == nil {
		return pgtype.Int4{}, nil
	}
	want := pgtype.Int4{Int32: *sent.Stock, Valid: true}
	locked, err := q.AdminLockVariantStock(ctx, dbgen.AdminLockVariantStockParams{ID: variantID, ProductID: productID, TenantID: tenantID})
	stock := locked.Stock
	if err != nil || stock == *sent.Stock {
		return want, err
	}
	if sent.StockBaseline != nil {
		switch *sent.StockBaseline {
		case *sent.Stock:
			return pgtype.Int4{}, nil
		case stock:
			return want, nil
		}
		return want, errStockChanged(variantID, locked)
	}
	// The product form sends every variant with the stock it was opened with. When the
	// difference is what orders have taken and given back since, it can be old or meant:
	// staff have to say.
	old, err := q.AdminStockDifferedBy(ctx, dbgen.AdminStockDifferedByParams{TenantID: tenantID, VariantID: variantID, Qty: int64(*sent.Stock) - int64(stock)})
	if err != nil {
		return want, err
	}
	if old {
		return want, errStockChanged(variantID, locked)
	}
	return want, nil
}

// errStockChanged is shown by the product form as it is.
func errStockChanged(variantID pgtype.UUID, now dbgen.AdminLockVariantStockRow) error {
	return &common.AppError{
		HTTPStatus: http.StatusConflict, Code: "STOCK_CHANGED",
		Message: fmt.Sprintf("orders have changed the stock of variant %s to %d: enter %d to keep it, or set a new stock on the inventory page", variantName(now), now.Stock, now.Stock),
		Details: map[string]any{"variantId": uuidString(variantID), "stock": now.Stock},
	}
}

// variantName is how staff know a variant: "TS-01 (M, hitam)".
func variantName(v dbgen.AdminLockVariantStockRow) string {
	var attributes map[string]any
	_ = json.Unmarshal(v.Attributes, &attributes)
	var values []string
	for _, key := range slices.Sorted(maps.Keys(attributes)) {
		values = append(values, fmt.Sprint(attributes[key]))
	}
	described := strings.Join(values, ", ")
	switch {
	case v.Sku.String == "" && described == "":
		return "without a SKU"
	case v.Sku.String == "":
		return "(" + described + ")"
	case described == "":
		return v.Sku.String
	}
	return v.Sku.String + " (" + described + ")"
}

// inTx runs f in one transaction, so a product is saved with all its parts or not
// at all. Tests without a pool run it directly.
func (h *CatalogHandler) inTx(ctx context.Context, f func(dbgen.Querier) error) error {
	if h.Pool == nil {
		return f(h.Q)
	}
	done, err := catalogTurn(ctx)
	if err != nil {
		return err
	}
	defer done()
	return txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		tx, err := h.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := f(dbgen.New(tx)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func productWriteError(err error) error {
	switch {
	case isUniqueViolation(err):
		return common.NewAppError("CONFLICT", "slug already exists", http.StatusConflict, err)
	case isForeignKeyViolation(err):
		return common.ErrBadRequest("unknown brand or category")
	case errors.Is(err, pgx.ErrNoRows):
		return common.ErrNotFound("product not found")
	}
	return err
}

func variantWriteError(err error) error {
	switch {
	case isUniqueViolation(err): // SKUs are unique per store
		return common.NewAppError("CONFLICT", "a variant sku already exists in this store", http.StatusConflict, err)
	case errors.Is(err, pgx.ErrNoRows):
		return common.ErrBadRequest("unknown variant")
	}
	return err
}

func (h *CatalogHandler) invalidate(ctx context.Context, slug string) {
	if h == nil || h.Cache == nil {
		return
	}
	if slug != "" {
		h.Cache.InvalidateProduct(ctx, slug)
		return
	}
	h.Cache.InvalidateList(ctx)
}

func normalizeBadges(badges []string) []string {
	if badges == nil {
		return []string{}
	}
	return badges
}

func rawJSON(payload []byte) json.RawMessage {
	if len(payload) == 0 {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(payload)
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

const timeLayout = "2006-01-02T15:04:05Z07:00"
