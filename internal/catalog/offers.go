package catalog

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
)

// Offers are the ways to pay less for a product. Both lists are empty while their
// feature is off.
type Offers struct {
	PriceTiers []PriceTier   `json:"priceTiers"`
	Bundles    []BundleOffer `json:"bundles"`
}

// PriceTier is the unit price from MinQty pieces in one cart line.
type PriceTier struct {
	MinQty    int32 `json:"minQty"`
	UnitPrice int64 `json:"unitPrice"`
}

// BundleOffer is a bundle the product is part of.
type BundleOffer struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Price   int64        `json:"price"`
	Savings int64        `json:"savings"`
	Items   []BundleItem `json:"items"`
}

// BundleItem is one product of a bundle.
type BundleItem struct {
	ProductID string  `json:"productId"`
	VariantID string  `json:"variantId"`
	Title     string  `json:"title"`
	Slug      string  `json:"slug"`
	Qty       int32   `json:"qty"`
	UnitPrice int64   `json:"unitPrice"`
	Thumbnail *string `json:"thumbnail"`
}

// OfferQueries reads the offers. Satisfied by *dbgen.Queries.
type OfferQueries interface {
	ListPriceTiers(context.Context, dbgen.ListPriceTiersParams) ([]dbgen.ListPriceTiersRow, error)
	ListBundlesOfProduct(context.Context, dbgen.ListBundlesOfProductParams) ([]dbgen.ListBundlesOfProductRow, error)
}

func (s *Service) offers(ctx context.Context, product ProductDetail) (Offers, error) {
	out := Offers{PriceTiers: []PriceTier{}, Bundles: []BundleOffer{}}
	var id pgtype.UUID
	if err := id.Scan(product.ID); err != nil {
		return out, fmt.Errorf("product id: %w", err)
	}
	tenantID := tenantIDFromContext(ctx)
	if s.tiers != nil {
		rows, err := s.tiers.ListPriceTiers(ctx, dbgen.ListPriceTiersParams{ProductID: id, TenantID: tenantID})
		if err != nil {
			return out, fmt.Errorf("list price tiers: %w", err)
		}
		for _, row := range rows {
			if row.UnitPrice < product.Price { // the price may have fallen since
				out.PriceTiers = append(out.PriceTiers, PriceTier(row))
			}
		}
	}
	if s.bundles == nil {
		return out, nil
	}
	rows, err := s.bundles.ListBundlesOfProduct(ctx, dbgen.ListBundlesOfProductParams{TenantID: tenantID, ProductID: id})
	if err != nil {
		return out, fmt.Errorf("list bundles: %w", err)
	}
	var all []BundleOffer
	for _, row := range rows {
		if n := len(all); n == 0 || all[n-1].ID != uuidString(row.ID) {
			all = append(all, BundleOffer{ID: uuidString(row.ID), Name: row.Name, Price: row.Price, Savings: -row.Price})
		}
		b := &all[len(all)-1]
		b.Savings += int64(row.Qty) * row.VariantPrice
		item := BundleItem{
			ProductID: uuidString(row.ProductID), VariantID: uuidString(row.VariantID), Title: row.Title, Slug: row.Slug,
			Qty: row.Qty, UnitPrice: row.VariantPrice,
		}
		if row.Thumbnail.Valid {
			item.Thumbnail = &row.Thumbnail.String
		}
		b.Items = append(b.Items, item)
	}
	for _, b := range all {
		if b.Savings > 0 {
			out.Bundles = append(out.Bundles, b)
		}
	}
	return out, nil
}
