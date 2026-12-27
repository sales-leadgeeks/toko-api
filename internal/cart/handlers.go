package cart

import (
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
	cart, err := h.Svc.cartFor(r.Context(), chi.URLParam(r, "id"), ownerOrNoToken)
	if err != nil {
		common.WriteError(w, r, err, "load cart")
		return
	}
	if cart.ExpiresAt.Valid && cart.ExpiresAt.Time.Before(h.Svc.now()) {
		common.JSONError(w, http.StatusNotFound, "NOT_FOUND", "cart expired", nil)
		return
	}
	h.writeCart(w, r, cart)
}

// writeCart answers with the cart at its current prices.
func (h *Handler) writeCart(w http.ResponseWriter, r *http.Request, cart dbgen.Cart) {
	pricer := h.Svc.Pricer
	changes, err := pricer.Refresh(r.Context(), h.Svc.Q, cart.ID)
	var priced Priced
	if err == nil {
		priced, err = pricer.Load(r.Context(), h.Svc.Q, cart.ID)
	}
	if err != nil {
		common.WriteError(w, r, err, "load cart items")
		return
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
			"subtotal":      it.Subtotal,
			"imageUrl":      nullableText(it.ImageUrl),
		})
	}
	var discount int64
	if cart.AppliedVoucherCode.Valid && cart.AppliedVoucherCode.String != "" && len(priced.Items) > 0 {
		// A voucher that stopped applying gives no discount here; the checkout
		// draft tells the shopper why.
		if applied, err := h.Svc.voucherOn(r.Context(), cart, priced, cart.AppliedVoucherCode.String); err == nil {
			discount = applied.Discount
		}
	}
	summary := priced.Summary(discount, h.TaxBps, 0)
	common.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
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
		},
	})
}

// GetActive resolves the current active cart for the user or anon ID.
func (h *Handler) GetActive(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	ctx := r.Context()

	// Try to resolve user ID first
	var userID *string
	if uID, ok := common.UserID(ctx); ok && strings.TrimSpace(uID) != "" {
		userID = &uID
	}

	// Try to resolve anon ID from query param
	var anonID *string
	if aID := r.URL.Query().Get("anonId"); strings.TrimSpace(aID) != "" {
		anonID = &aID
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
	cartID := chi.URLParam(r, "id")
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
	var addErr error
	if payload.CampaignID != nil && strings.TrimSpace(*payload.CampaignID) != "" {
		addErr = h.Svc.AddItemWithCampaign(r.Context(), cartID, payload.ProductID, payload.VariantID, payload.Qty, *payload.CampaignID)
	} else {
		addErr = h.Svc.AddItem(r.Context(), cartID, payload.ProductID, payload.VariantID, payload.Qty)
	}
	if addErr != nil {
		common.WriteError(w, r, addErr, "add cart item")
		return
	}
	h.Get(w, r)
}

// UpdateItem updates the quantity for a cart line item.
func (h *Handler) UpdateItem(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cartID, itemID := chi.URLParam(r, "id"), chi.URLParam(r, "itemId")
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
	if err := h.Svc.UpdateQty(r.Context(), cartID, itemID, payload.Qty); err != nil {
		common.WriteError(w, r, err, "update cart item")
		return
	}
	h.Get(w, r)
}

// RemoveItem deletes a cart item.
func (h *Handler) RemoveItem(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "cart service not configured", nil)
		return
	}
	cartID := chi.URLParam(r, "id")
	itemID := chi.URLParam(r, "itemId")
	if err := h.Svc.RemoveItem(r.Context(), cartID, itemID); err != nil {
		common.WriteError(w, r, err, "remove cart item")
		return
	}
	h.Get(w, r)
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
	const action = "add bundle"
	cartID := chi.URLParam(r, "id")
	in := struct {
		BundleID string `json:"bundleId"`
		Qty      int    `json:"qty"`
	}{Qty: 1}
	if err := common.DecodeJSON(r, &in); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	if err := h.Svc.AddBundle(r.Context(), cartID, in.BundleID, in.Qty); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	cart, err := h.Svc.cartFor(r.Context(), cartID, ownerOnly)
	if err != nil {
		common.WriteError(w, r, err, "load cart")
		return
	}
	h.writeCart(w, r, cart)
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
	if !h.Quoter.AllowsCourier(payload.Courier) {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "courier is not supported", nil)
		return
	}
	weight := 0
	if h.Svc != nil {
		cart, err := h.Svc.cartFor(r.Context(), cartID, ownerOnly)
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
		zerolog.Ctx(r.Context()).Error().Err(err).Str("courier", payload.Courier).Msg("shipping quote failed")
		common.JSONError(w, http.StatusBadGateway, "SHIPPING_ERROR", "failed to fetch rates", nil)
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
	cart, err := h.Svc.cartFor(r.Context(), chi.URLParam(r, "id"), ownerOnly)
	if err != nil {
		common.WriteError(w, r, err, "load cart")
		return
	}
	priced, err := h.Svc.Pricer.Load(r.Context(), h.Svc.Q, cart.ID)
	if err != nil {
		common.WriteError(w, r, err, "load cart items")
		return
	}
	summary := priced.Summary(0, h.TaxBps, 0)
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
