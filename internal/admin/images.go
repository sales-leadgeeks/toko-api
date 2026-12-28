package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/media"
	"github.com/noah-isme/backend-toko/internal/security"
)

const (
	maxProductImages  = 10
	maxAltTextLen     = 300
	multipartOverhead = 64 << 10
	imagesRoutePath   = "/api/v1/admin/products/{id}/images"
)

// ImageHandler manages the images of a product.
type ImageHandler struct {
	Pool *pgxpool.Pool
	Q    *dbgen.Queries
	// Media stores uploads; nil means that uploads are switched off.
	Media *media.Service
	Cache *catalog.Cache
}

// ImageBodyLimit lets an image pass the smaller general body limit.
func ImageBodyLimit() security.BodyLimitOverride {
	return security.BodyLimitOverride{Method: http.MethodPost, Path: imagesRoutePath, Max: media.MaxFileBytes + multipartOverhead}
}

// lockedProduct is a product and its images in display order.
type lockedProduct struct {
	id     pgtype.UUID
	tenant pgtype.UUID
	q      *dbgen.Queries
	images []dbgen.ListProductImagesRow
}

// List handles GET /admin/products/{id}/images.
func (h *ImageHandler) List(w http.ResponseWriter, r *http.Request) {
	p := &lockedProduct{q: h.Q}
	var ok bool
	if p.tenant, ok = common.TenantUUID(r); !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), "list product images")
		return
	}
	p.id, _ = common.ParseUUID(chi.URLParam(r, "id"))
	known, err := h.Q.AdminProductExists(r.Context(), dbgen.AdminProductExistsParams{ID: p.id, TenantID: p.tenant})
	if err == nil && !known {
		err = common.ErrNotFound("product not found")
	}
	if err == nil {
		err = p.load(r.Context())
	}
	h.answer(w, r, http.StatusOK, p.view(), err, "list product images")
}

// Create handles POST /admin/products/{id}/images.
func (h *ImageHandler) Create(w http.ResponseWriter, r *http.Request) {
	image, err := h.create(r)
	h.answer(w, r, http.StatusCreated, image, err, "store the product image")
}

func (h *ImageHandler) create(r *http.Request) (image media.Image, err error) {
	if h.Media == nil {
		_, err = h.Media.Upload(r.Context(), "", nil) // the error for switched-off uploads
		return image, err
	}
	if err := r.ParseMultipartForm(media.MaxFileBytes + multipartOverhead); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return image, errImageTooLarge()
		}
		return image, common.ErrValidation("file", "expected multipart/form-data with a file")
	}
	altText, err := altTextOf(r.FormValue("altText"))
	if err != nil {
		return image, err
	}
	position := maxProductImages
	if raw := r.FormValue("position"); raw != "" {
		if position, err = strconv.Atoi(raw); err != nil || position < 0 {
			return image, common.ErrValidation("position", "position must be zero or greater")
		}
	}
	file, err := formImage(r)
	if err != nil {
		return image, err
	}
	// Ask first, so that a file is not stored for nothing.
	if err := h.change(r, func(p *lockedProduct) error { return p.room() }); err != nil {
		return image, err
	}
	stored, err := h.Media.Upload(r.Context(), "products", file)
	if err != nil {
		return image, err
	}
	err = h.change(r, func(p *lockedProduct) error {
		if err := p.room(); err != nil {
			return err
		}
		position = min(position, len(p.images))
		id, err := p.q.AddProductImage(r.Context(), dbgen.AddProductImageParams{
			ProductID: p.id, Url: stored.URL, SortOrder: int32(position), AltText: altText,
			Width: pgtype.Int4{Int32: stored.Width, Valid: true}, Height: pgtype.Int4{Int32: stored.Height, Valid: true},
			Variants: stored.Variants, StorageFiles: stored.Files,
		})
		if err != nil {
			return err
		}
		if err := media.Keep(r.Context(), p.q, stored); err != nil {
			return err
		}
		if err := p.arrange(r.Context(), id, position); err != nil {
			return err
		}
		image = p.view()[position]
		return nil
	})
	return image, err
}

// Update handles PATCH /admin/products/{id}/images/{imageId}.
func (h *ImageHandler) Update(w http.ResponseWriter, r *http.Request) {
	var image media.Image
	var req struct {
		AltText  *string `json:"altText"`
		Position *int    `json:"position"`
	}
	err := common.DecodeJSON(r, &req)
	if err == nil && req.Position != nil && *req.Position < 0 {
		err = common.ErrValidation("position", "position must be zero or greater")
	}
	altText := ""
	if err == nil && req.AltText != nil {
		altText, err = altTextOf(*req.AltText)
	}
	if err == nil {
		err = h.change(r, func(p *lockedProduct) error {
			at, err := p.find(r)
			if err != nil {
				return err
			}
			id := p.images[at].ID
			if req.AltText != nil {
				if err := p.q.SetProductImageText(r.Context(), dbgen.SetProductImageTextParams{ID: id, ProductID: p.id, AltText: altText}); err != nil {
					return err
				}
			}
			if req.Position != nil {
				at = min(*req.Position, len(p.images)-1)
			}
			if err := p.arrange(r.Context(), id, at); err != nil {
				return err
			}
			image = p.view()[at]
			return nil
		})
	}
	h.answer(w, r, http.StatusOK, image, err, "change the product image")
}

// Delete handles DELETE /admin/products/{id}/images/{imageId}. The files are
// deleted from the storage by the worker.
func (h *ImageHandler) Delete(w http.ResponseWriter, r *http.Request) {
	err := h.change(r, func(p *lockedProduct) error {
		at, err := p.find(r)
		if err != nil {
			return err
		}
		if err := p.q.DeleteProductImage(r.Context(), dbgen.DeleteProductImageParams{ID: p.images[at].ID, ProductID: p.id}); err != nil {
			return err
		}
		return p.arrange(r.Context(), pgtype.UUID{}, 0)
	})
	if err != nil {
		common.WriteError(w, r, err, "delete the product image")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// change runs f with the product locked. When the first image is another one
// afterwards, it becomes the thumbnail.
func (h *ImageHandler) change(r *http.Request, f func(*lockedProduct) error) error {
	ctx := r.Context()
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		return common.ErrMissingTenant()
	}
	id, ok := common.ParseUUID(chi.URLParam(r, "id"))
	if !ok {
		return common.ErrNotFound("product not found")
	}
	slug, changed := "", false
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		q := h.Q.WithTx(tx)
		product, err := q.LockProductForImages(ctx, dbgen.LockProductForImagesParams{ID: id, TenantID: tenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			return common.ErrNotFound("product not found")
		}
		if err != nil {
			return err
		}
		slug = product.Slug
		p := &lockedProduct{id: id, tenant: tenantID, q: q}
		if err := p.load(ctx); err != nil {
			return err
		}
		before := p.images
		if err := f(p); err != nil {
			return err
		}
		changed = !slices.EqualFunc(before, p.images, func(a, b dbgen.ListProductImagesRow) bool { return a.ID == b.ID && a.AltText == b.AltText })
		old, first := firstImage(before), firstImage(p.images)
		if old.ID == first.ID || (first.ID == "" && !shows(product.Thumbnail, old)) {
			return nil
		}
		thumbnail := first.URL
		if medium, ok := first.Variants["medium"]; ok {
			thumbnail = medium.URL
		}
		return q.SetProductThumbnail(ctx, dbgen.SetProductThumbnailParams{
			ID: id, TenantID: tenantID, Thumbnail: pgtype.Text{String: thumbnail, Valid: thumbnail != ""},
		})
	})
	if err == nil && changed && h.Cache != nil {
		h.Cache.InvalidateProduct(ctx, slug)
	}
	return err
}

func (h *ImageHandler) answer(w http.ResponseWriter, r *http.Request, status int, data any, err error, action string) {
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, status, map[string]any{"data": data})
}

func (p *lockedProduct) load(ctx context.Context) (err error) {
	p.images, err = p.q.ListProductImages(ctx, dbgen.ListProductImagesParams{ProductID: p.id, TenantID: p.tenant})
	return err
}

func (p *lockedProduct) view() []media.Image {
	out := make([]media.Image, 0, len(p.images))
	for i, row := range p.images {
		out = append(out, media.FromRow(row.ID, row.Url, row.AltText, i, row.Width, row.Height, row.Variants))
	}
	return out
}

func (p *lockedProduct) room() error {
	if len(p.images) >= maxProductImages {
		return &common.AppError{
			HTTPStatus: http.StatusConflict, Code: "LIMIT_REACHED", Message: "the product has the most images it can have",
			Details: map[string]any{"limit": maxProductImages},
		}
	}
	return nil
}

func (p *lockedProduct) find(r *http.Request) (int, error) {
	id, _ := common.ParseUUID(chi.URLParam(r, "imageId"))
	at := slices.IndexFunc(p.images, func(i dbgen.ListProductImagesRow) bool { return i.ID == id })
	if at < 0 || !id.Valid {
		return 0, common.ErrNotFound("image not found")
	}
	return at, nil
}

// arrange reads the images again, moves one of them (if any) to a position and
// numbers all of them without gaps.
func (p *lockedProduct) arrange(ctx context.Context, id pgtype.UUID, position int) error {
	if err := p.load(ctx); err != nil {
		return err
	}
	order := make([]pgtype.UUID, 0, len(p.images))
	for _, image := range p.images {
		if image.ID != id {
			order = append(order, image.ID)
		}
	}
	if id.Valid {
		order = slices.Insert(order, position, id)
	}
	if err := p.q.SetProductImageOrder(ctx, dbgen.SetProductImageOrderParams{ProductID: p.id, ImageIds: order}); err != nil {
		return err
	}
	return p.load(ctx)
}

func firstImage(images []dbgen.ListProductImagesRow) media.Image {
	if len(images) == 0 {
		return media.Image{}
	}
	i := images[0]
	return media.FromRow(i.ID, i.Url, i.AltText, 0, i.Width, i.Height, i.Variants)
}

func shows(thumbnail pgtype.Text, image media.Image) bool {
	if thumbnail.String == image.URL {
		return true
	}
	for _, variant := range image.Variants {
		if variant.URL == thumbnail.String {
			return true
		}
	}
	return false
}

func altTextOf(value string) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > maxAltTextLen {
		return "", common.ErrValidation("altText", "altText must have at most 300 characters")
	}
	return value, nil
}

func formImage(r *http.Request) ([]byte, error) {
	upload, _, err := r.FormFile("file")
	if err != nil {
		return nil, common.ErrValidation("file", "file is required")
	}
	defer upload.Close() //nolint:errcheck // it was only read
	file, err := io.ReadAll(io.LimitReader(upload, media.MaxFileBytes+1))
	if err != nil {
		return nil, common.ErrValidation("file", "the file could not be read")
	}
	if len(file) > media.MaxFileBytes {
		return nil, errImageTooLarge()
	}
	return file, nil
}

func errImageTooLarge() error {
	return common.NewAppError("PAYLOAD_TOO_LARGE", "the image must be at most 5 MB", http.StatusRequestEntityTooLarge, nil)
}
