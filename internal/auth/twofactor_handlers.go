package auth

import (
	"net/http"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/rbac"
)

// staff reports whether the caller may switch two-factor sign-in on: any staff
// role of the store, or a platform admin.
func staff(r *http.Request) bool {
	role, ok := rbac.RoleFromContext(r.Context())
	return (ok && role.IsStaff()) || rbac.IsPlatformAdmin(r.Context())
}

// twoFactorOff answers 404 FEATURE_DISABLED while the feature is off.
func (h *Handler) twoFactorOff(w http.ResponseWriter) bool {
	if h.Service.TwoFactorEnabled() {
		return false
	}
	common.JSONError(w, http.StatusNotFound, "FEATURE_DISABLED", "two-factor sign-in is not available", nil)
	return true
}

// TwoFactorStatus handles GET /api/v1/auth/2fa.
func (h *Handler) TwoFactorStatus(w http.ResponseWriter, r *http.Request) {
	if h.twoFactorOff(w) {
		return
	}
	userID, _ := common.UserID(r.Context())
	status, err := h.Service.TwoFactorStatus(r.Context(), userID, staff(r))
	if err != nil {
		common.WriteError(w, r, err, "load two-factor status")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": status})
}

type twoFactorRequest struct {
	Password       string `json:"password"`
	Code           string `json:"code"`
	ChallengeToken string `json:"challengeToken"`
}

// SetupTwoFactor handles POST /api/v1/auth/2fa/setup.
func (h *Handler) SetupTwoFactor(w http.ResponseWriter, r *http.Request) {
	if h.twoFactorOff(w) {
		return
	}
	if !staff(r) {
		common.JSONError(w, http.StatusForbidden, "FORBIDDEN", "two-factor sign-in is for staff accounts", nil)
		return
	}
	h.twoFactor(w, r, "set up two-factor sign-in", func(userID string, req twoFactorRequest) (any, error) {
		return h.Service.SetupTwoFactor(r.Context(), userID, req.Password)
	})
}

// EnableTwoFactor handles POST /api/v1/auth/2fa/enable.
func (h *Handler) EnableTwoFactor(w http.ResponseWriter, r *http.Request) {
	if h.twoFactorOff(w) {
		return
	}
	h.twoFactor(w, r, "enable two-factor sign-in", func(userID string, req twoFactorRequest) (any, error) {
		codes, err := h.Service.EnableTwoFactor(r.Context(), userID, req.Code)
		return map[string]any{"enabled": true, "recoveryCodes": codes}, err
	})
}

// RenewRecoveryCodes handles POST /api/v1/auth/2fa/recovery-codes.
func (h *Handler) RenewRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	if h.twoFactorOff(w) {
		return
	}
	h.twoFactor(w, r, "renew recovery codes", func(userID string, req twoFactorRequest) (any, error) {
		codes, err := h.Service.RenewRecoveryCodes(r.Context(), userID, req.Code)
		return map[string]any{"recoveryCodes": codes}, err
	})
}

// DisableTwoFactor handles POST /api/v1/auth/2fa/disable. Like VerifyTwoFactor it
// works while the feature is off, so no account is locked out by the switch.
func (h *Handler) DisableTwoFactor(w http.ResponseWriter, r *http.Request) {
	h.twoFactor(w, r, "disable two-factor sign-in", func(userID string, req twoFactorRequest) (any, error) {
		return nil, h.Service.DisableTwoFactor(r.Context(), userID, req.Password, req.Code)
	})
}

// VerifyTwoFactor handles POST /api/v1/auth/2fa/verify, the second step of a
// sign-in.
func (h *Handler) VerifyTwoFactor(w http.ResponseWriter, r *http.Request) {
	var req twoFactorRequest
	err := common.DecodeJSON(r, &req)
	var result LoginResult
	if err == nil {
		result, err = h.Service.VerifyTwoFactor(r.Context(), req.ChallengeToken, req.Code, r.UserAgent(), common.ClientIP(r))
	}
	if err != nil {
		common.WriteError(w, r, err, "verify two-factor code")
		return
	}
	h.writeSession(w, result)
}

func (h *Handler) twoFactor(w http.ResponseWriter, r *http.Request, action string, run func(userID string, req twoFactorRequest) (any, error)) {
	var req twoFactorRequest
	if err := common.DecodeJSON(r, &req); err != nil {
		common.WriteError(w, r, err, action)
		return
	}
	userID, _ := common.UserID(r.Context())
	data, err := run(userID, req)
	switch {
	case err != nil:
		common.WriteError(w, r, err, action)
	case data == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		common.JSON(w, http.StatusOK, map[string]any{"data": data})
	}
}
