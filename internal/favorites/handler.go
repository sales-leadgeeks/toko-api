package favorites

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

type Handler struct {
	Svc *Service
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	user, tenant, err := caller(r)
	if err != nil {
		common.WriteError(w, r, err, "list favorites")
		return
	}
	favs, err := h.Svc.List(r.Context(), user, tenant)
	if err != nil {
		common.WriteCodedError(w, r, err, "LIST_FAILED", "list favorites")
		return
	}
	common.JSON(w, http.StatusOK, favs)
}

// Toggle adds the product to the customer's favorites, or removes it.
func (h *Handler) Toggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProductID string `json:"productId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "INVALID_BODY", "invalid request body", nil)
		return
	}
	product, ok := productID(w, req.ProductID)
	if !ok {
		return
	}
	user, tenant, err := caller(r)
	if err != nil {
		common.WriteError(w, r, err, "toggle favorite")
		return
	}
	exists, err := h.Svc.Check(r.Context(), user, product, tenant)
	if err != nil {
		common.WriteCodedError(w, r, err, "CHECK_FAILED", "check favorite")
		return
	}
	if exists {
		if err := h.Svc.Remove(r.Context(), user, product, tenant); err != nil {
			common.WriteCodedError(w, r, err, "REMOVE_FAILED", "remove favorite")
			return
		}
	} else if err := h.Svc.Add(r.Context(), user, product, tenant); err != nil {
		common.WriteCodedError(w, r, err, "ADD_FAILED", "add favorite")
		return
	}
	common.JSON(w, http.StatusOK, map[string]bool{"favorited": !exists})
}

func (h *Handler) Check(w http.ResponseWriter, r *http.Request) {
	product, ok := productID(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	user, tenant, err := caller(r)
	if err != nil {
		common.WriteError(w, r, err, "check favorite")
		return
	}
	exists, err := h.Svc.Check(r.Context(), user, product, tenant)
	if err != nil {
		common.WriteCodedError(w, r, err, "CHECK_FAILED", "check favorite")
		return
	}
	common.JSON(w, http.StatusOK, map[string]bool{"favorited": exists})
}

func caller(r *http.Request) (user, tenant pgtype.UUID, err error) {
	user, ok := common.UserUUID(r)
	if !ok {
		return user, tenant, common.ErrUnauthorized()
	}
	tenant, ok = common.TenantUUID(r)
	if !ok {
		return user, tenant, common.ErrMissingTenant()
	}
	return user, tenant, nil
}

func productID(w http.ResponseWriter, raw string) (pgtype.UUID, bool) {
	id, ok := common.ParseUUID(raw)
	if !ok {
		common.JSONError(w, http.StatusBadRequest, "INVALID_PRODUCT_ID", "invalid product id", nil)
	}
	return id, ok
}
