package cart

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// ErrNotFound indicates the requested cart could not be located.
var ErrNotFound = errors.New("cart not found")

// ErrInvalidInput is returned when the provided payload is invalid.
var ErrInvalidInput = errors.New("invalid input")

// invalidInput is a 400 BAD_REQUEST with a message for the shopper.
func invalidInput(message string) error {
	err := common.ErrBadRequest(message)
	err.Err = ErrInvalidInput
	return err
}

// notFound is a 404 NOT_FOUND.
func notFound(message string) error {
	err := common.ErrNotFound(message)
	err.Err = ErrNotFound
	return err
}

// maxQty keeps a quantity far inside the range of the qty column. No product has
// that much stock.
const maxQty = 1_000_000

func validQty(qty int) error {
	if qty <= 0 {
		return invalidInput("qty must be positive")
	}
	if qty > maxQty {
		return invalidInput("requested quantity exceeds available stock")
	}
	return nil
}

// access says who may use a cart that belongs to a customer. A guest cart belongs
// to nobody: its id, which cannot be guessed, is enough.
type access int

const (
	// strict answers 401 when the token is no longer valid, so that the client gets a
	// new one instead of changing the cart as a guest.
	strict access = iota
	// lenient serves such a request like one without a token.
	lenient
)

// cartFor loads a cart of the request's tenant that the caller may use. Another
// customer's cart is reported like one that does not exist. Without a token the id is
// enough: the storefront keeps the id of a customer's cart after the session ended, and
// sends no token when it changes a voucher (docs/WEB_HANDOFF.md WEB-25).
func (s *Service) cartFor(ctx context.Context, cartID string, who access) (dbgen.Cart, error) {
	if s == nil || s.Q == nil {
		return dbgen.Cart{}, errors.New("cart service not configured")
	}
	id, err := toUUID(cartID)
	if err != nil {
		return dbgen.Cart{}, invalidInput("invalid cart id")
	}
	tenantID := s.resolveTenant(ctx)
	if !tenantID.Valid {
		return dbgen.Cart{}, common.ErrMissingTenant()
	}
	cart, err := s.Q.GetCartByID(ctx, dbgen.GetCartByIDParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.Cart{}, notFound("cart not found")
	}
	if err != nil {
		return dbgen.Cart{}, fmt.Errorf("load cart: %w", err)
	}
	if !cart.UserID.Valid {
		return cart, nil
	}
	raw, _ := common.UserID(ctx)
	caller, signedIn := common.ParseUUID(raw)
	switch {
	case signedIn && caller == cart.UserID:
		return cart, nil
	case signedIn:
		return dbgen.Cart{}, notFound("cart not found")
	case who == strict && common.TokenRejected(ctx):
		return dbgen.Cart{}, common.ErrUnauthorized()
	default:
		return cart, nil
	}
}

// InTx runs f with a service whose queries are one transaction: all of f happens or
// nothing. A deadlock runs f again.
func (s *Service) InTx(ctx context.Context, f func(*Service) error) error {
	if s == nil || s.Q == nil {
		return errors.New("cart service not configured")
	}
	if s.inTx || s.Pool == nil {
		return f(s)
	}
	return txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			in := *s
			in.Q, in.inTx = s.Q.WithTx(tx), true
			return f(&in)
		})
	})
}

// edit changes a cart under its lock, which comes first in the lock order. Two
// requests for one cart run one after the other, so a product never gets two lines
// and quantities add up. The change restarts the cart's expiry.
func (s *Service) edit(ctx context.Context, cartID string, who access, f func(*Service, dbgen.Cart) error) error {
	return s.InTx(ctx, func(s *Service) error {
		cart, err := s.cartFor(ctx, cartID, who)
		if err != nil {
			return err
		}
		cart, err = s.Q.GetCartByIDForUpdate(ctx, dbgen.GetCartByIDForUpdateParams{ID: cart.ID, TenantID: cart.TenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("cart not found")
		}
		if err != nil {
			return fmt.Errorf("lock cart: %w", err)
		}
		if err := f(s, cart); err != nil {
			return err
		}
		if err := s.Q.TouchCart(ctx, dbgen.TouchCartParams{ID: cart.ID, TenantID: cart.TenantID, ExpiresAt: s.expiry()}); err != nil {
			return fmt.Errorf("touch cart: %w", err)
		}
		return nil
	})
}

func (s *Service) expiry() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: s.now().Add(s.ttl()), Valid: true}
}

// Service encapsulates cart domain operations.
type Service struct {
	Q                          *dbgen.Queries
	TTL                        time.Duration
	Now                        func() time.Time
	VoucherPerUserLimitDefault int
	DefaultTenantID            pgtype.UUID
	Pool                       *pgxpool.Pool
	Pricer                     Pricer
	inTx                       bool
}

// resolveTenant is the request's tenant, or the default one for a call without a
// tenant. It is invalid when the request names a tenant that cannot exist.
func (s *Service) resolveTenant(ctx context.Context) pgtype.UUID {
	raw, ok := tenant.FromContext(ctx)
	if !ok {
		return s.DefaultTenantID
	}
	id, _ := common.ParseUUID(raw)
	return id
}

func (s *Service) ttl() time.Duration {
	if s == nil || s.TTL <= 0 {
		return 7 * 24 * time.Hour
	}
	return s.TTL
}

func (s *Service) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// EnsureCart loads or creates a cart for the provided identifiers.
func (s *Service) EnsureCart(ctx context.Context, userID *string, anonID *string) (dbgen.Cart, error) {
	if s == nil || s.Q == nil {
		return dbgen.Cart{}, errors.New("cart service not configured")
	}
	tenantID := s.resolveTenant(ctx)
	if !tenantID.Valid {
		return dbgen.Cart{}, common.ErrMissingTenant()
	}
	created := dbgen.CreateCartParams{TenantID: tenantID, ExpiresAt: pgtype.Timestamptz{Time: s.now().Add(s.ttl()), Valid: true}}
	var cart dbgen.Cart
	var err error
	switch {
	case userID != nil && *userID != "":
		if created.UserID, err = toUUID(*userID); err != nil {
			return dbgen.Cart{}, fmt.Errorf("parse user id: %w", err)
		}
		cart, err = s.Q.GetActiveCartByUser(ctx, dbgen.GetActiveCartByUserParams{UserID: created.UserID, TenantID: tenantID})
	case anonID != nil && *anonID != "":
		created.AnonID = pgtype.Text{String: *anonID, Valid: true}
		cart, err = s.Q.GetActiveCartByAnon(ctx, dbgen.GetActiveCartByAnonParams{AnonID: created.AnonID, TenantID: tenantID})
	default:
		return dbgen.Cart{}, invalidInput("anonId is required")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return s.createCart(ctx, created)
	}
	if err != nil {
		return dbgen.Cart{}, fmt.Errorf("load active cart: %w", err)
	}
	// Looking at a cart keeps it, but does not count as a change.
	if err := s.Q.ExtendCart(ctx, dbgen.ExtendCartParams{ID: cart.ID, TenantID: tenantID, ExpiresAt: created.ExpiresAt}); err != nil {
		return dbgen.Cart{}, fmt.Errorf("extend cart: %w", err)
	}
	return cart, nil
}

// createCart makes a cart. Of several requests of one customer only the first does.
func (s *Service) createCart(ctx context.Context, created dbgen.CreateCartParams) (cart dbgen.Cart, err error) {
	if !created.UserID.Valid {
		return s.Q.CreateCart(ctx, created)
	}
	err = s.InTx(ctx, func(s *Service) error {
		if err := s.Q.LockCustomerCart(ctx, dbgen.LockCustomerCartParams{UserID: created.UserID, TenantID: created.TenantID}); err != nil {
			return fmt.Errorf("lock the customer: %w", err)
		}
		cart, err = s.Q.GetActiveCartByUser(ctx, dbgen.GetActiveCartByUserParams{UserID: created.UserID, TenantID: created.TenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			cart, err = s.Q.CreateCart(ctx, created)
		}
		return err
	})
	return cart, err
}

// AddItem inserts or increments a cart item.
func (s *Service) AddItem(ctx context.Context, cartID string, productID string, variantID *string, qty int) error {
	return s.addItem(ctx, cartID, productID, variantID, qty, pgtype.UUID{})
}

// AddItemWithCampaign validates a flash-sale campaign on the server and keeps
// the campaign price attached to the cart line for checkout.
func (s *Service) AddItemWithCampaign(ctx context.Context, cartID string, productID string, variantID *string, qty int, campaignID string) error {
	id, err := toUUID(campaignID)
	if err != nil {
		return invalidInput("invalid campaign id")
	}
	return s.addItem(ctx, cartID, productID, variantID, qty, id)
}

func (s *Service) addItem(ctx context.Context, cartID string, productID string, variantID *string, qty int, campaignID pgtype.UUID) error {
	if err := validQty(qty); err != nil {
		return err
	}
	pID, err := toUUID(productID)
	if err != nil {
		return invalidInput("invalid product id")
	}
	var vID pgtype.UUID
	if variantID != nil && *variantID != "" {
		vID, err = toUUID(*variantID)
		if err != nil {
			return invalidInput("invalid variant id")
		}
	}
	return s.edit(ctx, cartID, strict, func(s *Service, cart dbgen.Cart) error {
		if !vID.Valid {
			// Product cards and flash sales add a product without naming a variant, but
			// an order needs one.
			if _, err := s.product(ctx, pID); err != nil {
				return err
			}
			variants, err := s.Q.ListVariantsByProduct(ctx, pID)
			if err != nil {
				return fmt.Errorf("list variants: %w", err)
			}
			if len(variants) > 1 {
				return &common.AppError{HTTPStatus: http.StatusBadRequest, Code: "VARIANT_REQUIRED", Message: "pilih varian di halaman produk terlebih dahulu"}
			}
			if len(variants) == 1 {
				vID = variants[0].ID
			}
		}
		return s.addLine(ctx, cart, pID, vID, qty, campaignID)
	})
}

func (s *Service) addLine(ctx context.Context, cart dbgen.Cart, pID, vID pgtype.UUID, qty int, campaignID pgtype.UUID) error {
	item, err := s.Q.FindCartItemByProductVariant(ctx, dbgen.FindCartItemByProductVariantParams{
		CartID:     cart.ID,
		ProductID:  pID,
		VariantID:  vID,
		CampaignID: campaignID,
	})
	if err == nil {
		return s.setQty(ctx, cart, item, item.Qty+int32(qty))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("find cart item: %w", err)
	}

	product, err := s.product(ctx, pID)
	if err != nil {
		return err
	}
	// Draft and archived products cannot be bought. product stays
	// unfiltered because existing lines (qty updates, voucher eligibility) must
	// still resolve; checkout re-checks the status of every line.
	if product.Status != "published" {
		return invalidInput("product is not available")
	}
	unitPrice := product.Price
	if campaignID.Valid {
		campaignPrice, err := s.flashSalePrice(ctx, campaignID, pID, qty)
		if err != nil {
			return err
		}
		unitPrice = campaignPrice
	}
	if vID.Valid {
		variant, err := s.variant(ctx, vID)
		if err != nil {
			return err
		}
		if !uuidEqual(variant.ProductID, pID) {
			return invalidInput("variant does not belong to product")
		}
		if !campaignID.Valid {
			unitPrice = variant.Price
		}
		if variant.Stock < int32(qty) {
			return invalidInput("variant out of stock")
		}
	} else if !product.InStock {
		return invalidInput("product out of stock")
	}
	if unitPrice < 0 {
		unitPrice = 0
	}
	if err := s.roomForLine(ctx, cart.ID); err != nil {
		return err
	}
	created, err := s.Q.CreateCartItem(ctx, dbgen.CreateCartItemParams{
		CartID:     cart.ID,
		ProductID:  pID,
		VariantID:  vID,
		CampaignID: campaignID,
		Title:      product.Title,
		Slug:       product.Slug,
		Qty:        int32(qty),
		UnitPrice:  unitPrice,
		Subtotal:   int64(qty) * unitPrice,
	})
	if err != nil {
		return fmt.Errorf("create cart item: %w", err)
	}
	return s.Pricer.afterEdit(ctx, s.Q, cart.ID, created.ID)
}

// MaxLines is the most different goods in one cart. Every line costs several queries at the
// checkout.
const MaxLines = 100

// ErrTooManyLines is shown to the shopper as it is.
func ErrTooManyLines() error {
	return &common.AppError{
		HTTPStatus: http.StatusConflict, Code: "CART_FULL", Message: "keranjang dapat berisi paling banyak 100 jenis barang; pesan sebagian terlebih dahulu",
		Details: map[string]any{"maxLines": MaxLines},
	}
}

func (s *Service) roomForLine(ctx context.Context, cartID pgtype.UUID) error {
	lines, err := s.Q.CountCartItems(ctx, cartID)
	if err != nil {
		return fmt.Errorf("count cart items: %w", err)
	}
	if lines >= MaxLines {
		return ErrTooManyLines()
	}
	return nil
}

// setQty changes a line of the cart after checking that the stock allows it.
func (s *Service) setQty(ctx context.Context, cart dbgen.Cart, item dbgen.CartItem, qty int32) error {
	if err := validQty(int(qty)); err != nil {
		return err
	}
	if item.CampaignID.Valid {
		if _, err := s.flashSalePrice(ctx, item.CampaignID, item.ProductID, int(qty)); err != nil {
			return err
		}
	}
	if item.VariantID.Valid {
		variant, err := s.variant(ctx, item.VariantID)
		if err != nil {
			return err
		}
		if variant.Stock < qty {
			return invalidInput("requested quantity exceeds available stock")
		}
	} else {
		product, err := s.product(ctx, item.ProductID)
		if err != nil {
			return err
		}
		if !product.InStock {
			return invalidInput("product out of stock")
		}
	}
	if _, err := s.Q.UpdateCartItemQty(ctx, dbgen.UpdateCartItemQtyParams{
		ID: item.ID, CartID: cart.ID, Qty: qty,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("cart item not found") // removed meanwhile
		}
		return fmt.Errorf("update cart item: %w", err)
	}
	return s.Pricer.afterEdit(ctx, s.Q, cart.ID, item.ID)
}

func (s *Service) product(ctx context.Context, id pgtype.UUID) (dbgen.GetProductForCartRow, error) {
	product, err := s.Q.GetProductForCart(ctx, dbgen.GetProductForCartParams{ID: id, TenantID: s.resolveTenant(ctx)})
	if errors.Is(err, pgx.ErrNoRows) {
		return product, notFound("product not found")
	}
	if err != nil {
		return product, fmt.Errorf("load product: %w", err)
	}
	return product, nil
}

func (s *Service) variant(ctx context.Context, id pgtype.UUID) (dbgen.GetVariantForCartRow, error) {
	variant, err := s.Q.GetVariantForCart(ctx, dbgen.GetVariantForCartParams{ID: id, TenantID: s.resolveTenant(ctx)})
	if errors.Is(err, pgx.ErrNoRows) {
		return variant, notFound("variant not found")
	}
	if err != nil {
		return variant, fmt.Errorf("load variant: %w", err)
	}
	return variant, nil
}

func (s *Service) flashSalePrice(ctx context.Context, campaignID, productID pgtype.UUID, qty int) (int64, error) {
	sale, err := s.Q.GetRunningFlashSaleItem(ctx, dbgen.GetRunningFlashSaleItemParams{CampaignID: campaignID, ProductID: productID, TenantID: s.resolveTenant(ctx)})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, invalidInput("flash sale is no longer active")
	}
	if err != nil {
		return 0, fmt.Errorf("load flash-sale price: %w", err)
	}
	if sale.StockLimit.Valid && sale.SoldCount+int32(qty) > sale.StockLimit.Int32 {
		return 0, invalidInput("flash sale stock is unavailable")
	}
	return sale.SalePrice, nil
}

// UpdateQty updates the quantity for a line of the cart.
func (s *Service) UpdateQty(ctx context.Context, cartID, itemID string, qty int) error {
	if err := validQty(qty); err != nil {
		return err
	}
	id, err := toUUID(itemID)
	if err != nil {
		return invalidInput("invalid item id")
	}
	return s.edit(ctx, cartID, strict, func(s *Service, cart dbgen.Cart) error {
		item, err := s.Q.GetCartItem(ctx, dbgen.GetCartItemParams{ID: id, CartID: cart.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("cart item not found")
		}
		if err != nil {
			return fmt.Errorf("load cart item: %w", err)
		}
		return s.setQty(ctx, cart, item, int32(qty))
	})
}

// RemoveItem deletes a line of the cart. Removing a line that is already gone is
// not an error.
func (s *Service) RemoveItem(ctx context.Context, cartID string, itemID string) error {
	id, err := toUUID(itemID)
	if err != nil {
		return invalidInput("invalid item id")
	}
	return s.edit(ctx, cartID, strict, func(s *Service, cart dbgen.Cart) error {
		if err := s.Q.DeleteCartItem(ctx, dbgen.DeleteCartItemParams{ID: id, CartID: cart.ID}); err != nil {
			return fmt.Errorf("delete cart item: %w", err)
		}
		return s.Pricer.afterEdit(ctx, s.Q, cart.ID, pgtype.UUID{})
	})
}

// AppliedVoucher is a voucher that applies to the cart's current lines.
type AppliedVoucher struct {
	Voucher dbgen.Voucher
	// Subtotal is what the lines cost before the voucher, after bundle discounts.
	Subtotal int64
	Discount int64
}

// ApplyVoucher validates a voucher on the cart's lines and attaches it.
func (s *Service) ApplyVoucher(ctx context.Context, cartID string, code string) (AppliedVoucher, error) {
	if code == "" {
		return AppliedVoucher{}, invalidInput("voucher code required")
	}
	var applied AppliedVoucher
	err := s.edit(ctx, cartID, lenient, func(s *Service, cart dbgen.Cart) error {
		var err error
		applied, err = s.evaluateVoucher(ctx, cart, code)
		// Codes are usually in capitals, which people do not type.
		var unknown *voucher.Rejection
		if upper := strings.ToUpper(strings.TrimSpace(code)); upper != code && errors.As(err, &unknown) && unknown.Reason == voucher.ReasonNotFound {
			applied, err = s.evaluateVoucher(ctx, cart, upper)
		}
		if err != nil {
			return err
		}
		return s.setVoucher(ctx, cart, pgtype.Text{String: applied.Voucher.Code, Valid: true})
	})
	return applied, err
}

// RemoveVoucher clears an applied voucher.
func (s *Service) RemoveVoucher(ctx context.Context, cartID string) error {
	return s.edit(ctx, cartID, lenient, func(s *Service, cart dbgen.Cart) error {
		return s.setVoucher(ctx, cart, pgtype.Text{})
	})
}

func (s *Service) setVoucher(ctx context.Context, cart dbgen.Cart, code pgtype.Text) error {
	if err := s.Q.UpdateCartVoucher(ctx, dbgen.UpdateCartVoucherParams{ID: cart.ID, TenantID: cart.TenantID, AppliedVoucherCode: code}); err != nil {
		return fmt.Errorf("update cart voucher: %w", err)
	}
	return nil
}

// Merge moves guest cart items into the user's active cart returning the resulting cart identifier.
// Merging the active cart itself changes nothing.
func (s *Service) Merge(ctx context.Context, guestCartID string, userID string) (string, error) {
	uID, err := toUUID(userID)
	if err != nil {
		return "", common.ErrUnauthorized()
	}
	ctx = common.WithUserID(ctx, userID)
	var merged string
	err = s.InTx(ctx, func(s *Service) error {
		guestCart, err := s.cartFor(ctx, guestCartID, strict)
		if err != nil {
			return err
		}
		// Another merge of the same cart waits here, and then sees that it has ended.
		if guestCart, err = s.Q.GetCartByIDForUpdate(ctx, dbgen.GetCartByIDForUpdateParams{ID: guestCart.ID, TenantID: guestCart.TenantID}); err != nil {
			return fmt.Errorf("lock guest cart: %w", err)
		}
		userCart, err := s.EnsureCart(ctx, &userID, nil)
		if err != nil {
			return err
		}
		merged = uuidString(userCart.ID)
		if guestCart.ID == userCart.ID || guestCart.UserID.Valid && !guestCart.ExpiresAt.Time.After(s.now()) {
			return nil // merged before
		}
		return s.merge(ctx, guestCart, userCart, uID)
	})
	return merged, err
}

func (s *Service) merge(ctx context.Context, guestCart, userCart dbgen.Cart, userID pgtype.UUID) error {
	// After the guest cart, always in this order.
	if _, err := s.Q.GetCartByIDForUpdate(ctx, dbgen.GetCartByIDForUpdateParams{ID: userCart.ID, TenantID: userCart.TenantID}); err != nil {
		return fmt.Errorf("lock cart: %w", err)
	}
	guestItems, err := s.Q.ListCartItems(ctx, guestCart.ID)
	if err != nil {
		return fmt.Errorf("list guest cart: %w", err)
	}
	for _, item := range oneLineEach(guestItems) {
		if err := s.mergeLine(ctx, userCart.ID, item); err != nil {
			return err
		}
	}
	if s.Pricer.Bundles {
		if err := s.Q.MoveCartBundles(ctx, dbgen.MoveCartBundlesParams{ToCart: userCart.ID, FromCart: guestCart.ID}); err != nil {
			return fmt.Errorf("move bundles: %w", err)
		}
	}
	if err := s.Q.DeleteMergedCartItems(ctx, guestCart.ID); err != nil {
		return fmt.Errorf("empty guest cart: %w", err)
	}
	if err := s.Q.TouchCart(ctx, dbgen.TouchCartParams{ID: userCart.ID, TenantID: userCart.TenantID, ExpiresAt: s.expiry()}); err != nil {
		return fmt.Errorf("touch cart: %w", err)
	}
	if err := s.Q.EndMergedCart(ctx, dbgen.EndMergedCartParams{
		ID: guestCart.ID, TenantID: guestCart.TenantID, UserID: userID,
	}); err != nil {
		return fmt.Errorf("end guest cart: %w", err)
	}
	return nil
}

// oneLineEach adds up the lines of the same goods. There can be two after a sale has ended.
func oneLineEach(items []dbgen.ListCartItemsRow) []dbgen.ListCartItemsRow {
	type goods struct{ product, variant, campaign pgtype.UUID }
	var out []dbgen.ListCartItemsRow
	at := map[goods]int{}
	for _, item := range items {
		key := goods{item.ProductID, item.VariantID, item.CampaignID}
		if i, ok := at[key]; ok {
			out[i].Qty = int32(min(int64(out[i].Qty)+int64(item.Qty), maxQty))
			out[i].Subtotal = int64(out[i].Qty) * out[i].UnitPrice
			continue
		}
		at[key] = len(out)
		out = append(out, item)
	}
	return out
}

// mergeLine brings one line into the cart. When both have the product, the larger
// quantity stays.
func (s *Service) mergeLine(ctx context.Context, cartID pgtype.UUID, item dbgen.ListCartItemsRow) error {
	existing, err := s.Q.FindCartItemByProductVariant(ctx, dbgen.FindCartItemByProductVariantParams{
		CartID: cartID, ProductID: item.ProductID, VariantID: item.VariantID, CampaignID: item.CampaignID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if full := s.roomForLine(ctx, cartID); full != nil {
			if common.IsAppError(full) {
				return nil // the customer's own goods stay; there is no more room
			}
			return full
		}
		_, err = s.Q.CreateCartItem(ctx, dbgen.CreateCartItemParams{
			CartID: cartID, ProductID: item.ProductID, VariantID: item.VariantID, CampaignID: item.CampaignID,
			Title: item.Title, Slug: item.Slug, Qty: item.Qty, UnitPrice: item.UnitPrice, Subtotal: item.Subtotal,
		})
	case err == nil:
		var own int64
		own, err = s.Q.SumCartItemQty(ctx, dbgen.SumCartItemQtyParams{CartID: cartID, ProductID: item.ProductID, VariantID: item.VariantID, CampaignID: item.CampaignID})
		if more := int64(item.Qty) - own; err == nil && more > 0 {
			_, err = s.Q.UpdateCartItemQty(ctx, dbgen.UpdateCartItemQtyParams{ID: existing.ID, CartID: cartID, Qty: existing.Qty + int32(more)})
		}
	}
	if err != nil {
		return fmt.Errorf("merge cart line: %w", err)
	}
	return nil
}

// voucherError maps a voucher rejection to the cart contract: always 400, with
// the codes docs/contracts/cart.md lists. Unknown codes and codes owned by
// another tenant are indistinguishable.
func voucherError(rejection *voucher.Rejection) error {
	code, message := "VOUCHER_INVALID", "voucher tidak valid"
	switch rejection.Reason {
	case voucher.ReasonNotFound:
		message = "voucher tidak ditemukan"
	case voucher.ReasonNotStarted:
		message = "voucher belum berlaku"
	case voucher.ReasonExpired:
		message = "voucher sudah berakhir"
	case voucher.ReasonUsageLimit:
		message = "kuota voucher sudah habis"
	case voucher.ReasonNoEligibleItems:
		message = "voucher tidak berlaku untuk produk di keranjang"
	case voucher.ReasonMinSpend:
		code, message = "VOUCHER_MIN_SPEND", "belum memenuhi minimum belanja voucher"
	case voucher.ReasonPerUserLimit:
		code, message = "VOUCHER_ALREADY_USED", "voucher sudah pernah digunakan"
	}
	details := map[string]any{"reason": string(rejection.Reason)}
	if rejection.Reason == voucher.ReasonMinSpend {
		details["minSpend"] = rejection.MinSpend
	}
	return &common.AppError{
		Code: code, Message: message, HTTPStatus: http.StatusBadRequest,
		Err: fmt.Errorf("%w: %w", ErrInvalidInput, rejection), Details: details,
	}
}

// evaluateVoucher prices code against the cart's current lines through
// voucher.Evaluate, the rule the checkout applies too.
func (s *Service) evaluateVoucher(ctx context.Context, cart dbgen.Cart, code string) (AppliedVoucher, error) {
	if code == "" {
		return AppliedVoucher{}, invalidInput("voucher code required")
	}
	priced, err := s.Pricer.Load(ctx, s.Q, cart.ID)
	if err != nil {
		return AppliedVoucher{}, err
	}
	if len(priced.Items) == 0 {
		return AppliedVoucher{}, invalidInput("cart empty")
	}
	return s.voucherOn(ctx, cart, priced, code)
}

// voucherDiscount is what the voucher in the cart saves. One that stopped applying saves
// nothing here; the checkout draft tells the shopper why.
func (s *Service) voucherDiscount(ctx context.Context, cart dbgen.Cart, priced Priced) (int64, error) {
	if cart.AppliedVoucherCode.String == "" || len(priced.Items) == 0 {
		return 0, nil
	}
	applied, err := s.voucherOn(ctx, cart, priced, cart.AppliedVoucherCode.String)
	var rejected *common.AppError
	if err != nil && !errors.As(err, &rejected) {
		return 0, err
	}
	return applied.Discount, nil
}

func (s *Service) voucherOn(ctx context.Context, cart dbgen.Cart, priced Priced, code string) (AppliedVoucher, error) {
	ev, err := voucher.Evaluate(ctx, s.Q, s.now(), s.VoucherPerUserLimitDefault, voucher.EvaluateInput{
		TenantID: s.resolveTenant(ctx),
		Code:     code,
		UserID:   cart.UserID,
		Lines:    priced.VoucherLines(),
	})
	if err != nil {
		var rejection *voucher.Rejection
		if errors.As(err, &rejection) {
			return AppliedVoucher{}, voucherError(rejection)
		}
		return AppliedVoucher{}, err
	}
	return AppliedVoucher{Voucher: ev.Voucher, Subtotal: priced.Subtotal() - priced.BundleDiscount(), Discount: ev.Discount}, nil
}

// WeightLines converts cart lines to the lines shipping is quoted for.
func WeightLines(items []dbgen.ListCartItemsRow) []shipping.WeightLine {
	lines := make([]shipping.WeightLine, 0, len(items))
	for _, it := range items {
		lines = append(lines, shipping.WeightLine{Qty: it.Qty, WeightGram: it.WeightGram})
	}
	return lines
}

func toUUID(value string) (pgtype.UUID, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, nil
}

func uuidString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return uuid.UUID(id.Bytes).String()
}

// ToUUID converts a string representation of a UUID into pgtype.UUID.
func ToUUID(value string) (pgtype.UUID, error) {
	return toUUID(value)
}

// UUIDString converts a pgtype.UUID into a canonical string.
func UUIDString(id pgtype.UUID) string {
	return uuidString(id)
}

// UUIDEqual reports whether two UUID values are both valid and identical.
func UUIDEqual(a, b pgtype.UUID) bool {
	return uuidEqual(a, b)
}

// EvaluateVoucher exposes voucher calculation for other services without mutating state.
func (s *Service) EvaluateVoucher(ctx context.Context, cartID pgtype.UUID, code string) (int64, dbgen.Voucher, error) {
	if s == nil {
		return 0, dbgen.Voucher{}, errors.New("cart service not configured")
	}
	row, err := s.Q.GetCartByID(ctx, dbgen.GetCartByIDParams{ID: cartID, TenantID: s.resolveTenant(ctx)})
	if err != nil {
		return 0, dbgen.Voucher{}, err
	}
	cart := dbgen.Cart{
		ID:                 row.ID,
		UserID:             row.UserID,
		AnonID:             row.AnonID,
		AppliedVoucherCode: row.AppliedVoucherCode,
		CreatedAt:          row.CreatedAt,
		UpdatedAt:          row.UpdatedAt,
		ExpiresAt:          row.ExpiresAt,
	}
	applied, err := s.evaluateVoucher(ctx, cart, code)
	return applied.Discount, applied.Voucher, err
}

func uuidEqual(a, b pgtype.UUID) bool {
	if !a.Valid || !b.Valid {
		return false
	}
	return a.Bytes == b.Bytes
}
