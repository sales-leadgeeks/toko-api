package checkout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/cart"
	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/payment"
	"github.com/noah-isme/backend-toko/internal/pricing"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/tenant"
	"github.com/noah-isme/backend-toko/internal/voucher"
)

// allowedPaymentMethods mirrors the contract enum in
// docs/contracts/checkout.md.
var allowedPaymentMethods = map[string]struct{}{
	"bank_transfer":   {},
	"virtual_account": {},
	"credit_card":     {},
	"ewallet_gopay":   {},
	"ewallet_ovo":     {},
	"ewallet_dana":    {},
}

// Input is the request shape for POST /api/v1/checkout, matching the contract.
// The shipping price is always quoted on the server from ShippingService
// ("<courier>-<service>") and the stored address. ShippingCost is optional and
// only asserts the price the shopper was shown: Create refuses a request whose
// ShippingCost differs from the server quote, and never charges it.
type Input struct {
	CartID            string  `json:"cartId"`
	ShippingAddressID string  `json:"shippingAddressId"`
	ShippingService   string  `json:"shippingService"`
	ShippingCost      *int64  `json:"shippingCost"`
	PaymentMethod     string  `json:"paymentMethod"`
	Notes             *string `json:"notes"`
	// ExpectedTotal is the total the shopper agreed to. A higher one is refused.
	ExpectedTotal *int64 `json:"expectedTotal"`
	// IdempotencyKey is the Idempotency-Key header; it names one checkout attempt.
	IdempotencyKey string `json:"-"`
}

// Output is the response shape for POST /api/v1/checkout, matching the contract.
type Output struct {
	OrderID       string     `json:"orderId"`
	OrderNumber   string     `json:"orderNumber"`
	Status        string     `json:"status"`
	Total         int64      `json:"total"`
	Currency      string     `json:"currency"`
	PaymentMethod string     `json:"paymentMethod"`
	PaymentURL    string     `json:"paymentUrl"`
	PaymentExpiry *time.Time `json:"paymentExpiry"`
	CreatedAt     time.Time  `json:"createdAt"`
	// Replayed is set when an earlier attempt with the same key created the order.
	Replayed bool `json:"-"`
}

func (o *Output) setPayment(pay dbgen.Payment) {
	if pay.RedirectUrl.Valid {
		o.PaymentURL = pay.RedirectUrl.String
	}
	if pay.ExpiresAt.Valid {
		t := pay.ExpiresAt.Time
		o.PaymentExpiry = &t
	}
}

// DraftOutput is the checkout review payload: everything the shopper needs to
// confirm before an order exists. Field names mirror the storefront's
// OrderDraftSchema.
type DraftOutput struct {
	CartID         string              `json:"cartId"`
	Address        DraftAddress        `json:"address"`
	ShippingOption DraftShippingOption `json:"shippingOption"`
	PaymentMethod  string              `json:"paymentMethod,omitempty"`
	Notes          string              `json:"notes,omitempty"`
	Totals         DraftTotals         `json:"totals"`
	// Voucher is present when the cart has a voucher.
	Voucher *DraftVoucher `json:"voucher,omitempty"`
	// Bundles are part of the discount in Totals.
	Bundles []cart.Bundle `json:"bundles"`
	// PriceChanges are the lines that changed since the shopper last saw the cart.
	PriceChanges []cart.PriceChange `json:"priceChanges"`
}

// DraftVoucher tells the review page whether the cart's voucher applies.
type DraftVoucher struct {
	Code     string             `json:"code"`
	Applied  bool               `json:"applied"`
	Discount int64              `json:"discount"`
	Error    *DraftVoucherError `json:"error,omitempty"`
}

// DraftVoucherError carries the code POST /checkout would answer with.
type DraftVoucherError struct {
	Code     string `json:"code"`
	Reason   string `json:"reason"`
	MinSpend *int64 `json:"minSpend,omitempty"`
}

type DraftAddress struct {
	ReceiverName string `json:"receiverName"`
	Phone        string `json:"phone"`
	AddressLine1 string `json:"addressLine1"`
	AddressLine2 string `json:"addressLine2,omitempty"`
	City         string `json:"city"`
	Province     string `json:"province"`
	PostalCode   string `json:"postalCode"`
	Country      string `json:"country"`
}

type DraftShippingOption struct {
	ID      string `json:"id"`
	Courier string `json:"courier"`
	Service string `json:"service"`
	// ETD and Cost come from the server quote; ETD is omitted when the
	// provider did not return one.
	ETD  string `json:"etd,omitempty"`
	Cost int64  `json:"cost"`
	// WeightGram is the parcel weight the quote was made for.
	WeightGram int `json:"weightGram"`
}

type DraftTotals struct {
	Subtotal int64 `json:"subtotal"`
	Discount int64 `json:"discount"`
	Tax      int64 `json:"tax"`
	Shipping int64 `json:"shipping"`
	Total    int64 `json:"total"`
}

type Service struct {
	Q                       *dbgen.Queries
	Pool                    *pgxpool.Pool
	PaymentSvc              *payment.Service
	Shipping                *shipping.Quoter // server-side shipping quotes; nil makes checkout and draft answer 503
	Vouchers                *voucher.Service // evaluates the cart's voucher; nil refuses carts that have one
	TaxBps                  int
	Currency                string
	Events                  *events.Bus
	InventoryReservationTTL time.Duration
	// ReserveVouchers counts a voucher use when the order is created instead of
	// when it is paid (VOUCHER_RESERVE_AT_CHECKOUT).
	ReserveVouchers bool
	// Pricer is the one of the cart.
	Pricer cart.Pricer
	// RequireIdempotencyKey refuses checkouts without an Idempotency-Key
	// (CHECKOUT_REQUIRE_IDEMPOTENCY_KEY). Without it they are served and counted.
	RequireIdempotencyKey bool
	// MaxUnpaidOrders is how many orders of one customer may wait for payment, each of
	// which holds stock. 0 is no limit.
	MaxUnpaidOrders int
	// MaxOrdersPerDay limits the orders of a customer in 24 hours, cancelled ones included.
	MaxOrdersPerDay int
	// Logger is optional; nil disables checkout warnings.
	Logger *zerolog.Logger
}

// intentCreator is the slice of *payment.Service that checkout needs.
type intentCreator interface {
	CreateIntent(ctx context.Context, orderID string, amount int64, channel, cbBase string) (dbgen.Payment, error)
}

// attachPaymentIntent asks the provider for a payment intent and copies its
// redirect URL and expiry into out. A provider error is logged, not returned:
// the order stays pending_payment with an empty paymentUrl and a nil
// paymentExpiry, and the customer can retry via POST /payments/intent.
func attachPaymentIntent(ctx context.Context, creator intentCreator, logger *zerolog.Logger, out *Output, amount int64, method string) {
	pay, err := creator.CreateIntent(ctx, out.OrderID, amount, method, "")
	if err != nil {
		if logger != nil {
			logger.Warn().Err(err).Str("orderId", out.OrderID).Msg("checkout: payment intent not created; customer can retry via POST /payments/intent")
		}
		return
	}
	out.setPayment(pay)
}

// Create places the order for one checkout attempt. A repeated attempt (same
// IdempotencyKey and request) is answered with the order it already created,
// before the address, shipping, price or stock is looked at again.
func (s *Service) Create(ctx context.Context, userID *string, in Input) (Output, error) {
	if s == nil || s.Q == nil || s.Pool == nil {
		return Output{}, errors.New("checkout service not configured")
	}
	if userID == nil || *userID == "" {
		return Output{}, common.ErrUnauthorized()
	}
	if in.CartID == "" {
		return Output{}, common.ErrBadRequest("cartId is required")
	}
	if in.ShippingAddressID == "" {
		return Output{}, common.ErrBadRequest("shippingAddressId is required")
	}
	if in.ShippingService == "" {
		return Output{}, common.ErrBadRequest("shippingService is required")
	}
	if _, ok := allowedPaymentMethods[in.PaymentMethod]; !ok {
		return Output{}, common.ErrBadRequest(fmt.Sprintf("unsupported paymentMethod: %q", in.PaymentMethod))
	}

	if err := checkNotes(in.Notes); err != nil {
		return Output{}, err
	}

	tenantID, ok := tenant.FromContext(ctx)
	if !ok || tenantID == "" {
		return Output{}, common.ErrMissingTenant()
	}
	tID, err := cart.ToUUID(tenantID)
	if err != nil {
		return Output{}, common.ErrMissingTenant()
	}
	cID, err := cart.ToUUID(in.CartID)
	if err != nil {
		return Output{}, common.ErrBadRequest("invalid cart id")
	}
	uID, err := cart.ToUUID(*userID)
	if err != nil {
		return Output{}, common.ErrUnauthorized()
	}
	addrID, err := cart.ToUUID(in.ShippingAddressID)
	if err != nil {
		return Output{}, common.ErrBadRequest("invalid shipping address id")
	}
	if err := common.ValidateIdempotencyKey(in.IdempotencyKey); err != nil {
		return Output{}, err
	}
	if in.IdempotencyKey == "" {
		if s.RequireIdempotencyKey {
			return Output{}, errIdempotencyKeyRequired()
		}
		obs.IncCheckoutWithoutKey()
		if s.Logger != nil {
			s.Logger.Info().Str("cartId", in.CartID).Msg("checkout: request without Idempotency-Key")
		}
	}
	att := newAttempt(tID, uID, cID, addrID, in)
	if existing, found, err := att.find(ctx, s.Q); err != nil {
		return Output{}, err
	} else if found {
		return s.replay(ctx, existing, in), nil
	}

	addrRow, err := s.address(ctx, addrID, uID)
	if err != nil {
		return Output{}, err
	}
	if _, err := usableCart(uID, func() (dbgen.Cart, error) {
		return s.Q.GetCartByID(ctx, dbgen.GetCartByIDParams{ID: cID, TenantID: tID})
	}); err != nil {
		return Output{}, err
	}
	shippingAddress := toJSON(map[string]any{
		"receiverName": textVal(addrRow.ReceiverName),
		"phone":        textVal(addrRow.Phone),
		"country":      textVal(addrRow.Country),
		"province":     textVal(addrRow.Province),
		"city":         textVal(addrRow.City),
		"postalCode":   textVal(addrRow.PostalCode),
		"addressLine1": textVal(addrRow.AddressLine1),
		"addressLine2": textVal(addrRow.AddressLine2),
	})
	order, err := s.placeOrder(ctx, att, cID, in, textVal(addrRow.City), shippingAddress)
	var already errAlreadyOrdered
	if errors.As(err, &already) {
		return s.replay(ctx, already.order, in), nil
	}
	if err != nil {
		return Output{}, err
	}
	out := s.output(order.Order, in.PaymentMethod)

	// A provider failure leaves the order PENDING_PAYMENT with an empty
	// paymentUrl, per docs/contracts/checkout.md: the customer retries via
	// POST /payments/intent. The reserved stock is not stranded: an order
	// without a payment is expired once created_at + PAYMENT_INTENT_EXPIRES_MIN (plus
	// grace) has passed by the checkout-expiry job (internal/jobs), which
	// releases its stock.
	if s.PaymentSvc != nil {
		attachPaymentIntent(ctx, s.PaymentSvc, s.Logger, &out, out.Total, in.PaymentMethod)
	}

	// After the payment intent, so that the mail can link to it.
	s.Events.DispatchLogged(ctx, order.created)
	return out, nil
}

// address loads an address of the customer. An address of somebody else is
// reported like one that does not exist.
func (s *Service) address(ctx context.Context, id, userID pgtype.UUID) (dbgen.Address, error) {
	row, err := s.Q.GetAddressByID(ctx, dbgen.GetAddressByIDParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, common.ErrBadRequest("shipping address not found")
	}
	if err != nil {
		return row, fmt.Errorf("load shipping address: %w", err)
	}
	return row, nil
}

// usableCart returns the cart load finds when the customer may order it: a guest
// cart or the customer's own. Any other cart is reported like one that does not
// exist.
func usableCart(userID pgtype.UUID, load func() (dbgen.Cart, error)) (dbgen.Cart, error) {
	row, err := load()
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.UserID.Valid && row.UserID != userID {
		return dbgen.Cart{}, common.ErrBadRequest("cart not found")
	}
	if err != nil {
		return dbgen.Cart{}, fmt.Errorf("load cart: %w", err)
	}
	if row.ExpiresAt.Valid && !row.ExpiresAt.Time.After(time.Now()) {
		return dbgen.Cart{}, common.ErrBadRequest("cart not found") // nor does GET /carts/{id} show it
	}
	return row, nil
}

// lineDetails names the cart line an error is about.
func lineDetails(it dbgen.ListCartItemsRow) map[string]any {
	return map[string]any{"productId": cart.UUIDString(it.ProductID), "slug": it.Slug}
}

func errOutOfStock(message string, it dbgen.ListCartItemsRow) error {
	return &common.AppError{HTTPStatus: http.StatusBadRequest, Code: "OUT_OF_STOCK", Message: message, Details: lineDetails(it)}
}

// errCartChanged asks the shopper to try again: the cart or its voucher kept
// changing while the order was being placed.
var errCartChanged = &common.AppError{
	HTTPStatus: http.StatusConflict,
	Code:       "CONFLICT",
	Message:    "the cart changed during checkout, please retry",
	Details:    map[string]any{"retryable": true},
}

// The checkout page shows this text as it is.
const priceChangedMessage = "harga berubah, buka keranjang untuk melihat harga terbaru, lalu lanjutkan checkout"

// errPriceChanged asks the shopper to look at the new prices, which reading the cart or
// the draft shows. A price that fell is simply charged.
func errPriceChanged(changes cart.Changes) error {
	details := map[string]any{"items": changes.Lines, "retryable": true}
	if len(changes.Bundles) > 0 {
		details["bundles"] = changes.Bundles
	}
	return &common.AppError{
		HTTPStatus: http.StatusConflict, Code: "PRICE_CHANGED",
		Message: priceChangedMessage,
		Details: details,
	}
}

// errTotalRose is errPriceChanged for a total that rose without a line having changed,
// such as when staff lowered a voucher.
func errTotalRose(total int64) error {
	return &common.AppError{
		HTTPStatus: http.StatusConflict, Code: "PRICE_CHANGED",
		Message: priceChangedMessage,
		Details: map[string]any{"items": []cart.PriceChange{}, "total": total, "retryable": true},
	}
}

// shippingQuote is a server quote and the parcel weight it was made for.
type shippingQuote struct {
	shipping.Rate
	weightGram int
}

func checkNotes(notes *string) error {
	if notes != nil && utf8.RuneCountInString(*notes) > 500 {
		return common.ErrValidation("notes", "notes must be at most 500 characters")
	}
	return nil
}

// placed is a new order with its stored order.created event.
type placed struct {
	dbgen.Order
	created dbgen.DomainEvent
}

// placeOrder quotes shipping and runs createOrderTx until it commits or fails for
// good. The transaction is run again when PostgreSQL picks it as a deadlock
// victim, so a concurrent expiry or settlement never fails the customer's
// checkout. Everything is run again when the order number is already taken, or
// when the cart's weight or voucher changed after it was priced.
func (s *Service) placeOrder(ctx context.Context, att attempt, cartID pgtype.UUID, in Input, city string, shippingAddress []byte) (placed, error) {
	for try := 1; ; try++ {
		if err := s.currentPrices(ctx, cartID); err != nil {
			return placed{}, err
		}
		// The provider is asked outside the transaction: no lock is held while
		// waiting for it.
		items, err := s.Q.ListCartItems(ctx, cartID)
		if err != nil {
			return placed{}, err
		}
		quote, err := s.quoteShipping(ctx, cart.UUIDString(att.tenantID), city, in, items, true)
		if err != nil {
			return placed{}, err
		}
		number, err := nextOrderNumber(ctx, s.Q, time.Now().UTC())
		if err != nil {
			return placed{}, err
		}
		var order placed
		err = txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
			var txErr error
			order, txErr = s.createOrderTx(ctx, att, cartID, number, in, quote, shippingAddress)
			return txErr
		})
		switch {
		case err == nil:
			return order, nil
		case (violates(err, orderNumberConstraint) || errors.Is(err, errCartChanged)) && try < maxOrderAttempts:
			continue
		case violates(err, idempotencyConstraint):
			// The key was used at the same moment for another cart.
			existing, found, findErr := att.find(ctx, s.Q)
			if findErr != nil {
				return placed{}, findErr
			}
			if found {
				return placed{}, errAlreadyOrdered{order: existing}
			}
		}
		return placed{}, err
	}
}

// currentPrices gives the cart its current prices. When something costs more than the
// shopper last saw it changes nothing and returns PRICE_CHANGED: the same request is
// refused again until the shopper has read the cart or the draft.
func (s *Service) currentPrices(ctx context.Context, cartID pgtype.UUID) error {
	return txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			changes, err := s.Pricer.Refresh(ctx, s.Q.WithTx(tx), cartID)
			if err == nil && changes.CostMore() {
				err = errPriceChanged(changes)
			}
			return err
		})
	})
}

// createOrderTx creates the order, its items and its reservations in one
// transaction, and takes the ordered lines and the voucher out of the cart. Locks
// follow the global order documented in internal/reservation: the cart, then
// every product_variants row in ascending variant_id, then every flash_sale_items
// row in ascending id, then the voucher.
func (s *Service) createOrderTx(ctx context.Context, att attempt, cID pgtype.UUID, orderNumber string, in Input, quote shippingQuote, shippingAddress []byte) (placed, error) {
	tID, uID := att.tenantID, att.userID
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return placed{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	qtx := s.Q.WithTx(tx)

	cartRow, err := usableCart(uID, func() (dbgen.Cart, error) {
		return qtx.GetCartByIDForUpdate(ctx, dbgen.GetCartByIDForUpdateParams{ID: cID, TenantID: tID})
	})
	if err != nil {
		return placed{}, err
	}
	// The same attempt may have committed while this one waited for the cart.
	if existing, found, err := att.find(ctx, qtx); err != nil {
		return placed{}, err
	} else if found {
		return placed{}, errAlreadyOrdered{order: existing}
	}
	if err := s.mayOrder(ctx, qtx, uID, tID); err != nil {
		return placed{}, err
	}
	if _, err := qtx.LockCartItems(ctx, cID); err != nil {
		return placed{}, err
	}
	if changes, err := s.Pricer.Refresh(ctx, qtx, cID); err != nil {
		return placed{}, err
	} else if changes.Any() {
		return placed{}, errCartChanged // since placeOrder looked; it looks again
	}
	priced, err := s.Pricer.Load(ctx, qtx, cID)
	if err != nil {
		return placed{}, err
	}
	if priced.SavesLess {
		return placed{}, errCartChanged
	}
	items := priced.Items
	if len(items) == 0 {
		return placed{}, common.ErrBadRequest("cart is empty")
	}
	if len(items) > cart.MaxLines {
		return placed{}, cart.ErrTooManyLines()
	}
	if s.Shipping.ParcelWeight(cart.WeightLines(items)) != quote.weightGram {
		return placed{}, errCartChanged
	}
	for _, it := range items {
		if !it.VariantID.Valid {
			err := common.ErrBadRequest(it.Title + " has no variant to order")
			err.Details = lineDetails(it)
			return placed{}, err
		}
	}
	// A line may have been added before its product was set to draft or
	// archived: re-check every line's product inside the transaction so nothing
	// is reserved or ordered for an unavailable product.
	for _, it := range items {
		prod, err := qtx.GetProductForCart(ctx, dbgen.GetProductForCartParams{ID: it.ProductID, TenantID: tID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return placed{}, err
		}
		if errors.Is(err, pgx.ErrNoRows) || prod.Status != "published" {
			return placed{}, &common.AppError{
				HTTPStatus: http.StatusConflict,
				Code:       "PRODUCT_UNAVAILABLE",
				Message:    fmt.Sprintf("%s is no longer available", it.Title),
				Details:    lineDetails(it),
			}
		}
	}
	voucherInput := voucherInputFor(tID, uID, cartRow.AppliedVoucherCode, priced)
	applied, err := s.evaluateVoucher(ctx, qtx, voucherInput)
	if err != nil {
		return placed{}, voucherAppError(err)
	}
	summary := priced.Summary(applied.Discount, s.TaxBps, quote.Price)
	// No payment provider accepts an intent for 0, so such an order could
	// never be paid: refuse it before any row is written.
	if summary.Total <= 0 {
		return placed{}, errOrderTotalNotPayable(summary.Total)
	}
	if in.ExpectedTotal != nil && int64(summary.Total) > *in.ExpectedTotal {
		return placed{}, errTotalRose(int64(summary.Total))
	}

	key, fingerprint := att.columns()
	order, err := qtx.CreateOrder(ctx, dbgen.CreateOrderParams{
		UserID:          uID,
		CartID:          cID,
		Status:          "PENDING_PAYMENT",
		Currency:        s.Currency,
		PricingSubtotal: summary.Subtotal,
		PricingDiscount: summary.Discount,
		PricingTax:      summary.Tax,
		PricingShipping: summary.Shipping,
		PricingTotal:    summary.Total,
		ShippingAddress: shippingAddress,
		ShippingOption: toJSON(map[string]any{
			"courier":    quote.Courier,
			"service":    quote.Service,
			"etd":        quote.ETD,
			"cost":       quote.Price,
			"weightGram": quote.weightGram,
		}),
		Notes:              toNullableText(in.Notes),
		AppliedVoucherCode: cartRow.AppliedVoucherCode,
		TenantID:           tID,
		OrderNumber:        pgtype.Text{String: orderNumber, Valid: true},

		IdempotencyKey:         key,
		IdempotencyFingerprint: fingerprint,
	})
	if err != nil {
		return placed{}, err
	}
	for _, it := range items {
		if err := qtx.CreateOrderItem(ctx, dbgen.CreateOrderItemParams{
			OrderID:   order.ID,
			ProductID: it.ProductID,
			VariantID: it.VariantID,
			Title:     it.Title,
			Slug:      it.Slug,
			Qty:       it.Qty,
			UnitPrice: it.UnitPrice,
			Subtotal:  int64(it.Qty) * it.UnitPrice, // as the total was calculated
		}); err != nil {
			return placed{}, err
		}
	}
	for _, b := range priced.Bundles {
		bundleID, _ := common.ParseUUID(b.BundleID)
		if err := qtx.CreateOrderBundle(ctx, dbgen.CreateOrderBundleParams{
			OrderID: order.ID, BundleID: bundleID, Name: b.Name, Qty: int32(b.Qty), Discount: b.Discount,
		}); err != nil {
			return placed{}, err
		}
	}

	reservationTTL := s.InventoryReservationTTL
	if reservationTTL <= 0 {
		reservationTTL = 15 * time.Minute
	}
	reservationExpiry := time.Now().Add(reservationTTL)
	byVariant := sortedByVariant(items)
	// A variant can have two lines, one of them at a sale price, and two variants can
	// share the quota of their product.
	for _, it := range addUp(byVariant, func(it dbgen.ListCartItemsRow) any { return it.VariantID }) {
		if _, err := qtx.ReserveVariantStock(ctx, dbgen.ReserveVariantStockParams{ID: it.VariantID, Qty: it.Qty}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return placed{}, errOutOfStock("insufficient stock for "+it.Title, it)
			}
			return placed{}, err
		}
		if _, err := qtx.CreateInventoryReservation(ctx, dbgen.CreateInventoryReservationParams{
			TenantID:  tID,
			OrderID:   order.ID,
			ProductID: it.ProductID,
			VariantID: it.VariantID,
			Qty:       it.Qty,
			ExpiresAt: pgtype.Timestamptz{Time: reservationExpiry, Valid: true},
		}); err != nil {
			return placed{}, err
		}
	}

	onSale := addUp(
		slices.DeleteFunc(byVariant, func(it dbgen.ListCartItemsRow) bool { return !it.CampaignID.Valid }),
		func(it dbgen.ListCartItemsRow) any { return [2]pgtype.UUID{it.CampaignID, it.ProductID} },
	)
	if len(onSale) > 0 {
		lock := dbgen.LockFlashSaleItemsForCampaignProductsParams{}
		for _, it := range onSale {
			lock.CampaignIds, lock.ProductIds = append(lock.CampaignIds, it.CampaignID), append(lock.ProductIds, it.ProductID)
		}
		if _, err := qtx.LockFlashSaleItemsForCampaignProducts(ctx, lock); err != nil {
			return placed{}, err
		}
	}
	for _, it := range onSale {
		if _, err := qtx.ReserveFlashSaleItem(ctx, dbgen.ReserveFlashSaleItemParams{
			OrderID:    order.ID,
			CampaignID: it.CampaignID,
			ProductID:  it.ProductID,
			TenantID:   tID,
			Qty:        it.Qty,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return placed{}, errOutOfStock("flash sale stock unavailable for "+it.Title, it)
			}
			return placed{}, err
		}
	}
	if err := clearOrderedLines(ctx, qtx, cID, items); err != nil {
		return placed{}, err
	}
	if s.ReserveVouchers && voucherInput.Code != "" {
		// Last: vouchers end the lock order.
		err := s.Vouchers.ReserveTx(ctx, qtx, voucherInput, applied, order.ID)
		if errors.Is(err, voucher.ErrChanged) {
			return placed{}, errCartChanged
		}
		if err != nil {
			return placed{}, voucherAppError(err)
		}
	}
	created, err := s.recordCreated(ctx, qtx, order)
	if err != nil {
		return placed{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return placed{}, err
	}
	return placed{Order: order, created: created}, nil
}

// recordCreated stores order.created in the transaction that creates the order.
func (s *Service) recordCreated(ctx context.Context, q *dbgen.Queries, order dbgen.Order) (dbgen.DomainEvent, error) {
	if s.Events == nil {
		return dbgen.DomainEvent{}, nil
	}
	payload := map[string]any{
		"orderId":     cart.UUIDString(order.ID),
		"orderNumber": order.OrderNumber.String,
		"total":       order.PricingTotal,
	}
	if err := events.AddCustomer(ctx, q, payload, order.UserID); err != nil {
		return dbgen.DomainEvent{}, err
	}
	return s.Events.Record(ctx, q, order.TenantID, events.TopicOrderCreated, order.ID, payload)
}

// clearOrderedLines removes exactly the lines that were ordered, the voucher and the
// bundles from the cart. A line added while the checkout ran stays.
func clearOrderedLines(ctx context.Context, q *dbgen.Queries, cartID pgtype.UUID, items []dbgen.ListCartItemsRow) error {
	ids := make([]pgtype.UUID, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	if err := q.DeleteOrderedCartItems(ctx, dbgen.DeleteOrderedCartItemsParams{CartID: cartID, ItemIds: ids}); err != nil {
		return fmt.Errorf("remove ordered cart lines: %w", err)
	}
	if err := q.ClearCartVoucher(ctx, cartID); err != nil {
		return fmt.Errorf("clear cart voucher: %w", err)
	}
	if err := q.ClearCartBundles(ctx, cartID); err != nil {
		return fmt.Errorf("clear cart bundles: %w", err)
	}
	return nil
}

// addUp returns one line per key with the quantity of all of them, in their order.
func addUp(lines []dbgen.ListCartItemsRow, key func(dbgen.ListCartItemsRow) any) []dbgen.ListCartItemsRow {
	var out []dbgen.ListCartItemsRow
	at := map[any]int{}
	for _, it := range lines {
		i, seen := at[key(it)]
		if !seen {
			at[key(it)] = len(out)
			out = append(out, it)
			continue
		}
		out[i].Qty += it.Qty
	}
	return out
}

// sortedByVariant returns the cart items ordered by variant id (bytewise, the
// same order PostgreSQL uses for uuid), so stock rows are locked in ascending
// variant_id like every release path.
func sortedByVariant(items []dbgen.ListCartItemsRow) []dbgen.ListCartItemsRow {
	out := append([]dbgen.ListCartItemsRow(nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		return bytes.Compare(out[i].VariantID.Bytes[:], out[j].VariantID.Bytes[:]) < 0
	})
	return out
}

// CreateDraft computes a checkout preview for the review step. It deliberately
// persists nothing: a draft is what the shopper sees before committing, and the
// order_status enum has no DRAFT member to park a half-finished order in.
func (s *Service) CreateDraft(ctx context.Context, userID *string, in Input) (DraftOutput, error) {
	if s == nil || s.Q == nil {
		return DraftOutput{}, errors.New("checkout service not configured")
	}
	if userID == nil || *userID == "" {
		return DraftOutput{}, common.ErrUnauthorized()
	}
	if in.CartID == "" {
		return DraftOutput{}, common.ErrBadRequest("cartId is required")
	}
	if in.ShippingAddressID == "" {
		return DraftOutput{}, common.ErrBadRequest("shippingAddressId is required")
	}
	if in.ShippingService == "" {
		return DraftOutput{}, common.ErrBadRequest("shippingService is required")
	}
	// paymentMethod is optional at draft time — the shopper may still be choosing.
	if in.PaymentMethod != "" {
		if _, ok := allowedPaymentMethods[in.PaymentMethod]; !ok {
			return DraftOutput{}, common.ErrBadRequest(fmt.Sprintf("unsupported paymentMethod: %q", in.PaymentMethod))
		}
	}
	if err := checkNotes(in.Notes); err != nil {
		return DraftOutput{}, err
	}
	tenantID, ok := tenant.FromContext(ctx)
	if !ok || tenantID == "" {
		return DraftOutput{}, common.ErrMissingTenant()
	}
	tID, err := cart.ToUUID(tenantID)
	if err != nil {
		return DraftOutput{}, common.ErrMissingTenant()
	}

	cID, err := cart.ToUUID(in.CartID)
	if err != nil {
		return DraftOutput{}, common.ErrBadRequest("invalid cart id")
	}
	uID, err := cart.ToUUID(*userID)
	if err != nil {
		return DraftOutput{}, common.ErrUnauthorized()
	}
	addrID, err := cart.ToUUID(in.ShippingAddressID)
	if err != nil {
		return DraftOutput{}, common.ErrBadRequest("invalid shipping address id")
	}

	addrRow, err := s.address(ctx, addrID, uID)
	if err != nil {
		return DraftOutput{}, err
	}
	cartRow, err := usableCart(uID, func() (dbgen.Cart, error) {
		return s.Q.GetCartByID(ctx, dbgen.GetCartByIDParams{ID: cID, TenantID: tID})
	})
	if err != nil {
		return DraftOutput{}, err
	}
	items, err := s.Q.ListCartItems(ctx, cID)
	if err != nil {
		return DraftOutput{}, fmt.Errorf("list cart items: %w", err)
	}
	if len(items) == 0 {
		return DraftOutput{}, common.ErrBadRequest("cart is empty")
	}
	if len(items) > cart.MaxLines {
		return DraftOutput{}, cart.ErrTooManyLines()
	}
	rate, changes, priced, err := s.draftPrices(ctx, tenantID, textVal(addrRow.City), in, cID, items)
	if err != nil {
		return DraftOutput{}, err
	}

	applied, err := s.evaluateVoucher(ctx, s.Q, voucherInputFor(tID, uID, cartRow.AppliedVoucherCode, priced))
	var rejection *voucher.Rejection
	if err != nil && !errors.As(err, &rejection) {
		return DraftOutput{}, err
	}
	// A total of 0 or less is still returned (Create refuses it with
	// ORDER_TOTAL_NOT_PAYABLE), so the storefront can explain why.
	summary := priced.Summary(applied.Discount, s.TaxBps, rate.Price)

	return DraftOutput{
		CartID: in.CartID,
		Address: DraftAddress{
			ReceiverName: textVal(addrRow.ReceiverName),
			Phone:        textVal(addrRow.Phone),
			AddressLine1: textVal(addrRow.AddressLine1),
			AddressLine2: textVal(addrRow.AddressLine2),
			City:         textVal(addrRow.City),
			Province:     textVal(addrRow.Province),
			PostalCode:   textVal(addrRow.PostalCode),
			Country:      textVal(addrRow.Country),
		},
		ShippingOption: DraftShippingOption{
			ID:      in.ShippingService,
			Courier: rate.Courier,
			Service: rate.Service,
			ETD:     rate.ETD,
			Cost:    rate.Price,

			WeightGram: rate.weightGram,
		},
		PaymentMethod: in.PaymentMethod,
		Notes:         derefString(in.Notes),
		Totals: DraftTotals{
			Subtotal: int64(summary.Subtotal),
			Discount: int64(summary.Discount),
			Tax:      int64(summary.Tax),
			Shipping: int64(summary.Shipping),
			Total:    int64(summary.Total),
		},
		Voucher:      draftVoucher(cartRow.AppliedVoucherCode, applied, rejection),
		Bundles:      priced.Bundles,
		PriceChanges: changes.Lines,
	}, nil
}

// draftPrices gets the shipping rate and the prices of the goods. The rate comes first:
// the prices are remembered as shown, and without a rate the shopper sees nothing. The
// draft never refuses a differing shippingCost, since it is how the storefront learns the
// current one.
func (s *Service) draftPrices(ctx context.Context, tenantID, city string, in Input, cartID pgtype.UUID, items []dbgen.ListCartItemsRow) (rate shippingQuote, changes cart.Changes, priced cart.Priced, err error) {
	errOtherWeight := errors.New("the parcel weighs something else now") // a line got its variant, or was changed
	for range 3 {
		if rate, err = s.quoteShipping(ctx, tenantID, city, in, items, false); err != nil {
			return rate, changes, priced, err
		}
		err = txretry.Run(ctx, txretry.DefaultAttempts, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) (err error) {
				if changes, priced, err = s.Pricer.Show(ctx, s.Q.WithTx(tx), cartID); err != nil {
					return err
				}
				if s.Shipping.ParcelWeight(cart.WeightLines(priced.Items)) != rate.weightGram {
					return errOtherWeight
				}
				return nil
			})
		})
		if !errors.Is(err, errOtherWeight) {
			return rate, changes, priced, err
		}
		items = priced.Items
	}
	return rate, changes, priced, &common.AppError{HTTPStatus: http.StatusConflict, Code: "CONFLICT", Message: "the cart changed meanwhile, please try again", Details: map[string]any{"retryable": true}}
}

func voucherInputFor(tenantID, userID pgtype.UUID, code pgtype.Text, priced cart.Priced) voucher.EvaluateInput {
	return voucher.EvaluateInput{
		TenantID: tenantID,
		Code:     strings.TrimSpace(code.String),
		UserID:   userID,
		Lines:    priced.VoucherLines(),
	}
}

// evaluateVoucher prices the cart's voucher on exactly the lines being ordered.
// A cart without a voucher gives an empty evaluation. A voucher that does not
// apply is a *voucher.Rejection, never a silent zero discount.
func (s *Service) evaluateVoucher(ctx context.Context, q voucher.EvaluateQueries, in voucher.EvaluateInput) (voucher.Evaluation, error) {
	if in.Code == "" {
		return voucher.Evaluation{}, nil
	}
	return s.Vouchers.EvaluateOn(ctx, q, in)
}

// voucherAppError turns a rejection into its API error and passes every other
// error through.
func voucherAppError(err error) error {
	var rejection *voucher.Rejection
	if errors.As(err, &rejection) {
		return rejection.AppError()
	}
	return err
}

func draftVoucher(code pgtype.Text, applied voucher.Evaluation, rejection *voucher.Rejection) *DraftVoucher {
	if !code.Valid || strings.TrimSpace(code.String) == "" {
		return nil
	}
	if rejection == nil {
		return &DraftVoucher{Code: applied.Voucher.Code, Applied: true, Discount: applied.Discount}
	}
	out := &DraftVoucher{Code: code.String, Error: &DraftVoucherError{Code: rejection.Code(), Reason: string(rejection.Reason)}}
	if rejection.Reason == voucher.ReasonMinSpend {
		out.Error.MinSpend = &rejection.MinSpend
	}
	return out
}

// quoteShipping prices in.ShippingService for the address city and the weight of
// the cart lines through the
// server Quoter and maps its failures to API errors: an unknown courier or
// service, or an id without a courier prefix, is 400 SHIPPING_SERVICE_INVALID;
// any provider failure is 502 SHIPPING_UNAVAILABLE (retryable), never a
// fallback to the client's value. With checkExpected, a supplied
// in.ShippingCost that differs from the quote is 409 SHIPPING_COST_CHANGED.
func (s *Service) quoteShipping(ctx context.Context, tenantID, city string, in Input, items []dbgen.ListCartItemsRow, checkExpected bool) (shippingQuote, error) {
	if s.Shipping == nil {
		return shippingQuote{}, &common.AppError{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       "UNAVAILABLE",
			Message:    "shipping provider not configured",
		}
	}
	weight := s.Shipping.ParcelWeight(cart.WeightLines(items))
	rate, err := s.Shipping.Resolve(ctx, tenantID, city, in.ShippingService, weight)
	if err != nil {
		var invalid *shipping.InvalidServiceError
		switch {
		case errors.As(err, &invalid):
			return shippingQuote{}, &common.AppError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "SHIPPING_SERVICE_INVALID",
				Message:    "invalid shipping service: " + invalid.Reason,
				Details:    map[string]any{"shippingService": in.ShippingService},
			}
		case errors.Is(err, shipping.ErrMissingDestination):
			return shippingQuote{}, &common.AppError{
				HTTPStatus: http.StatusBadRequest,
				Code:       "BAD_REQUEST",
				Message:    "shipping address has no city",
			}
		case common.IsAppError(err): // too many quotes
			return shippingQuote{}, err
		default:
			if s.Logger != nil {
				s.Logger.Warn().Err(err).Str("shippingService", in.ShippingService).Msg("checkout: shipping quote failed")
			}
			message, retryable := shipping.ShopperMessage(err)
			return shippingQuote{}, &common.AppError{
				HTTPStatus: http.StatusBadGateway,
				Code:       "SHIPPING_UNAVAILABLE",
				Message:    message,
				Details:    map[string]any{"retryable": retryable},
			}
		}
	}
	if checkExpected && in.ShippingCost != nil && *in.ShippingCost != rate.Price {
		return shippingQuote{}, &common.AppError{
			HTTPStatus: http.StatusConflict,
			Code:       "SHIPPING_COST_CHANGED",
			Message:    "shipping cost has changed",
			Details:    map[string]any{"expected": *in.ShippingCost, "actual": rate.Price},
		}
	}
	return shippingQuote{Rate: rate, weightGram: weight}, nil
}

// errOrderTotalNotPayable is returned by Create when the computed total is 0
// or less (decision 18 of the money-path plan).
func errOrderTotalNotPayable(total pricing.Money) error {
	return &common.AppError{
		HTTPStatus: http.StatusConflict,
		Code:       "ORDER_TOTAL_NOT_PAYABLE",
		Message:    "order total must be greater than zero",
		Details:    map[string]any{"total": int64(total)},
	}
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// formatOrderNumber renders the contract's ORD-YYYYMMDD-NNN sequence for the
// given UTC day and zero-based same-day count.
func formatOrderNumber(day time.Time, count int64) string {
	return fmt.Sprintf("ORD-%s-%03d", day.Format("20060102"), count+1)
}

func toJSON(v any) []byte {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return b
}

func toNullableText(v *string) pgtype.Text {
	if v == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *v, Valid: true}
}

func textVal(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}

// mayOrder refuses a customer who holds stock with many unpaid orders, or who makes orders
// all day: each sends mail.
func (s *Service) mayOrder(ctx context.Context, q *dbgen.Queries, user, tenant pgtype.UUID) error {
	if s.MaxUnpaidOrders <= 0 && s.MaxOrdersPerDay <= 0 {
		return nil
	}
	// One at a time: checkouts of other carts of the customer count each other.
	if err := q.LockCustomerCheckout(ctx, dbgen.LockCustomerCheckoutParams{UserID: user, TenantID: tenant}); err != nil {
		return fmt.Errorf("lock the customer: %w", err)
	}
	if s.MaxUnpaidOrders > 0 {
		unpaid, err := q.CountUnpaidOrders(ctx, dbgen.CountUnpaidOrdersParams{UserID: user, TenantID: tenant})
		if err != nil {
			return fmt.Errorf("count unpaid orders: %w", err)
		}
		if unpaid >= int64(s.MaxUnpaidOrders) {
			return &common.AppError{
				HTTPStatus: http.StatusConflict, Code: "TOO_MANY_UNPAID_ORDERS",
				Message: fmt.Sprintf("Anda memiliki %d pesanan yang belum lunas. Bayar atau batalkan salah satunya, atau tunggu sampai bukti transfer Anda diperiksa.", unpaid),
				Details: map[string]any{"unpaid": unpaid},
			}
		}
	}
	if s.MaxOrdersPerDay > 0 {
		orders, err := q.CountRecentOrders(ctx, dbgen.CountRecentOrdersParams{UserID: user, TenantID: tenant})
		if err != nil {
			return fmt.Errorf("count orders of the day: %w", err)
		}
		if orders >= int64(s.MaxOrdersPerDay) {
			return &common.AppError{
				HTTPStatus: http.StatusConflict, Code: "TOO_MANY_ORDERS",
				Message: fmt.Sprintf("Anda sudah membuat %d pesanan dalam 24 jam terakhir. Coba lagi besok atau hubungi toko.", orders),
				Details: map[string]any{"orders": orders},
			}
		}
	}
	return nil
}
