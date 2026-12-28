package newsletter

import (
	"net/http"
	"strconv"

	"github.com/noah-isme/backend-toko/internal/common"
)

// Handler exposes the newsletter over HTTP.
type Handler struct {
	Svc *Service
	// AddressAttempts limits requests per mail address, on top of the limit per
	// client. It writes the answer and returns false when the limit is reached.
	AddressAttempts func(w http.ResponseWriter, r *http.Request, email string) bool
}

type tokenRequest struct {
	Token string `json:"token"`
}

// Subscribe handles POST /newsletter/subscribe.
func (h *Handler) Subscribe(w http.ResponseWriter, r *http.Request) {
	const action = "subscribe to the newsletter"
	var req struct {
		Email  string  `json:"email"`
		Locale *string `json:"locale"`
	}
	if err := common.DecodeJSON(r, &req); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), action)
		return
	}
	address, err := parseEmail(req.Email)
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	if h.AddressAttempts != nil && !h.AddressAttempts(w, r, address) {
		return
	}
	email, status, err := h.Svc.Subscribe(r.Context(), tenantID, address, req.Locale)
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	message := "Thank you for subscribing to our newsletter!"
	if status == StatusPending {
		message = "Please check your inbox to confirm your subscription."
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]any{"message": message, "email": email, "status": status}})
}

// Confirm handles POST /newsletter/confirm.
func (h *Handler) Confirm(w http.ResponseWriter, r *http.Request) {
	const action = "confirm the newsletter subscription"
	var req tokenRequest
	if err := common.DecodeJSON(r, &req); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), action)
		return
	}
	if req.Token == "" {
		common.WriteError(w, r, errMissingToken(), action)
		return
	}
	if err := h.Svc.Confirm(r.Context(), tenantID, req.Token); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	writeStatus(w, StatusSubscribed)
}

// Unsubscribe handles POST /newsletter/unsubscribe. The storefront sends the token
// as JSON. Mail programs post a form to the address in the List-Unsubscribe header
// (RFC 8058), which has the token in its query.
func (h *Handler) Unsubscribe(w http.ResponseWriter, r *http.Request) {
	const action = "unsubscribe from the newsletter"
	req := tokenRequest{Token: r.URL.Query().Get("token")}
	if req.Token == "" {
		if err := common.DecodeJSON(r, &req); err != nil {
			common.WriteError(w, r, err, action)
			return
		}
	}
	if req.Token == "" {
		common.WriteError(w, r, errMissingToken(), action)
		return
	}
	if err := h.Svc.Unsubscribe(r.Context(), req.Token); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	writeStatus(w, StatusUnsubscribed)
}

// AdminList handles GET /admin/newsletter/subscribers.
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), "list newsletter subscribers")
		return
	}

	limit := int32(20)
	offset := int32(0)
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.ParseInt(l, 10, 32); err == nil && parsed > 0 {
			limit = int32(parsed)
		}
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		if parsed, err := strconv.ParseInt(o, 10, 32); err == nil && parsed >= 0 {
			offset = int32(parsed)
		}
	}

	items, total, err := h.Svc.List(r.Context(), tenantID, limit, offset)
	if err != nil {
		common.WriteCodedError(w, r, err, "INTERNAL_ERROR", "list newsletter subscribers")
		return
	}

	common.JSON(w, http.StatusOK, map[string]any{
		"data": items,
		"meta": map[string]any{
			"total":  total,
			"limit":  limit,
			"offset": offset,
		},
	})
}

func errMissingToken() error { return common.ErrValidation("token", "token is required") }

func writeStatus(w http.ResponseWriter, status string) {
	common.JSON(w, http.StatusOK, map[string]any{"data": map[string]string{"status": status}})
}
