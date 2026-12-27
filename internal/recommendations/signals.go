package recommendations

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/obs"
)

// Why a product is in a list.
const (
	reasonCoPurchase = "co_purchase"
	reasonBrowsing   = "browsing"
	reasonPopular    = "popular"
)

const (
	// productListLimit is the length of the lists on a product page.
	productListLimit = 10
	// recentViews is how many of the customer's latest views shape their list.
	recentViews = 10
)

// Signals answers the recommendation lists while RECOMMENDATIONS_V2_ENABLED is on:
// from what is bought together, from what visitors look at, and with popular
// products when that is not enough.
type Signals struct {
	Q       *dbgen.Queries
	Consent Consent
}

// Personalized starts from what the customer looked at last. Guests, and customers
// who did not agree to it, get popular products.
func (s *Signals) Personalized(ctx context.Context, limit int) ([]ProductListItem, error) {
	seeds := []pgtype.UUID{}
	user, allowed, err := consentingCustomer(ctx, s.Consent)
	if err != nil {
		return nil, err
	}
	if allowed {
		views, err := s.Q.GetUserProductViews(ctx, dbgen.GetUserProductViewsParams{TenantID: tenantIDFromContext(ctx), UserID: user, Limit: recentViews})
		if err != nil {
			return nil, fmt.Errorf("list recent views: %w", err)
		}
		for _, view := range views {
			seeds = append(seeds, view.ProductID)
		}
	}
	return s.list(ctx, "personalized", limit, seeds, nil, reasonCoPurchase, reasonBrowsing, reasonPopular)
}

// Trending returns the products that sell most.
func (s *Signals) Trending(ctx context.Context, limit int) ([]ProductListItem, error) {
	return s.list(ctx, "trending", limit, nil, nil, reasonPopular)
}

// FrequentlyBoughtTogether returns what is bought with a product.
func (s *Signals) FrequentlyBoughtTogether(ctx context.Context, product string) ([]ProductListItem, error) {
	return s.ofProduct(ctx, "bought_together", product, reasonCoPurchase, reasonBrowsing, reasonPopular)
}

// CustomersAlsoViewed returns what visitors of a product look at. A product page
// shows this list next to FrequentlyBoughtTogether, so each starts with its own reason.
func (s *Signals) CustomersAlsoViewed(ctx context.Context, product string) ([]ProductListItem, error) {
	return s.ofProduct(ctx, "also_viewed", product, reasonBrowsing, reasonCoPurchase, reasonPopular)
}

// ofProduct lists what goes with one product. An unknown or unpublished product has
// an empty list.
func (s *Signals) ofProduct(ctx context.Context, name, ref string, reasons ...string) ([]ProductListItem, error) {
	id, _ := common.ParseUUID(ref)
	product, err := s.Q.FindPublishedProduct(ctx, dbgen.FindPublishedProductParams{TenantID: tenantIDFromContext(ctx), ID: id, Ref: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return []ProductListItem{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find product: %w", err)
	}
	own := []pgtype.UUID{product}
	return s.list(ctx, name, productListLimit, own, own, reasons...)
}

type candidate struct {
	id      pgtype.UUID
	inStock bool
	reason  string
}

// list fills a list reason by reason until it holds limit products that are in
// stock. Products that are not in stock come last, where there is room. seeds are
// the products the list starts from, exclude the ones it must not hold.
func (s *Signals) list(ctx context.Context, name string, limit int, seeds, exclude []pgtype.UUID, reasons ...string) ([]ProductListItem, error) {
	tenantID := tenantIDFromContext(ctx)
	taken := append([]pgtype.UUID{}, exclude...) // never nil: SQL compares with ALL (taken)
	var picked []candidate
	available := 0
	for _, reason := range reasons {
		if available >= limit {
			break
		}
		if reason != reasonPopular && len(seeds) == 0 {
			continue
		}
		found, err := s.find(ctx, tenantID, reason, seeds, taken, int32(limit))
		if err != nil {
			return nil, fmt.Errorf("find %s products: %w", reason, err)
		}
		for _, c := range found {
			c.reason = reason
			picked = append(picked, c)
			taken = append(taken, c.id)
			if c.inStock {
				available++
			}
		}
	}
	slices.SortStableFunc(picked, func(a, b candidate) int {
		switch {
		case a.inStock == b.inStock:
			return 0
		case a.inStock:
			return -1
		}
		return 1
	})
	return s.show(ctx, tenantID, name, picked[:min(limit, len(picked))])
}

// find returns published products of the store, in stock first.
func (s *Signals) find(ctx context.Context, tenantID pgtype.UUID, reason string, seeds, exclude []pgtype.UUID, limit int32) ([]candidate, error) {
	var out []candidate
	switch reason {
	case reasonCoPurchase:
		rows, err := s.Q.ListProductsBoughtWith(ctx, dbgen.ListProductsBoughtWithParams{TenantID: tenantID, Seeds: seeds, Exclude: exclude, LimitValue: limit})
		for _, row := range rows {
			out = append(out, candidate{id: row.ID, inStock: row.InStock})
		}
		return out, err
	case reasonBrowsing:
		rows, err := s.Q.ListProductsViewedWith(ctx, dbgen.ListProductsViewedWithParams{TenantID: tenantID, Seeds: seeds, Exclude: exclude, LimitValue: limit})
		for _, row := range rows {
			out = append(out, candidate{id: row.ID, inStock: row.InStock})
		}
		return out, err
	default:
		rows, err := s.Q.ListPopularProducts(ctx, dbgen.ListPopularProductsParams{TenantID: tenantID, Exclude: exclude, LimitValue: limit})
		for _, row := range rows {
			out = append(out, candidate{id: row.ID, inStock: row.InStock})
		}
		return out, err
	}
}

// show loads what the answer says about the picked products.
func (s *Signals) show(ctx context.Context, tenantID pgtype.UUID, name string, picked []candidate) ([]ProductListItem, error) {
	ids, reasons := make([]pgtype.UUID, len(picked)), make(map[pgtype.UUID]string, len(picked))
	for i, c := range picked {
		ids[i], reasons[c.id] = c.id, c.reason
	}
	items := make([]ProductListItem, 0, len(picked))
	if len(ids) > 0 {
		rows, err := s.Q.ListRecommendedProducts(ctx, dbgen.ListRecommendedProductsParams{TenantID: tenantID, Ids: ids})
		if err != nil {
			return nil, fmt.Errorf("load recommended products: %w", err)
		}
		for _, row := range rows {
			item := mapRecommendationRow(row.ID, row.Title, row.Slug, row.Price, row.Thumbnail, row.Rating, row.InStock)
			item.Reason = reasons[row.ID]
			items = append(items, item)
			obs.IncRecommendationServed(name, item.Reason)
		}
	}
	if len(items) == 0 {
		obs.IncRecommendationServed(name, "none")
	}
	return items, nil
}
