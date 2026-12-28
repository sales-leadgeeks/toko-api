package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
	"github.com/noah-isme/backend-toko/internal/rbac"
)

const defaultRefreshCookiePath = "/api/v1/auth"

// Handler exposes HTTP handlers for authentication and account endpoints.
type Handler struct {
	Service               *Service
	RefreshCookieName     string
	RefreshCookieDomain   string
	RefreshCookieSecure   bool
	RefreshCookieSameSite http.SameSite
	RefreshCookiePath     string

	// LoginFailures limits the wrong passwords per account, on top of the limit per
	// address. A sign-in that succeeds does not count.
	LoginFailures *ratelimit.Handler
	// AccountMail limits the mail with a link that anybody can have sent to an address.
	AccountMail *ratelimit.Handler
	// WrongPassword, when set, counts a wrong password for the address of the client.
	WrongPassword func(*http.Request)

	// RecordReferral, when set, remembers the referral code of a new account. It
	// reports nothing, so a wrong code changes neither the outcome nor the answer.
	RecordReferral func(ctx context.Context, tenantID, userID pgtype.UUID, code string)
}

type registerRequest struct {
	Name     string  `json:"name"`
	Email    string  `json:"email"`
	Password string  `json:"password"`
	Locale   *string `json:"locale"`
	// ReferralCode takes any type: a malformed code must not stop the registration.
	ReferralCode any `json:"referralCode"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type forgotRequest struct {
	Email string `json:"email"`
}

type resetRequest struct {
	Token       string `json:"token"`
	NewPassword string `json:"newPassword"`
}

type refreshResponse struct {
	AccessToken string `json:"accessToken"`
}

// Register handles POST /api/v1/auth/register.
func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req registerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	tenantID, ok := common.TenantUUID(r)
	if !ok {
		h.writeError(w, r, common.ErrMissingTenant())
		return
	}
	user, err := h.Service.Register(r.Context(), tenantID, req.Name, req.Email, req.Password, req.Locale)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if h.AccountMail != nil && !h.AccountMail.Count(r, accountMailKey("confirm", user.Email)) {
		// Somebody registers an address, deletes the account and begins again.
		zerolog.Ctx(r.Context()).Warn().Msg("no confirmation mail: too many to one address")
	} else if err := h.Service.SendEmailVerification(r.Context(), user.Email); err != nil {
		zerolog.Ctx(r.Context()).Warn().Err(err).Msg("send the confirmation mail") // the customer can ask for another
	}
	if code, ok := req.ReferralCode.(string); ok && h.RecordReferral != nil {
		userID, _ := common.ParseUUID(user.ID)
		h.RecordReferral(r.Context(), tenantID, userID, code)
	}
	common.JSON(w, http.StatusCreated, map[string]any{"data": user})
}

// Login handles POST /api/v1/auth/login.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	ip, account := common.ClientIP(r), "login-account:"+ratelimit.EmailKey(req.Email)
	if limit := h.LoginFailures; limit != nil {
		// Whoever is signed in from this address already is no stranger guessing.
		if until, reached := limit.Reached(r, account); reached && !h.Service.SignedInFrom(r.Context(), req.Email, ip) {
			limit.Refuse(w, until)
			return
		}
	}
	result, err := h.Service.Login(r.Context(), req.Email, req.Password, r.UserAgent(), ip)
	if err != nil {
		var refused *common.AppError
		if errors.As(err, &refused) && refused.Code == CodeInvalidCredentials {
			if h.LoginFailures != nil {
				h.LoginFailures.Count(r, account)
			}
			if h.WrongPassword != nil {
				h.WrongPassword(r)
			}
		}
		h.writeError(w, r, err)
		return
	}
	h.writeSession(w, result)
}

func (h *Handler) writeSession(w http.ResponseWriter, result LoginResult) {
	h.setRefreshCookie(w, result.RefreshToken, result.RefreshExpiry)
	common.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"user":                  result.User,
			"accessToken":           result.AccessToken,
			"accessTokenExpiresAt":  result.AccessExpiry,
			"refreshTokenExpiresAt": result.RefreshExpiry,
		},
	})
}

// Refresh handles POST /api/v1/auth/refresh.
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	token := h.refreshTokenFromRequest(r)
	if token == "" {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing refresh cookie", nil)
		return
	}
	result, err := h.Service.Refresh(r.Context(), token)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if result.RefreshToken != "" {
		h.setRefreshCookie(w, result.RefreshToken, result.RefreshExpiry)
	}
	access := refreshResponse{AccessToken: result.AccessToken}
	// "accessToken" at the top level is the older form; new clients read "data".
	common.JSON(w, http.StatusOK, map[string]any{"data": access, "accessToken": access.AccessToken})
}

// Logout handles POST /api/v1/auth/logout.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	h.clearRefreshCookie(w)
	if token := h.refreshTokenFromRequest(r); token != "" {
		if err := h.Service.Logout(r.Context(), token); err != nil {
			h.writeError(w, r, err) // the session is still open
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// Me handles GET /api/v1/auth/me.
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	userID, ok := common.UserID(r.Context())
	if !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid token", nil)
		return
	}
	user, err := h.Service.Me(r.Context(), userID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if role, ok := rbac.RoleFromContext(r.Context()); ok {
		perms := rbac.PermissionStrings(role)
		user.Role = string(role)
		user.Permissions = &perms
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": user})
}

// ListSessions handles GET /api/v1/auth/sessions.
func (h *Handler) ListSessions(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	userID, ok := common.UserID(r.Context())
	if !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid token", nil)
		return
	}
	sessions, err := h.Service.ListSessions(r.Context(), userID, h.refreshTokenFromRequest(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": sessions})
}

// LogoutAll handles POST /api/v1/auth/logout/all.
func (h *Handler) LogoutAll(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	userID, ok := common.UserID(r.Context())
	if !ok {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid token", nil)
		return
	}
	if err := h.Service.LogoutAll(r.Context(), userID); err != nil {
		h.writeError(w, r, err)
		return
	}
	h.clearRefreshCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// Reset handles POST /api/v1/auth/password/reset.
func (h *Handler) Reset(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req resetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	if err := h.Service.Reset(r.Context(), req.Token, req.NewPassword); err != nil {
		h.writeError(w, r, err)
		return
	}
	h.clearRefreshCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// Forgot handles POST /api/v1/auth/password/forgot.
func (h *Handler) Forgot(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req forgotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	if !h.mayMail(w, r, "reset", req.Email) {
		return
	}
	if err := h.Service.Forgot(r.Context(), req.Email); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UpdateProfile handles PATCH /api/v1/users/me.
func (h *Handler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	userID, ok := common.UserID(r.Context())
	if !ok || userID == "" {
		common.JSONError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid token", nil)
		return
	}
	// Pointers distinguish "field omitted" from "field set to empty".
	var req struct {
		Name   *string `json:"name"`
		Phone  *string `json:"phone"`
		Locale *string `json:"locale"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	if req.Name == nil && req.Phone == nil && req.Locale == nil {
		common.JSONError(w, http.StatusBadRequest, "VALIDATION_ERROR", "no fields to update", nil)
		return
	}
	user, err := h.Service.UpdateProfile(r.Context(), userID, req.Name, req.Phone, req.Locale)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"data": user})
}

// VerifyEmail handles POST /api/v1/auth/email/verify.
func (h *Handler) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	user, again, err := h.Service.VerifyEmail(r.Context(), req.Token)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if again && h.refreshTokenFromRequest(r) != "" {
		// The page of the storefront loads the account after a success, which makes it send
		// the token again, without end (docs/WEB_HANDOFF.md WEB-49). It shows this text.
		common.JSONError(w, http.StatusConflict, "EMAIL_ALREADY_VERIFIED", "Alamat email Anda sudah dikonfirmasi.", nil)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{"message": "email verified", "user": user},
	})
}

// ResendVerification handles POST /api/v1/auth/email/resend. It always reports
// success so the endpoint cannot be used to probe which emails are registered.
func (h *Handler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "auth service not configured", nil)
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.JSONError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request payload", nil)
		return
	}
	if !h.mayMail(w, r, "confirm", req.Email) {
		return
	}
	if err := h.Service.SendEmailVerification(r.Context(), req.Email); err != nil {
		h.writeError(w, r, err)
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{"message": "verification email sent"},
	})
}

func (h *Handler) mayMail(w http.ResponseWriter, r *http.Request, kind, email string) bool {
	return h.AccountMail == nil || h.AccountMail.Allow(w, r, accountMailKey(kind, email))
}

// accountMailKey counts each kind of mail for itself: asking for confirmation mails must not
// keep somebody from getting a new password. The address counts as it was typed: with other
// spellings of an inbox a stranger could use up the limit of its owner without a mail.
func accountMailKey(kind, email string) string {
	return "account-mail:" + kind + ":" + ratelimit.EmailKey(email)
}

func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	appErr := common.ClientFault(err)
	if appErr != nil || errors.As(err, &appErr) {
		status := appErr.HTTPStatus
		if status == 0 {
			status = http.StatusInternalServerError
		}
		if appErr.Code == "" {
			appErr.Code = "INTERNAL"
		}
		message := appErr.Message
		if message == "" {
			message = "internal error"
		}
		common.JSONError(w, status, appErr.Code, message, appErr.Details)
		return
	}
	zerolog.Ctx(r.Context()).Error().Err(err).Str("path", r.URL.Path).Msg("account request failed")
	common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "internal error", nil)
}

func (h *Handler) setRefreshCookie(w http.ResponseWriter, token string, expires time.Time) {
	if h.RefreshCookieName == "" {
		return
	}
	path := h.RefreshCookiePath
	if strings.TrimSpace(path) == "" {
		path = defaultRefreshCookiePath
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.RefreshCookieName,
		Value:    token,
		Domain:   h.RefreshCookieDomain,
		Path:     path,
		Expires:  expires,
		HttpOnly: true,
		Secure:   h.RefreshCookieSecure,
		SameSite: h.RefreshCookieSameSite,
	})
}

func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	if h.RefreshCookieName == "" {
		return
	}
	path := h.RefreshCookiePath
	if strings.TrimSpace(path) == "" {
		path = defaultRefreshCookiePath
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.RefreshCookieName,
		Value:    "",
		Domain:   h.RefreshCookieDomain,
		Path:     path,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   h.RefreshCookieSecure,
		SameSite: h.RefreshCookieSameSite,
	})
}

func (h *Handler) refreshTokenFromRequest(r *http.Request) string {
	if h.RefreshCookieName == "" {
		return ""
	}
	if cookie, err := r.Cookie(h.RefreshCookieName); err == nil {
		return strings.TrimSpace(cookie.Value)
	}
	return ""
}
