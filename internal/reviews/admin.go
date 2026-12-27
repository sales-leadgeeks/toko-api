package reviews

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// AdminReview is a review as staff see it.
type AdminReview struct {
	ID           string    `json:"id"`
	Rating       int32     `json:"rating"`
	Comment      string    `json:"comment"`
	Photos       []string  `json:"photos"`
	HelpfulCount int32     `json:"helpfulCount"`
	CreatedAt    time.Time `json:"createdAt"`
	Product      struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Slug  string `json:"slug"`
	} `json:"product"`
	Customer struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"customer"`
}

// AdminList handles GET /admin/reviews.
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page, limit := common.ParsePagination(r, 20)
	page, limit = min(page, maxPage), min(limit, maxLimit)
	tenantID, ok := common.TenantUUID(r)
	params := dbgen.AdminListReviewsParams{
		TenantID: tenantID, WithPhotos: query.Get("withPhotos") == "true", LimitValue: int32(limit), OffsetValue: int32((page - 1) * limit),
	}
	var err error
	if !ok {
		err = common.ErrMissingTenant()
	}
	if raw := query.Get("rating"); raw != "" && err == nil {
		rating, parseErr := strconv.Atoi(raw)
		if parseErr != nil || rating < 1 || rating > 5 {
			err = common.ErrValidation("rating", "rating must be between 1 and 5")
		}
		params.Rating = pgtype.Int4{Int32: int32(rating), Valid: true}
	}
	if raw := query.Get("productId"); raw != "" && err == nil {
		if params.ProductID, ok = common.ParseUUID(raw); !ok {
			err = common.ErrValidation("productId", "productId must be an id")
		}
	}
	var rows []dbgen.AdminListReviewsRow
	var total int64
	if err == nil {
		rows, err = h.Svc.Q.AdminListReviews(r.Context(), params)
	}
	if err == nil {
		total, err = h.Svc.Q.AdminCountReviews(r.Context(), dbgen.AdminCountReviewsParams{
			TenantID: tenantID, ProductID: params.ProductID, Rating: params.Rating, WithPhotos: params.WithPhotos,
		})
	}
	if err != nil {
		common.WriteError(w, r, err, "list reviews")
		return
	}
	reviews := make([]AdminReview, 0, len(rows))
	for _, row := range rows {
		review := AdminReview{
			ID: row.ID.String(), Rating: row.Rating, Comment: row.Comment.String, Photos: row.Photos,
			HelpfulCount: row.HelpfulCount, CreatedAt: row.CreatedAt.Time.UTC(),
		}
		review.Product.ID, review.Product.Title, review.Product.Slug = row.ProductID.String(), row.ProductTitle, row.ProductSlug
		review.Customer.ID, review.Customer.Name = row.UserID.String(), row.UserName
		reviews = append(reviews, review)
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": reviews, "pagination": common.Pagination{Page: page, PerPage: limit, TotalItems: int(total)}})
}

// AdminDelete handles DELETE /admin/reviews/{id}: staff take down a review that
// breaks the rules of the store.
func (h *Handler) AdminDelete(w http.ResponseWriter, r *http.Request) {
	tenantID, _ := common.TenantUUID(r)
	id, _ := common.ParseUUID(chi.URLParam(r, "id"))
	if err := h.Svc.adminDelete(r.Context(), tenantID, id); err != nil {
		common.WriteError(w, r, err, "delete the review")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) adminDelete(ctx context.Context, tenantID, id pgtype.UUID) error {
	product, err := s.Q.AdminDeleteReview(ctx, dbgen.AdminDeleteReviewParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return common.ErrNotFound("review not found")
	}
	audit.Annotate(ctx, "productId", product.String())
	return err
}
