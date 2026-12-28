package cart

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/db/txretry"
	"github.com/noah-isme/backend-toko/internal/pricing"
	"github.com/noah-isme/backend-toko/internal/shipping"
	"github.com/noah-isme/backend-toko/internal/tenant"
)

// Handler wires cart services to HTTP.
type Handler struct {
	Svc      *Service
	Quoter   *shipping.Quoter // server-side shipping quotes, shared with checkout
	TaxBps   int
	Currency string
}

// Create creates or returns a guest cart identifier.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	var payload struct {
		AnonID string `json:"anonId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&payload)
	anonID := strings.TrimSpace(payload.AnonID)
	if anonID == "" {
		anonID = uuid.NewString()
	}
	if err := common.CheckAnonID(anonID); err != nil {
		common.WriteError(w, r, err, "create cart")
		return
	}
	cart, err := h.Svc.EnsureCart(r.Context(), nil, &anonID)
	if err != nil {
		common.WriteError(w, r, err, "create cart")
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{
		"data": map[string]any{
			"cartId":  UUIDString(cart.ID),
			"anonId":  anonID,
			"voucher": nullableText(cart.AppliedVoucherCode),
		},
	})
}

// Get returns cart contents and pricing preview.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cart, err := h.Svc.cartFor(r.Context(), chi.URLParam(r, "id"), lenient)
	if err != nil {
		common.WriteError(w, r, err, "load cart")
		return
	}
	if cart.ExpiresAt.Valid && cart.ExpiresAt.Time.Before(h.Svc.now()) {
		common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "cart expired", nil)
		return
	}
	var view map[string]any
	// New prices are stored without the cart's lock, so a change made at this moment
	// can deadlock with them.
	err = txretry.Run(r.Context(), txretry.DefaultAttempts, func(ctx context.Context) error {
		view, err = h.view(ctx, h.Svc, cart)
		return err
	})
	if err != nil {
		common.WriteError(w, r, err, "load cart items")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": view})
}

// change runs f and answers with the cart. Both are one transaction: when the answer
// cannot be put together nothing has changed, so sending the request again is safe.
func (h *Handler) change(w http.ResponseWriter, r *http.Request, action string, f func(svc *Service, cartID string) error) {
	cartID := chi.URLParam(r, "id")
	var view map[string]any
	err := h.Svc.InTx(r.Context(), func(svc *Service) error {
		if err := f(svc, cartID); err != nil {
			return err
		}
		cart, err := svc.cartFor(r.Context(), cartID, strict)
		if err != nil {
			return err
		}
		view, err = h.view(r.Context(), svc, cart)
		return err
	})
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": view})
}

// view is the cart at its current prices.
func (h *Handler) view(ctx context.Context, svc *Service, cart dbgen.Cart) (map[string]any, error) {
	changes, priced, err := svc.Pricer.Show(ctx, svc.Q, cart.ID)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(priced.Items))
	for _, it := range priced.Items {
		items = append(items, map[string]any{
			"id":            UUIDString(it.ID),
			"productId":     UUIDString(it.ProductID),
			"variantId":     nullableUUID(it.VariantID),
			"title":         it.Title,
			"slug":          it.Slug,
			"qty":           it.Qty,
			"unitPrice":     it.UnitPrice,
			"baseUnitPrice": it.BaseUnitPrice,
			"campaignId":    nullableUUID(it.CampaignID),
			"subtotal":      int64(it.Qty) * it.UnitPrice,
			"imageUrl":      nullableText(it.ImageUrl),
		})
	}
	discount, err := svc.voucherDiscount(ctx, cart, priced)
	if err != nil {
		return nil, err
	}
	summary := priced.Summary(discount, h.TaxBps, 0)
	return map[string]any{
		"id":      UUIDString(cart.ID),
		"anonId":  nullableText(cart.AnonID),
		"voucher": nullableText(cart.AppliedVoucherCode),
		"items":   items,
		"bundles": priced.Bundles,
		"pricing": map[string]any{
			"subtotal": summary.Subtotal,
			"discount": summary.Discount,
			"tax":      summary.Tax,
			"shipping": summary.Shipping,
			"total":    summary.Total,

			"bundleDiscount": priced.BundleDiscount(),
		},
		"currency":     h.Currency,
		"priceChanges": changes.Lines,
	}, nil
}

// GetActive returns the open cart of a guest (anonId), or with owner=me that of the
// signed-in customer. The token alone does not choose the customer's cart: a client that
// keeps the id of a guest cart would replace it and lose what is in there.
func (h *Handler) GetActive(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	ctx := r.Context()
	var userID, anonID *string
	switch owner := r.URL.Query().Get("owner"); owner {
	case "":
		if id := strings.TrimSpace(r.URL.Query().Get("anonId")); id != "" {
			if err := common.CheckAnonID(id); err != nil {
				common.WriteError(w, r, err, "load active cart")
				return
			}
			anonID = &id
		}
	case "me":
		id, ok := common.UserID(ctx)
		if !ok {
			common.WriteError(w, r, common.ErrUnauthorized(), "load active cart")
			return
		}
		userID = &id
	default:
		common.WriteError(w, r, common.ErrValidation("owner", "owner must be me"), "load active cart")
		return
	}

	if userID == nil && anonID == nil {
		common.JSONError(w, http.StatusOK, "NO_CONTENT", "no active cart context", nil)
		return
	}

	cart, err := h.Svc.EnsureCart(ctx, userID, anonID)
	if err != nil {
		common.WriteError(w, r, err, "load active cart")
		return
	}

	common.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"id":      UUIDString(cart.ID),
			"anonId":  nullableText(cart.AnonID),
			"voucher": nullableText(cart.AppliedVoucherCode),
		},
	})
}

// AddItem adds or increments a cart line item.
func (h *Handler) AddItem(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	var payload struct {
		ProductID  string  `json:"productId"`
		VariantID  *string `json:"variantId"`
		CampaignID *string `json:"campaignId"`
		Qty        int     `json:"qty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	if payload.ProductID == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "productId is required", nil)
		return
	}
	if payload.Qty <= 0 {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "qty must be positive", nil)
		return
	}
	h.change(w, r, "add cart item", func(svc *Service, cartID string) error {
		if payload.CampaignID != nil && strings.TrimSpace(*payload.CampaignID) != "" {
			return svc.AddItemWithCampaign(r.Context(), cartID, payload.ProductID, payload.VariantID, payload.Qty, *payload.CampaignID)
		}
		return svc.AddItem(r.Context(), cartID, payload.ProductID, payload.VariantID, payload.Qty)
	})
}

// UpdateItem updates the quantity for a cart line item.
func (h *Handler) UpdateItem(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	itemID := chi.URLParam(r, "itemId")
	var payload struct {
		Qty int `json:"qty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	if payload.Qty <= 0 {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "qty must be positive", nil)
		return
	}
	h.change(w, r, "update cart item", func(svc *Service, cartID string) error {
		return svc.UpdateQty(r.Context(), cartID, itemID, payload.Qty)
	})
}

// RemoveItem deletes a cart item.
func (h *Handler) RemoveItem(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	h.change(w, r, "remove cart item", func(svc *Service, cartID string) error {
		return svc.RemoveItem(r.Context(), cartID, chi.URLParam(r, "itemId"))
	})
}

// ApplyVoucher applies a voucher to the cart.
func (h *Handler) ApplyVoucher(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cartID := chi.URLParam(r, "id")
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	payload.Code = strings.TrimSpace(payload.Code)
	applied, err := h.Svc.ApplyVoucher(r.Context(), cartID, payload.Code)
	if err != nil {
		common.WriteError(w, r, err, "apply voucher")
		return
	}
	common.JSON(w, http.StatusOK, h.promoResult(applied))
}

// RemoveVoucher removes the applied voucher from the cart.
func (h *Handler) RemoveVoucher(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cartID := chi.URLParam(r, "id")
	if err := h.Svc.RemoveVoucher(r.Context(), cartID); err != nil {
		common.WriteError(w, r, err, "remove voucher")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"voucher": nil}, "valid": false})
}

// promo describes a voucher the way the storefront's promo field shows it.
type promo struct {
	Code         string     `json:"code"`
	DiscountType string     `json:"discountType"`
	Value        float64    `json:"value"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	MinSubtotal  int64      `json:"minSubtotal,omitempty"`
}

// promoResult answers apply-voucher: the discount under "data", and beside it the
// promo with the cart's new subtotal and total. Shipping is not known here.
func (h *Handler) promoResult(applied AppliedVoucher) map[string]any {
	v := applied.Voucher
	p := promo{Code: v.Code, DiscountType: "amount", Value: float64(v.Value), MinSubtotal: v.MinSpend}
	if v.Kind == dbgen.DiscountKindPercent {
		p.DiscountType, p.Value = "percent", float64(v.PercentBps.Int32)/100
	}
	if v.ValidTo.Valid {
		p.ExpiresAt = &v.ValidTo.Time
	}
	summary := pricing.Compute([]pricing.Item{{Qty: 1, UnitPrice: applied.Subtotal}}, applied.Discount, h.TaxBps, 0)
	return map[string]any{
		"data":            map[string]any{"discount": applied.Discount},
		"valid":           true,
		"promo":           p,
		"appliedSubtotal": applied.Subtotal - applied.Discount,
		"finalTotal":      summary.Total,
	}
}

// AddBundle handles POST /carts/{id}/bundles and answers with the cart.
func (h *Handler) AddBundle(w http.ResponseWriter, r *http.Request) {
	in := struct {
		BundleID string `json:"bundleId"`
		Qty      int    `json:"qty"`
	}{Qty: 1}
	if err := common.DecodeJSON(r, &in); err != nil {
		common.WriteError(w, r, err, "add bundle")
		return
	}
	h.change(w, r, "add bundle", func(svc *Service, cartID string) error {
		return svc.AddBundle(r.Context(), cartID, in.BundleID, in.Qty)
	})
}

// QuoteShipping returns shipping rates from the configured provider through
// the shared Quoter. The courier must be allow-listed; the body's weightGram
// is accepted for compatibility but ignored: the weight comes from the cart
// lines, so the quote matches what checkout charges.
func (h *Handler) QuoteShipping(w http.ResponseWriter, r *http.Request) {
	if h.Quoter == nil || h.Quoter.Client == nil {
		common.JSONError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "shipping provider not configured", nil)
		return
	}
	cartID := chi.URLParam(r, "id")
	var payload struct {
		Destination string `json:"destination"`
		Courier     string `json:"courier"`
		// WeightGram is deprecated and ignored.
		WeightGram int `json:"weightGram"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	if strings.TrimSpace(payload.Destination) == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "destination is required", nil)
		return
	}
	if err := common.CheckLength("destination", payload.Destination, 200); err != nil {
		common.WriteError(w, r, err, "quote shipping")
		return
	}
	if !h.Quoter.AllowsCourier(payload.Courier) {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "courier is not supported", nil)
		return
	}
	weight := 0
	if h.Svc != nil {
		cart, err := h.Svc.cartFor(r.Context(), cartID, strict)
		if err != nil {
			common.WriteError(w, r, err, "load cart")
			return
		}
		items, err := h.Svc.Q.ListCartItems(r.Context(), cart.ID)
		if err != nil {
			common.WriteError(w, r, err, "load cart items")
			return
		}
		weight = h.Quoter.ParcelWeight(WeightLines(items))
	}
	tenantID, _ := tenant.FromContext(r.Context())
	rates, err := h.Quoter.Rates(r.Context(), tenantID, payload.Destination, payload.Courier, weight)
	if err != nil {
		var invalid *shipping.InvalidServiceError
		if errors.As(err, &invalid) {
			common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "courier is not supported", nil)
			return
		}
		if common.IsAppError(err) {
			common.WriteError(w, r, err, "quote shipping")
			return
		}
		zerolog.Ctx(r.Context()).Error().Err(err).Str("courier", payload.Courier).Msg("shipping quote failed")
		message, retryable := shipping.ShopperMessage(err)
		common.JSONError(w, http.StatusBadGateway, "SHIPPING_ERROR", message, map[string]any{"retryable": retryable})
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": rates})
}

// QuoteTax returns the expected tax amount for the current cart.
func (h *Handler) QuoteTax(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cart, err := h.Svc.cartFor(r.Context(), chi.URLParam(r, "id"), strict)
	if err != nil {
		common.WriteError(w, r, err, "load cart")
		return
	}
	priced, err := h.Svc.Pricer.Load(r.Context(), h.Svc.Q, cart.ID)
	if err != nil {
		common.WriteError(w, r, err, "load cart items")
		return
	}
	discount, err := h.Svc.voucherDiscount(r.Context(), cart, priced)
	if err != nil {
		common.WriteError(w, r, err, "evaluate voucher")
		return
	}
	summary := priced.Summary(discount, h.TaxBps, 0)
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"tax": summary.Tax}})
}

// Merge merges a guest cart into the authenticated user's cart.
func (h *Handler) Merge(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	userID, ok := common.UserID(r.Context())
	if !ok || userID == "" {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	var payload struct {
		CartID string `json:"cartId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid payload", nil)
		return
	}
	payload.CartID = strings.TrimSpace(payload.CartID)
	if payload.CartID == "" {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "cartId is required", nil)
		return
	}
	mergedID, err := h.Svc.Merge(r.Context(), payload.CartID, userID)
	if err != nil {
		common.WriteError(w, r, err, "merge carts")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"cartId": mergedID}})
}

func nullableText(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

func nullableUUID(v pgtype.UUID) *string {
	if !v.Valid {
		return nil
	}
	s := uuid.UUID(v.Bytes).String()
	return &s
}
