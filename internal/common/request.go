package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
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

// maxAnonIDLen is the longest anonId a guest may send.
const maxAnonIDLen = 128

// Truncate cuts s to at most most characters.
func Truncate(s string, most int) string {
	if len(s) <= most {
		return s
	}
	n := 0
	for i := range s {
		if n == most {
			return s[:i]
		}
		n++
	}
	return s
}

// OrderNumber is the number of an order as a customer typed it.
func OrderNumber(typed string) string { return strings.ToUpper(strings.TrimSpace(typed)) }

// Inbox returns the mailbox an address delivers to: the part after a plus is a tag, and
// Gmail ignores dots.
func Inbox(email string) string {
	local, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if name, _, tagged := strings.Cut(local, "+"); tagged && name != "" {
		local = name
	}
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		local = strings.ReplaceAll(local, ".", "")
	}
	return local + "@" + domain
}

// ErrorText is the message of err for a column of the database: at most most characters, and
// nothing that Postgres refuses. It may repeat what another server answered.
func ErrorText(err error, most int) string {
	return Truncate(strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "?"), "\x00", ""), most)
}

// MaxStock is the most pieces staff can enter for a variant. Sums and the pieces that come
// back from orders have to fit as well.
const MaxStock = 1_000_000_000

// MaxPrice is the highest price staff can enter, in rupiah: no quantity of an order makes the
// total overflow.
const MaxPrice = 1_000_000_000_000

// CheckLength refuses a text of more than most characters.
func CheckLength(field, text string, most int) error {
	if utf8.RuneCountInString(text) > most {
		return ErrValidation(field, fmt.Sprintf("%s must have at most %d characters", field, most))
	}
	return nil
}

// GuestID checks the anonId in a request. It is "" when the request has a token: a
// customer is known by the account, and an expired token does not say who asks.
func GuestID(r *http.Request, anonID string) (string, error) {
	anonID = strings.TrimSpace(anonID)
	if err := CheckAnonID(anonID); err != nil {
		return "", err
	}
	if r.Header.Get("Authorization") != "" {
		return "", nil
	}
	return anonID, nil
}

// CheckAnonID refuses an anonId that is too long.
func CheckAnonID(anonID string) error { return CheckLength("anonId", anonID, maxAnonIDLen) }

// ErrBadRequest is a 400 BAD_REQUEST. message is written for the client.
func ErrBadRequest(message string) *AppError {
	return &AppError{HTTPStatus: http.StatusBadRequest, Code: "BAD_REQUEST", Message: message}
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

// ClientFault recognises what the database refuses because of the request itself. It is nil
// for every other error.
func ClientFault(err error) *AppError {
	var refused *pgconn.PgError
	if !errors.As(err, &refused) {
		return nil
	}
	switch {
	case refused.Code == "22021" || refused.Code == "22P05": // a NUL character
		return ErrBadRequest("the request contains a character that cannot be stored")
	case refused.Code == "23503" && strings.HasSuffix(refused.ConstraintName, "tenant_id_fkey"):
		return ErrNotFound("store not found")
	}
	return nil
}

// BodyError explains a body that could not be read: a number that does not fit, such as a
// barcode in the field of the stock, or message.
func BodyError(err error, message string) *AppError {
	var wrong *json.UnmarshalTypeError
	if errors.As(err, &wrong) && strings.HasPrefix(wrong.Value, "number ") {
		return ErrValidation(wrong.Field, "the number "+strings.TrimPrefix(wrong.Value, "number ")+" is too large or not a whole number")
	}
	return ErrBadRequest(message)
}

// WriteError answers an AppError as it is. Any other error is logged with action
// and answered with a general 500 INTERNAL, so its text never reaches the client.
func WriteError(w http.ResponseWriter, r *http.Request, err error, action string) {
	WriteCodedError(w, r, err, "INTERNAL", action)
}

// WriteCodedError is WriteError for endpoints whose 500 answer has its own code.
func WriteCodedError(w http.ResponseWriter, r *http.Request, err error, code, action string) {
	appErr := ClientFault(err)
	if appErr != nil || errors.As(err, &appErr) {
		status, code := appErr.HTTPStatus, appErr.Code
		if status == 0 {
			status = http.StatusBadRequest
		}
		if code == "" {
			code = "BAD_REQUEST"
		}
		if status >= http.StatusInternalServerError {
			zerolog.Ctx(r.Context()).Error().Err(err).Str("path", r.URL.Path).Str("code", code).Msg("failed to " + action)
		}
		JSONError(w, status, code, appErr.Message, appErr.Details)
		return
	}
	zerolog.Ctx(r.Context()).Error().Err(err).Str("path", r.URL.Path).Msg("failed to " + action)
	JSONError(w, http.StatusInternalServerError, code, "failed to "+action, nil)
}
