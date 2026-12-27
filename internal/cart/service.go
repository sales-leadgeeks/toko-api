package cart

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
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
	// ownerOnly carts need the token of their customer.
	ownerOnly access = iota
	// ownerOrNoToken also serves requests without a signed-in customer, because
	// clients read a cart by id and change its voucher without sending a token.
	ownerOrNoToken
)

// cartFor loads a cart of the request's tenant that the caller may use. Another
// customer's cart is reported like one that does not exist.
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
	case who == ownerOrNoToken:
		return cart, nil
	default:
		return dbgen.Cart{}, common.ErrUnauthorized()
	}
}

// touch restarts the cart's expiry. A cart that could not be touched only expires
// earlier, so an error is not returned.
func (s *Service) touch(ctx context.Context, cart dbgen.Cart) {
	expires := pgtype.Timestamptz{Time: s.now().Add(s.ttl()), Valid: true}
	_ = s.Q.TouchCart(ctx, dbgen.TouchCartParams{ID: cart.ID, TenantID: cart.TenantID, ExpiresAt: expires})
}

// Service encapsulates cart domain operations.
type Service struct {
	Q                          *dbgen.Queries
	TTL                        time.Duration
	Now                        func() time.Time
	VoucherPerUserLimitDefault int
	DefaultTenantID            pgtype.UUID
	Pool                       *pgxpool.Pool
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
		return s.Q.CreateCart(ctx, created)
	}
	if err != nil {
		return dbgen.Cart{}, fmt.Errorf("load active cart: %w", err)
	}
	s.touch(ctx, cart)
	return cart, nil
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
	cart, err := s.cartFor(ctx, cartID, ownerOnly)
	if err != nil {
		return err
	}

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
	if _, err := s.Q.CreateCartItem(ctx, dbgen.CreateCartItemParams{
		CartID:     cart.ID,
		ProductID:  pID,
		VariantID:  vID,
		CampaignID: campaignID,
		Title:      product.Title,
		Slug:       product.Slug,
		Qty:        int32(qty),
		UnitPrice:  unitPrice,
		Subtotal:   int64(qty) * unitPrice,
	}); err != nil {
		return fmt.Errorf("create cart item: %w", err)
	}
	s.touch(ctx, cart)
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
		ID: item.ID, CartID: cart.ID, Qty: qty, Subtotal: int64(qty) * item.UnitPrice,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("cart item not found") // removed meanwhile
		}
		return fmt.Errorf("update cart item: %w", err)
	}
	s.touch(ctx, cart)
	return nil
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
	if s.Pool == nil {
		return 0, errors.New("flash-sale pricing is not configured")
	}
	var salePrice int64
	var stockLimit pgtype.Int4
	var soldCount int32
	err := s.Pool.QueryRow(ctx, `SELECT i.sale_price,i.stock_limit,i.sold_count FROM flash_sale_items i JOIN flash_sale_campaigns c ON c.id=i.campaign_id WHERE i.campaign_id=$1 AND i.product_id=$2 AND c.tenant_id=$3 AND c.status IN ('SCHEDULED','ACTIVE') AND c.starts_at <= now() AND c.ends_at > now()`, campaignID, productID, s.resolveTenant(ctx)).Scan(&salePrice, &stockLimit, &soldCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, invalidInput("flash sale is no longer active")
	}
	if err != nil {
		return 0, fmt.Errorf("load flash-sale price: %w", err)
	}
	if stockLimit.Valid && soldCount+int32(qty) > stockLimit.Int32 {
		return 0, invalidInput("flash sale stock is unavailable")
	}
	return salePrice, nil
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
	cart, err := s.cartFor(ctx, cartID, ownerOnly)
	if err != nil {
		return err
	}
	item, err := s.Q.GetCartItem(ctx, dbgen.GetCartItemParams{ID: id, CartID: cart.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound("cart item not found")
	}
	if err != nil {
		return fmt.Errorf("load cart item: %w", err)
	}
	return s.setQty(ctx, cart, item, int32(qty))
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

// RefreshPrices gives the lines of a cart their current prices and returns what
// changed. The shopper sees the new prices before paying them: reading the cart and
// the checkout draft call it, and the checkout refuses a price that rose since.
func RefreshPrices(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID) ([]PriceChange, error) {
	rows, err := q.RefreshCartPrices(ctx, cartID)
	if err != nil {
		return nil, fmt.Errorf("refresh cart prices: %w", err)
	}
	changes := make([]PriceChange, 0, len(rows))
	for _, row := range rows {
		changes = append(changes, PriceChange{
			ItemID: UUIDString(row.ID), ProductID: UUIDString(row.ProductID), VariantID: nullableUUID(row.VariantID),
			Title: row.Title, From: row.OldPrice, To: row.Price,
		})
	}
	return changes, nil
}

// RemoveItem deletes a line of the cart. Removing a line that is already gone is
// not an error.
func (s *Service) RemoveItem(ctx context.Context, cartID string, itemID string) error {
	id, err := toUUID(itemID)
	if err != nil {
		return invalidInput("invalid item id")
	}
	cart, err := s.cartFor(ctx, cartID, ownerOnly)
	if err != nil {
		return err
	}
	if err := s.Q.DeleteCartItem(ctx, dbgen.DeleteCartItemParams{ID: id, CartID: cart.ID}); err != nil {
		return fmt.Errorf("delete cart item: %w", err)
	}
	s.touch(ctx, cart)
	return nil
}

// AppliedVoucher is a voucher that applies to the cart's current lines.
type AppliedVoucher struct {
	Voucher  dbgen.Voucher
	Subtotal int64
	Discount int64
}

// ApplyVoucher validates a voucher on the cart's lines and attaches it.
func (s *Service) ApplyVoucher(ctx context.Context, cartID string, code string) (AppliedVoucher, error) {
	if code == "" {
		return AppliedVoucher{}, invalidInput("voucher code required")
	}
	cart, err := s.cartFor(ctx, cartID, ownerOrNoToken)
	if err != nil {
		return AppliedVoucher{}, err
	}
	applied, err := s.evaluateVoucher(ctx, cart, code)
	if err != nil {
		return AppliedVoucher{}, err
	}
	if err := s.setVoucher(ctx, cart, pgtype.Text{String: applied.Voucher.Code, Valid: true}); err != nil {
		return AppliedVoucher{}, err
	}
	s.touch(ctx, cart)
	return applied, nil
}

// RemoveVoucher clears an applied voucher.
func (s *Service) RemoveVoucher(ctx context.Context, cartID string) error {
	cart, err := s.cartFor(ctx, cartID, ownerOrNoToken)
	if err != nil {
		return err
	}
	if err := s.setVoucher(ctx, cart, pgtype.Text{}); err != nil {
		return err
	}
	s.touch(ctx, cart)
	return nil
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
	guestCart, err := s.cartFor(ctx, guestCartID, ownerOnly)
	if err != nil {
		return "", err
	}
	userCart, err := s.EnsureCart(ctx, &userID, nil)
	if err != nil {
		return "", err
	}
	if guestCart.ID == userCart.ID {
		return uuidString(userCart.ID), nil
	}
	guestItems, err := s.Q.ListCartItems(ctx, guestCart.ID)
	if err != nil {
		return "", err
	}
	for _, item := range guestItems {
		existing, err := s.Q.FindCartItemByProductVariant(ctx, dbgen.FindCartItemByProductVariantParams{
			CartID:     userCart.ID,
			ProductID:  item.ProductID,
			VariantID:  item.VariantID,
			CampaignID: item.CampaignID,
		})
		if err == nil {
			if existing.Qty < item.Qty {
				_, err = s.Q.UpdateCartItemQty(ctx, dbgen.UpdateCartItemQtyParams{ID: existing.ID, CartID: userCart.ID, Qty: item.Qty, Subtotal: int64(item.Qty) * existing.UnitPrice})
				if err != nil {
					return "", err
				}
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		if _, err := s.Q.CreateCartItem(ctx, dbgen.CreateCartItemParams{
			CartID:     userCart.ID,
			ProductID:  item.ProductID,
			VariantID:  item.VariantID,
			CampaignID: item.CampaignID,
			Title:      item.Title,
			Slug:       item.Slug,
			Qty:        item.Qty,
			UnitPrice:  item.UnitPrice,
			Subtotal:   item.Subtotal,
		}); err != nil {
			return "", err
		}
	}
	s.touch(ctx, userCart)
	_ = s.Q.TouchCart(ctx, dbgen.TouchCartParams{ID: guestCart.ID, TenantID: guestCart.TenantID, ExpiresAt: pgtype.Timestamptz{Time: s.now(), Valid: true}})
	_ = s.setVoucher(ctx, guestCart, pgtype.Text{})
	_ = s.Q.TransferCartToUser(ctx, dbgen.TransferCartToUserParams{ID: guestCart.ID, TenantID: guestCart.TenantID, UserID: uID})
	return uuidString(userCart.ID), nil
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
	items, subtotal, err := s.loadCartItems(ctx, cart.ID)
	if err != nil {
		return AppliedVoucher{}, err
	}
	ev, err := voucher.Evaluate(ctx, s.Q, s.now(), s.VoucherPerUserLimitDefault, voucher.EvaluateInput{
		TenantID: s.resolveTenant(ctx),
		Code:     code,
		UserID:   cart.UserID,
		Lines:    VoucherLines(items),
	})
	if err != nil {
		var rejection *voucher.Rejection
		if errors.As(err, &rejection) {
			return AppliedVoucher{}, voucherError(rejection)
		}
		return AppliedVoucher{}, err
	}
	return AppliedVoucher{Voucher: ev.Voucher, Subtotal: subtotal, Discount: ev.Discount}, nil
}

// VoucherLines converts cart lines to the lines a voucher is evaluated on, with
// the amounts pricing.Compute charges for them.
func VoucherLines(items []dbgen.ListCartItemsRow) []voucher.Line {
	lines := make([]voucher.Line, 0, len(items))
	for _, it := range items {
		lines = append(lines, voucher.Line{ProductID: it.ProductID, Subtotal: int64(it.Qty) * it.UnitPrice})
	}
	return lines
}

// WeightLines converts cart lines to the lines shipping is quoted for.
func WeightLines(items []dbgen.ListCartItemsRow) []shipping.WeightLine {
	lines := make([]shipping.WeightLine, 0, len(items))
	for _, it := range items {
		lines = append(lines, shipping.WeightLine{Qty: it.Qty, WeightGram: it.WeightGram})
	}
	return lines
}

func (s *Service) loadCartItems(ctx context.Context, cartID pgtype.UUID) ([]dbgen.ListCartItemsRow, int64, error) {
	items, err := s.Q.ListCartItems(ctx, cartID)
	if err != nil {
		return nil, 0, err
	}
	if len(items) == 0 {
		return nil, 0, invalidInput("cart empty")
	}
	var subtotal int64
	for _, it := range items {
		subtotal += int64(it.Qty) * it.UnitPrice
	}
	return items, subtotal, nil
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
