package common

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/tenant"
)

// ParseUUID parses the canonical text form of a UUID.
func ParseUUID(value string) (pgtype.UUID, bool) {
	parsed, err := uuid.Parse(value)
	return pgtype.UUID{Bytes: parsed, Valid: err == nil}, err == nil
}

// TenantUUID is the tenant the resolver put on the request.
func TenantUUID(r *http.Request) (pgtype.UUID, bool) {
	raw, _ := tenant.FromContext(r.Context())
	return ParseUUID(raw)
}

// UserUUID is the signed-in user, if any.
func UserUUID(r *http.Request) (pgtype.UUID, bool) {
	raw, _ := UserID(r.Context())
	return ParseUUID(raw)
}

// ErrNotFound is a 404 NOT_FOUND.
func ErrNotFound(message string) *AppError {
	return &AppError{HTTPStatus: http.StatusNotFound, Code: "NOT_FOUND", Message: message}
}

// ErrUnauthorized is a 401 UNAUTHORIZED.
func ErrUnauthorized() *AppError {
	return &AppError{HTTPStatus: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "login required"}
}

// ErrMissingTenant is a 400 MISSING_TENANT.
func ErrMissingTenant() *AppError {
	return &AppError{HTTPStatus: http.StatusBadRequest, Code: "MISSING_TENANT", Message: "tenant is required"}
}

// ErrValidation is a 400 VALIDATION_ERROR that names the field.
func ErrValidation(field, message string) *AppError {
	return &AppError{HTTPStatus: http.StatusBadRequest, Code: "VALIDATION_ERROR", Message: message, Details: map[string]any{"field": field}}
}

// DecodeJSON reads the request body into v. A malformed body is a 400
// INVALID_BODY.
func DecodeJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return &AppError{HTTPStatus: http.StatusBadRequest, Code: "INVALID_BODY", Message: "invalid request body"}
	}
	return nil
}

// WriteError answers an AppError as it is. Any other error is logged with action
// and answered with a general 500, so its text never reaches the client.
func WriteError(w http.ResponseWriter, r *http.Request, err error, action string) {
	var appErr *AppError
	if errors.As(err, &appErr) {
		status, code := appErr.HTTPStatus, appErr.Code
		if status == 0 {
			status = http.StatusBadRequest
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		JSONError(w, status, code, appErr.Message, appErr.Details)
		return
	}
	zerolog.Ctx(r.Context()).Error().Err(err).Str("path", r.URL.Path).Msg("failed to " + action)
	JSONError(w, http.StatusInternalServerError, "INTERNAL", "failed to "+action, nil)
}
