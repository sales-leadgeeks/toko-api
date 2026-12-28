package cart

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/pricing"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// Pricer works out what a cart costs. The cart, the checkout draft and the checkout
// use the same one, so they agree.
type Pricer struct {
	QuantityPricing bool // QUANTITY_PRICING_ENABLED
	Bundles         bool // BUNDLES_ENABLED
}

// PriceChange is a line whose price is another one than the cart last showed.
type PriceChange struct {
	ItemID    string  `json:"itemId"`
	ProductID string  `json:"productId"`
	VariantID *string `json:"variantId"`
	Title     string  `json:"title"`
	From      int64   `json:"from"`
	To        int64   `json:"to"`
}

// BundleChange is a bundle that saves another amount than the cart last showed.
type BundleChange struct {
	BundleID string `json:"bundleId"`
	Name     string `json:"name"`
	From     int64  `json:"from"`
	To       int64  `json:"to"`
}

// Changes are the differences between a cart and what it last showed.
type Changes struct {
	Lines   []PriceChange
	Bundles []BundleChange
}

// Any tells whether anything changed.
func (c Changes) Any() bool { return len(c.Lines) > 0 || len(c.Bundles) > 0 }

// CostMore tells whether the shopper would pay more for something than was shown.
func (c Changes) CostMore() bool {
	return slices.ContainsFunc(c.Lines, func(l PriceChange) bool { return l.To > l.From }) ||
		slices.ContainsFunc(c.Bundles, func(b BundleChange) bool { return b.To < b.From })
}

// Bundle is a bundle in a cart and what it saves.
type Bundle struct {
	BundleID string `json:"bundleId"`
	Name     string `json:"name"`
	Qty      int64  `json:"qty"`
	Discount int64  `json:"discount"`
}

// Priced is a cart with its lines and what its bundles save.
type Priced struct {
	Items   []dbgen.ListCartItemsRow
	Bundles []Bundle
	// lineDiscount is the bundles' discount shared out over Items.
	lineDiscount []int64
	// SavesLess tells that staff have changed a bundle since Refresh compared it, and
	// differs that it saves more or less.
	SavesLess, differs bool
}

// BundleDiscount is what all bundles save.
func (p Priced) BundleDiscount() int64 {
	var sum int64
	for _, b := range p.Bundles {
		sum += b.Discount
	}
	return sum
}

// Subtotal is what the lines cost, before any discount.
func (p Priced) Subtotal() int64 {
	var sum int64
	for _, it := range p.Items {
		sum += int64(it.Qty) * it.UnitPrice
	}
	return sum
}

// VoucherLines are the lines a voucher is evaluated on. What a bundle already saved
// on a line no longer counts for the voucher.
func (p Priced) VoucherLines() []voucher.Line {
	lines := make([]voucher.Line, 0, len(p.Items))
	for i, it := range p.Items {
		lines = append(lines, voucher.Line{ProductID: it.ProductID, Subtotal: int64(it.Qty)*it.UnitPrice - p.lineDiscount[i]})
	}
	return lines
}

// Summary adds up the cart. The discount is that of the bundles and the voucher.
func (p Priced) Summary(voucherDiscount int64, taxBps int, shipping int64) pricing.Summary {
	items := make([]pricing.Item, 0, len(p.Items))
	for _, it := range p.Items {
		items = append(items, pricing.Item{Qty: int(it.Qty), UnitPrice: it.UnitPrice})
	}
	return pricing.Compute(items, p.BundleDiscount()+voucherDiscount, taxBps, shipping)
}

// Refresh gives a cart its current prices and returns what changed. The shopper sees
// the new prices before paying them: reading the cart and the checkout draft call it,
// and the checkout refuses to cost more than was shown.
func (p Pricer) Refresh(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) (Changes, error) {
	rows, err := q.RefreshCartPrices(ctx, dbgen.RefreshCartPricesParams{CartID: cartID, WithTiers: p.QuantityPricing})
	if err != nil {
		return Changes{}, fmt.Errorf("refresh cart prices: %w", err)
	}
	changes := Changes{Lines: make([]PriceChange, 0, len(rows))}
	for _, row := range rows {
		if row.OldPrice == row.Price {
			continue // only the sale or the variant of the line changed
		}
		changes.Lines = append(changes.Lines, PriceChange{
			ItemID: UUIDString(row.ID), ProductID: UUIDString(row.ProductID), VariantID: nullableUUID(row.VariantID),
			Title: row.Title, From: row.OldPrice, To: row.Price,
		})
	}
	changes.Bundles, err = p.refreshBundles(ctx, q, cartID)
	return changes, err
}

// Show gives a cart its current prices and reads it for the shopper. What it returns is
// what is remembered as shown, also when staff edit a bundle at that moment.
func (p Pricer) Show(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) (Changes, Priced, error) {
	all := Changes{Lines: []PriceChange{}}
	for again := 0; ; again++ {
		changes, err := p.Refresh(ctx, q, cartID)
		if err != nil {
			return Changes{}, Priced{}, err
		}
		all.Lines, all.Bundles = append(all.Lines, changes.Lines...), append(all.Bundles, changes.Bundles...)
		priced, err := p.Load(ctx, q, cartID)
		if err != nil {
			return Changes{}, Priced{}, err
		}
		if !priced.differs || again == 5 {
			return all, priced, nil
		}
	}
}

// afterEdit prices what the shopper just changed, which is no news to them: the line,
// if any, and the bundles it is part of.
func (p Pricer) afterEdit(ctx context.Context, q *dbgen.Queries, cartID, itemID pgtype.UUID) error {
	if p.QuantityPricing && itemID.Valid {
		if _, err := q.RefreshCartPrices(ctx, dbgen.RefreshCartPricesParams{CartID: cartID, ItemID: itemID, WithTiers: true}); err != nil {
			return fmt.Errorf("refresh cart line: %w", err)
		}
	}
	_, err := p.refreshBundles(ctx, q, cartID)
	return err
}

func (p Pricer) refreshBundles(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) ([]BundleChange, error) {
	chosen, err := loadBundles(ctx, q, cartID)
	if err != nil || len(chosen) == 0 {
		return nil, err
	}
	if !p.Bundles { // switched off since: they save nothing, which the shopper has to see
		for i := range chosen {
			chosen[i].Wanted = 0
		}
	}
	items, err := q.ListCartItems(ctx, cartID)
	if err != nil {
		return nil, fmt.Errorf("list cart items: %w", err)
	}
	applied, _ := applyBundles(items, chosen)
	var changes []BundleChange
	for i, bundle := range chosen {
		if bundle.shown == applied[i].Discount {
			continue
		}
		if err := q.SetCartBundleDiscount(ctx, dbgen.SetCartBundleDiscountParams{CartID: cartID, BundleID: bundle.id, ShownDiscount: applied[i].Discount}); err != nil {
			return nil, fmt.Errorf("save bundle discount: %w", err)
		}
		changes = append(changes, BundleChange{BundleID: UUIDString(bundle.id), Name: bundle.name, From: bundle.shown, To: applied[i].Discount})
	}
	return changes, nil
}

// Load reads the lines of a cart and what its bundles save.
func (p Pricer) Load(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) (Priced, error) {
	items, err := q.ListCartItems(ctx, cartID)
	if err != nil {
		return Priced{}, fmt.Errorf("list cart items: %w", err)
	}
	out := Priced{Items: items, Bundles: []Bundle{}, lineDiscount: make([]int64, len(items))}
	if !p.Bundles || len(items) == 0 {
		return out, nil
	}
	chosen, err := loadBundles(ctx, q, cartID)
	if err != nil || len(chosen) == 0 {
		return out, err
	}
	applied, perLine := applyBundles(items, chosen)
	out.lineDiscount = perLine
	for i, bundle := range chosen {
		if applied[i].Sets > 0 {
			out.Bundles = append(out.Bundles, Bundle{BundleID: UUIDString(bundle.id), Name: bundle.name, Qty: applied[i].Sets, Discount: applied[i].Discount})
		}
		out.SavesLess = out.SavesLess || applied[i].Discount < bundle.shown
		out.differs = out.differs || applied[i].Discount != bundle.shown
	}
	return out, nil
}

// chosenBundle is a bundle the shopper put into the cart.
type chosenBundle struct {
	id    pgtype.UUID
	name  string
	shown int64
	pricing.Bundle
}

func loadBundles(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) ([]chosenBundle, error) {
	rows, err := q.ListCartBundles(ctx, cartID)
	if err != nil {
		return nil, fmt.Errorf("list cart bundles: %w", err)
	}
	var out []chosenBundle
	for _, row := range rows {
		if len(out) == 0 || out[len(out)-1].id != row.BundleID {
			b := chosenBundle{id: row.BundleID, name: row.Name, shown: row.ShownDiscount, Bundle: pricing.Bundle{Price: row.Price}}
			if row.Running {
				b.Wanted = int64(row.Wanted)
			}
			out = append(out, b)
		}
		last := &out[len(out)-1]
		last.Items = append(last.Items, pricing.BundleItem{Key: UUIDString(row.VariantID), Qty: int64(row.ItemQty)})
	}
	return out, nil
}

func applyBundles(items []dbgen.ListCartItemsRow, chosen []chosenBundle) ([]pricing.AppliedBundle, []int64) {
	lines := make([]pricing.BundleLine, len(items))
	for i, it := range items {
		lines[i] = pricing.BundleLine{Qty: int64(it.Qty), UnitPrice: it.UnitPrice}
		if !it.CampaignID.Valid { // a flash-sale line has its own price
			lines[i].Key = UUIDString(it.VariantID)
		}
	}
	bundles := make([]pricing.Bundle, len(chosen))
	for i, c := range chosen {
		bundles[i] = c.Bundle
	}
	return pricing.ApplyBundles(lines, bundles)
}

func errBundle(message string) error {
	return common.NewAppError("BUNDLE_UNAVAILABLE", message, http.StatusConflict, nil)
}

// AddBundle puts every item of a bundle into the cart, qty times, and remembers the
// bundle. All of it or nothing.
func (s *Service) AddBundle(ctx context.Context, cartID, bundleID string, qty int) error {
	if err := validQty(qty); err != nil {
		return err
	}
	id, err := toUUID(bundleID)
	if err != nil {
		return invalidInput("invalid bundle id")
	}
	return s.edit(ctx, cartID, strict, func(s *Service, cart dbgen.Cart) error {
		items, err := s.Q.GetBundleForSale(ctx, dbgen.GetBundleForSaleParams{ID: id, TenantID: cart.TenantID})
		if err != nil {
			return fmt.Errorf("load bundle: %w", err)
		}
		if len(items) == 0 {
			return common.ErrNotFound("bundle not found")
		}
		for _, item := range items {
			if !item.Buyable {
				return errBundle("this bundle is not available any more")
			}
			if err := s.addBundleItem(ctx, cart.ID, item, qty); err != nil {
				return err
			}
		}
		if err := s.Q.AddCartBundle(ctx, dbgen.AddCartBundleParams{CartID: cart.ID, BundleID: id, Qty: int32(qty), MaxQty: maxQty}); err != nil {
			return fmt.Errorf("add bundle: %w", err)
		}
		return s.Pricer.afterEdit(ctx, s.Q, cart.ID, pgtype.UUID{})
	})
}

func (s *Service) addBundleItem(ctx context.Context, cartID pgtype.UUID, item dbgen.GetBundleForSaleRow, sets int) error {
	line, err := s.Q.FindCartItemByProductVariant(ctx, dbgen.FindCartItemByProductVariantParams{CartID: cartID, ProductID: item.ProductID, VariantID: item.VariantID})
	isNew := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !isNew {
		return fmt.Errorf("find cart item: %w", err)
	}
	total := int64(line.Qty) + int64(item.Qty)*int64(sets)
	if total > int64(item.Stock) || total > maxQty {
		return &common.AppError{
			Code: "OUT_OF_STOCK", Message: "insufficient stock for " + item.Title, HTTPStatus: http.StatusConflict,
			Details: map[string]any{"productId": UUIDString(item.ProductID), "variantId": UUIDString(item.VariantID), "slug": item.Slug},
		}
	}
	itemID := line.ID
	if isNew {
		if err := s.roomForLine(ctx, cartID); err != nil {
			return err
		}
		created, err := s.Q.CreateCartItem(ctx, dbgen.CreateCartItemParams{
			CartID: cartID, ProductID: item.ProductID, VariantID: item.VariantID, Title: item.Title, Slug: item.Slug, Qty: int32(total),
		})
		if err != nil {
			return fmt.Errorf("create cart item: %w", err)
		}
		itemID = created.ID
	} else if _, err := s.Q.UpdateCartItemQty(ctx, dbgen.UpdateCartItemQtyParams{ID: line.ID, CartID: cartID, Qty: int32(total)}); err != nil {
		return fmt.Errorf("update cart item: %w", err)
	}
	// The one query that knows prices fills in the new line's.
	if _, err := s.Q.RefreshCartPrices(ctx, dbgen.RefreshCartPricesParams{CartID: cartID, ItemID: itemID, WithTiers: s.Pricer.QuantityPricing}); err != nil {
		return fmt.Errorf("price cart line: %w", err)
	}
	return nil
}
