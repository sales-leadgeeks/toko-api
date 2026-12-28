package search

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
)

const (
	defaultLimit = 10
	maxLimit     = 20
)

type Handler struct {
	Svc *Service
	// Limit counts a search of the visitor. Above the limit searches are not remembered.
	Limit func(*http.Request) bool
}

// MountPublic registers the routes anyone can call. auth reads a token when there
// is one.
func (h *Handler) MountPublic(r chi.Router, auth func(http.Handler) http.Handler) {
	r.Get("/suggestions", h.suggestions)
	r.Get("/trending", h.trending)
	r.With(auth).Post("/events", h.record)
}

// MountCustomer registers the routes of a signed-in customer.
func (h *Handler) MountCustomer(r chi.Router, limitSaving func(http.Handler) http.Handler) {
	r.Get("/recent", h.recent)
	r.Delete("/recent", h.clearRecent)
	r.Get("/saved", h.listSaved)
	r.With(limitSaving).Post("/saved", h.save)
	r.Delete("/saved/{id}", h.deleteSaved)
	r.Patch("/saved/{id}/alert", h.setAlert)
}

func (h *Handler) suggestions(w http.ResponseWriter, r *http.Request) {
	h.answerList(w, r, "load search suggestions", func(tenantID pgtype.UUID, limit int) ([]Suggestion, error) {
		return h.Svc.Suggest(r.Context(), tenantID, r.URL.Query().Get("q"), limit)
	})
}

func (h *Handler) trending(w http.ResponseWriter, r *http.Request) {
	h.answerList(w, r, "load trending searches", func(tenantID pgtype.UUID, limit int) ([]Suggestion, error) {
		return h.Svc.Trending(r.Context(), tenantID, limit)
	})
}

func (h *Handler) recent(w http.ResponseWriter, r *http.Request) {
	h.answerList(w, r, "load recent searches", func(tenantID pgtype.UUID, limit int) ([]Suggestion, error) {
		user, ok := common.UserUUID(r)
		if !ok {
			return nil, common.ErrUnauthorized()
		}
		return h.Svc.Recent(r.Context(), tenantID, user, limit)
	})
}

func (h *Handler) answerList(w http.ResponseWriter, r *http.Request, action string, load func(pgtype.UUID, int) ([]Suggestion, error)) {
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrMissingTenant(), action)
		return
	}
	limit := defaultLimit
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, maxLimit)
	}
	items, err := load(tenantID, limit)
	if err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	common.JSON(w, http.StatusOK, items)
}

func (h *Handler) record(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	tenantID, ok := common.TenantUUID(r)
	err := common.DecodeJSON(r, &req)
	if !ok {
		err = common.ErrMissingTenant()
	}
	if err == nil && (h.Limit == nil || h.Limit(r)) {
		user, signedIn := common.UserUUID(r)
		visitor := ratelimit.AddressKey(common.ClientIP(r))
		if common.TokenRejected(r.Context()) {
			visitor = "" // a customer whose consent is not known
		}
		if signedIn {
			visitor = user.String()
			// Without consent a search goes to the customer's own history only.
			if allowed, consentErr := h.Svc.Consent(r.Context(), user); consentErr != nil || !allowed {
				visitor = ""
			}
		}
		err = h.Svc.Record(r.Context(), tenantID, user, req.Query, visitor)
	}
	if err != nil {
		common.WriteError(w, r, err, "record search")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) clearRecent(w http.ResponseWriter, r *http.Request) {
	h.customer(w, r, "clear recent searches", http.StatusNoContent, func(tenantID, user pgtype.UUID) (any, error) {
		return nil, h.Svc.ClearRecent(r.Context(), tenantID, user)
	})
}

func (h *Handler) listSaved(w http.ResponseWriter, r *http.Request) {
	h.customer(w, r, "list saved searches", http.StatusOK, func(tenantID, user pgtype.UUID) (any, error) {
		return h.Svc.ListSaved(r.Context(), tenantID, user)
	})
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request) {
	h.customer(w, r, "save search", http.StatusCreated, func(tenantID, user pgtype.UUID) (any, error) {
		var req struct {
			Name         string          `json:"name"`
			Filters      json.RawMessage `json:"filters"`
			AlertEnabled bool            `json:"alertEnabled"`
		}
		if err := common.DecodeJSON(r, &req); err != nil {
			return nil, err
		}
		req.Name = strings.TrimSpace(req.Name)
		if n := utf8.RuneCountInString(req.Name); n < 1 || n > maxNameLen {
			return nil, common.ErrValidation("name", "name must have 1 to 100 characters")
		}
		return h.Svc.Save(r.Context(), tenantID, user, req.Name, req.Filters, req.AlertEnabled)
	})
}

func (h *Handler) deleteSaved(w http.ResponseWriter, r *http.Request) {
	h.customer(w, r, "delete saved search", http.StatusNoContent, func(tenantID, user pgtype.UUID) (any, error) {
		id, err := savedID(r)
		if err != nil {
			return nil, err
		}
		return nil, h.Svc.DeleteSaved(r.Context(), tenantID, user, id)
	})
}

func (h *Handler) setAlert(w http.ResponseWriter, r *http.Request) {
	h.customer(w, r, "change saved search alert", http.StatusOK, func(tenantID, user pgtype.UUID) (any, error) {
		id, err := savedID(r)
		if err != nil {
			return nil, err
		}
		var req struct {
			AlertEnabled *bool `json:"alertEnabled"`
		}
		if err := common.DecodeJSON(r, &req); err != nil {
			return nil, err
		}
		if req.AlertEnabled == nil {
			return nil, common.ErrValidation("alertEnabled", "alertEnabled is required")
		}
		return h.Svc.SetAlert(r.Context(), tenantID, user, id, *req.AlertEnabled)
	})
}

// customer runs one request of a signed-in customer and writes its answer.
func (h *Handler) customer(w http.ResponseWriter, r *http.Request, action string, status int, run func(tenantID, user pgtype.UUID) (any, error)) {
	tenantID, hasTenant := common.TenantUUID(r)
	user, signedIn := common.UserUUID(r)
	var body any
	var err error
	switch {
	case !signedIn:
		err = common.ErrUnauthorized()
	case !hasTenant:
		err = common.ErrMissingTenant()
	default:
		body, err = run(tenantID, user)
	}
	switch {
	case err != nil:
		common.WriteError(w, r, err, action)
	case status == http.StatusNoContent:
		w.WriteHeader(status)
	default:
		common.JSON(w, status, body)
	}
}

func savedID(r *http.Request) (pgtype.UUID, error) {
	id, ok := common.ParseUUID(chi.URLParam(r, "id"))
	if !ok {
		return id, common.ErrNotFound("saved search not found")
	}
	return id, nil
}
