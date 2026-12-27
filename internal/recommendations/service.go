package recommendations

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// Consent tells whether a customer agreed to recommendations made from what they
// look at.
type Consent func(ctx context.Context, user pgtype.UUID) (bool, error)

// Service answers the recommendation lists while RECOMMENDATIONS_V2_ENABLED is off.
// Signals does it while the flag is on.
type Service struct {
	queries queryProvider
	consent Consent
}

// queryProvider interface defines the DB methods we need.
type queryProvider interface {
	GetProductBySlug(ctx context.Context, arg dbgen.GetProductBySlugParams) (dbgen.GetProductBySlugRow, error)
	GetProductForCart(ctx context.Context, arg dbgen.GetProductForCartParams) (dbgen.GetProductForCartRow, error)
	GetFrequentlyBoughtTogether(ctx context.Context, arg dbgen.GetFrequentlyBoughtTogetherParams) ([]dbgen.GetFrequentlyBoughtTogetherRow, error)
	GetCustomersAlsoViewed(ctx context.Context, arg dbgen.GetCustomersAlsoViewedParams) ([]dbgen.GetCustomersAlsoViewedRow, error)
	GetPersonalizedRecommendations(ctx context.Context, arg dbgen.GetPersonalizedRecommendationsParams) ([]dbgen.GetPersonalizedRecommendationsRow, error)
	GetTrendingProducts(ctx context.Context, arg dbgen.GetTrendingProductsParams) ([]dbgen.GetTrendingProductsRow, error)
}

// ServiceConfig groups Service dependencies.
type ServiceConfig struct {
	Queries queryProvider
	// Consent is asked before the views of a customer are used; nil means no.
	Consent Consent
}

// ProductListItem represents a product in recommendation responses.
type ProductListItem struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Slug      string  `json:"slug"`
	Price     int64   `json:"price"`
	Thumbnail *string `json:"thumbnail,omitempty"`
	Rating    float64 `json:"rating"`
	InStock   bool    `json:"inStock"`
	// Reason says why the product is in the list; only Signals sets it.
	Reason string `json:"reason,omitempty"`
}

// NewService constructs a Service instance.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Queries == nil {
		return nil, errors.New("recommendations: queries provider is required")
	}
	return &Service{queries: cfg.Queries, consent: cfg.Consent}, nil
}

// Personalized returns products like the ones the customer looked at. Guests, and
// customers who did not agree to it, get the trending products.
func (s *Service) Personalized(ctx context.Context, limit int) ([]ProductListItem, error) {
	tenantID := tenantIDFromContext(ctx)
	userID, allowed, err := consentingCustomer(ctx, s.consent)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return s.Trending(ctx, limit)
	}

	rows, err := s.queries.GetPersonalizedRecommendations(ctx, dbgen.GetPersonalizedRecommendationsParams{
		TenantID: tenantID,
		UserID:   userID,
		Limit:    int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("get personalized recommendations: %w", err)
	}

	return mapPersonalizedRows(rows), nil
}

// Trending returns trending/popular products across the platform.
func (s *Service) Trending(ctx context.Context, limit int) ([]ProductListItem, error) {
	tenantID := tenantIDFromContext(ctx)
	rows, err := s.queries.GetTrendingProducts(ctx, dbgen.GetTrendingProductsParams{
		TenantID:   tenantID,
		LimitValue: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list trending products: %w", err)
	}
	return mapTrendingRows(rows), nil
}

// FrequentlyBoughtTogether returns products frequently bought together with the given product.
func (s *Service) FrequentlyBoughtTogether(ctx context.Context, productID string) ([]ProductListItem, error) {
	tenantID := tenantIDFromContext(ctx)

	// Resolve product reference (UUID or slug)
	resolvedProductID, err := s.resolveProductRef(ctx, tenantID, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []ProductListItem{}, nil
		}
		return nil, fmt.Errorf("resolve product reference: %w", err)
	}

	rows, err := s.queries.GetFrequentlyBoughtTogether(ctx, dbgen.GetFrequentlyBoughtTogetherParams{
		TenantID:   tenantID,
		ProductIDA: resolvedProductID,
		Limit:      10,
	})
	if err != nil {
		return nil, fmt.Errorf("get frequently bought together: %w", err)
	}

	return mapFBTRows(rows), nil
}

// CustomersAlsoViewed returns products other customers viewed after viewing the given product.
func (s *Service) CustomersAlsoViewed(ctx context.Context, productID string) ([]ProductListItem, error) {
	tenantID := tenantIDFromContext(ctx)

	// Resolve product reference (UUID or slug)
	resolvedProductID, err := s.resolveProductRef(ctx, tenantID, productID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []ProductListItem{}, nil
		}
		return nil, fmt.Errorf("resolve product reference: %w", err)
	}

	rows, err := s.queries.GetCustomersAlsoViewed(ctx, dbgen.GetCustomersAlsoViewedParams{
		TenantID:  tenantID,
		ProductID: resolvedProductID,
		Limit:     10,
	})
	if err != nil {
		return nil, fmt.Errorf("get customers also viewed: %w", err)
	}

	return mapCAVRows(rows), nil
}

// resolveProductRef resolves a product reference (UUID or slug) to a product UUID.
func (s *Service) resolveProductRef(ctx context.Context, tenantID pgtype.UUID, ref string) (pgtype.UUID, error) {
	// Try as UUID first
	if parsed, err := uuid.Parse(ref); err == nil {
		_, err := s.queries.GetProductForCart(ctx, dbgen.GetProductForCartParams{
			ID:       pgtype.UUID{Bytes: parsed, Valid: true},
			TenantID: tenantID,
		})
		if err == nil {
			return pgtype.UUID{Bytes: parsed, Valid: true}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, err
		}
	}

	// Fallback to slug lookup
	product, err := s.queries.GetProductBySlug(ctx, dbgen.GetProductBySlugParams{
		Slug:     ref,
		TenantID: tenantID,
	})
	if err != nil {
		return pgtype.UUID{}, err
	}
	return product.ID, nil
}

func mapPersonalizedRows(rows []dbgen.GetPersonalizedRecommendationsRow) []ProductListItem {
	items := make([]ProductListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, mapRecommendationRow(row.ID, row.Title, row.Slug, row.Price, row.Thumbnail, row.Rating, row.InStock))
	}
	return items
}

func mapTrendingRows(rows []dbgen.GetTrendingProductsRow) []ProductListItem {
	items := make([]ProductListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, mapRecommendationRow(row.ID, row.Title, row.Slug, row.Price, row.Thumbnail, row.Rating, row.InStock))
	}
	return items
}

func mapFBTRows(rows []dbgen.GetFrequentlyBoughtTogetherRow) []ProductListItem {
	items := make([]ProductListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, mapRecommendationRow(row.ID, row.Title, row.Slug, row.Price, row.Thumbnail, row.Rating, row.InStock))
	}
	return items
}

func mapCAVRows(rows []dbgen.GetCustomersAlsoViewedRow) []ProductListItem {
	items := make([]ProductListItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, mapRecommendationRow(row.ID, row.Title, row.Slug, row.Price, row.Thumbnail, row.Rating, row.InStock))
	}
	return items
}

func mapRecommendationRow(id pgtype.UUID, title, slug string, price int64, thumbnail pgtype.Text, rating float64, inStock bool) ProductListItem {
	item := ProductListItem{
		ID:      uuidString(id),
		Title:   title,
		Slug:    slug,
		Price:   price,
		InStock: inStock,
		Rating:  rating,
	}
	if thumbnail.Valid {
		thumb := thumbnail.String
		item.Thumbnail = &thumb
	}
	return item
}

func uuidString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	u, err := uuid.FromBytes(id.Bytes[:])
	if err != nil {
		return ""
	}
	return u.String()
}

func tenantIDFromContext(ctx context.Context) pgtype.UUID {
	id, ok := tenant.FromContext(ctx)
	if !ok {
		return pgtype.UUID{}
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}
}

// consentingCustomer returns the signed-in customer, and whether the lists may use
// what they looked at.
func consentingCustomer(ctx context.Context, consent Consent) (user pgtype.UUID, allowed bool, err error) {
	id, _ := common.UserID(ctx)
	user, signedIn := common.ParseUUID(id)
	if !signedIn || consent == nil {
		return user, false, nil
	}
	if allowed, err = consent(ctx, user); err != nil {
		return user, false, fmt.Errorf("read consent: %w", err)
	}
	return user, allowed, nil
}
