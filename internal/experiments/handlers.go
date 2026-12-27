package experiments

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/audit"
	"github.com/noah-isme/backend-toko/internal/common"
)

// Handler serves the flags and experiments. The admin routes check the permission
// first.
type Handler struct {
	Svc *Service
}

// Features handles GET /features.
func (h *Handler) Features(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store") // the answer is of one visitor
	h.answer(w, r, "load features", func(tenantID pgtype.UUID) (any, error) {
		visitor, err := visitorOf(r, r.URL.Query().Get("anonId"))
		if err != nil {
			return nil, err
		}
		return h.Svc.Assign(r.Context(), tenantID, visitor)
	})
}

// Expose handles POST /experiments/{key}/exposure.
func (h *Handler) Expose(w http.ResponseWriter, r *http.Request) {
	h.answer(w, r, "record the exposure", func(tenantID pgtype.UUID) (any, error) {
		var req struct {
			Variant string `json:"variant"`
			AnonID  string `json:"anonId"`
		}
		if err := common.DecodeJSON(r, &req); err != nil {
			return nil, err
		}
		if req.Variant == "" {
			return nil, common.ErrValidation("variant", "variant is required")
		}
		visitor, err := visitorOf(r, req.AnonID)
		if err != nil {
			return nil, err
		}
		if visitor == (Subject{}) {
			return nil, common.ErrValidation("anonId", "a guest needs an anonId, and a customer a valid token")
		}
		return nil, h.Svc.Expose(r.Context(), tenantID, chi.URLParam(r, "key"), req.Variant, visitor)
	})
}

// AdminFlags handles GET /admin/features.
func (h *Handler) AdminFlags(w http.ResponseWriter, r *http.Request) {
	h.answer(w, r, "list feature flags", func(tenantID pgtype.UUID) (any, error) {
		return h.Svc.ListFlags(r.Context(), tenantID)
	})
}

// AdminSaveFlag handles PUT /admin/features/{key}.
func (h *Handler) AdminSaveFlag(w http.ResponseWriter, r *http.Request) {
	h.answer(w, r, "save the feature flag", func(tenantID pgtype.UUID) (any, error) {
		// Both decide who sees the feature, so a missing one is not guessed.
		var req struct {
			Enabled     *bool  `json:"enabled"`
			RolloutBps  *int32 `json:"rolloutBps"`
			Description string `json:"description"`
		}
		if err := common.DecodeJSON(r, &req); err != nil {
			return nil, err
		}
		if req.Enabled == nil {
			return nil, common.ErrValidation("enabled", "enabled is required")
		}
		if req.RolloutBps == nil {
			return nil, common.ErrValidation("rolloutBps", "rolloutBps is required")
		}
		saved, err := h.Svc.SaveFlag(r.Context(), tenantID, Flag{
			Key: chi.URLParam(r, "key"), Enabled: *req.Enabled, RolloutBps: *req.RolloutBps, Description: req.Description,
		})
		if err != nil {
			return nil, err
		}
		audit.Annotate(r.Context(), "enabled", saved.Enabled)
		audit.Annotate(r.Context(), "rolloutBps", saved.RolloutBps)
		return saved, nil
	})
}

// AdminExperiments handles GET /admin/experiments.
func (h *Handler) AdminExperiments(w http.ResponseWriter, r *http.Request) {
	h.answer(w, r, "list experiments", func(tenantID pgtype.UUID) (any, error) {
		return h.Svc.ListExperiments(r.Context(), tenantID)
	})
}

// AdminSaveExperiment handles PUT /admin/experiments/{key}.
func (h *Handler) AdminSaveExperiment(w http.ResponseWriter, r *http.Request) {
	h.answer(w, r, "save the experiment", func(tenantID pgtype.UUID) (any, error) {
		var req struct {
			Status      string    `json:"status"`
			Description string    `json:"description"`
			Variants    []Variant `json:"variants"`
		}
		if err := common.DecodeJSON(r, &req); err != nil {
			return nil, err
		}
		saved, err := h.Svc.SaveExperiment(r.Context(), tenantID, chi.URLParam(r, "key"), req.Status, req.Description, req.Variants)
		if err != nil {
			return nil, err
		}
		audit.Annotate(r.Context(), "status", saved.Status)
		audit.Annotate(r.Context(), "variants", req.Variants)
		return saved, nil
	})
}

// visitorOf is the signed-in customer or the guest who sends a request.
func visitorOf(r *http.Request, anonID string) (Subject, error) {
	if user, signedIn := common.UserUUID(r); signedIn {
		return Customer(user), nil
	}
	guest, err := common.GuestID(r, anonID)
	return Guest(guest), err
}

// answer runs one request in its store and writes the result.
func (h *Handler) answer(w http.ResponseWriter, r *http.Request, action string, run func(tenantID pgtype.UUID) (any, error)) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), action)
		return
	}
	data, err := run(tenantID)
	switch {
	case err != nil:
		common.WriteError(w, r, err, action)
	case data == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		common.JSON(w, http.StatusOK, map[string]any{"data": data})
	}
}
