package privacy

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noah-isme/backend-toko/internal/common"
)

// Handler exposes the caller's own data.
type Handler struct {
	Svc *Service
}

// Get handles GET /users/me/privacy.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	h.own(w, r, "load privacy preferences", func(user pgtype.UUID) (any, error) {
		return h.Svc.Get(r.Context(), user)
	})
}

// Update handles PUT /users/me/privacy.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	h.own(w, r, "save privacy preferences", func(user pgtype.UUID) (any, error) {
		var in struct {
			Preferences
			// Clients from before this choice existed do not send it.
			CartReminders *bool `json:"cartReminders"`
		}
		if err := common.DecodeJSON(r, &in); err != nil {
			return nil, common.NewAppError("BAD_REQUEST", "invalid privacy preferences", http.StatusBadRequest, nil)
		}
		p := in.Preferences
		if in.CartReminders != nil {
			p.CartReminders = *in.CartReminders
		} else {
			saved, err := h.Svc.Get(r.Context(), user)
			if err != nil {
				return nil, err
			}
			p.CartReminders = saved.CartReminders
		}
		return p, h.Svc.Save(r.Context(), user, p)
	})
}

// Export handles GET /users/me/data-export.
func (h *Handler) Export(w http.ResponseWriter, r *http.Request) {
	h.own(w, r, "export the account data", func(user pgtype.UUID) (any, error) {
		return h.Svc.Export(r.Context(), user)
	})
}

// Delete handles DELETE /users/me.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	h.own(w, r, "delete the account", func(user pgtype.UUID) (any, error) {
		return nil, h.Svc.Delete(r.Context(), user)
	})
}

func (h *Handler) own(w http.ResponseWriter, r *http.Request, action string, run func(user pgtype.UUID) (any, error)) {
	user, ok := common.UserUUID(r)
	if !ok {
		common.WriteError(w, r, common.ErrUnauthorized(), action)
		return
	}
	data, err := run(user)
	switch {
	case err != nil:
		common.WriteError(w, r, err, action)
	case data == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		common.JSON(w, http.StatusOK, map[string]any{"data": data})
	}
}
