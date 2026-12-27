package common

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
)

// MaxIdempotencyKeyLen bounds keys that are stored with the row they created.
const MaxIdempotencyKeyLen = 200

// ValidateIdempotencyKey accepts an empty key or up to MaxIdempotencyKeyLen
// printable ASCII characters.
func ValidateIdempotencyKey(key string) error {
	valid := len(key) <= MaxIdempotencyKeyLen
	for i := 0; valid && i < len(key); i++ {
		valid = key[i] > ' ' && key[i] <= '~'
	}
	if valid {
		return nil
	}
	return &AppError{
		HTTPStatus: http.StatusBadRequest,
		Code:       "IDEMPOTENCY_KEY_INVALID",
		Message:    fmt.Sprintf("Idempotency-Key must be at most %d printable ASCII characters", MaxIdempotencyKeyLen),
	}
}

// ErrIdempotencyKeyReused answers a key that was already used with another
// request.
func ErrIdempotencyKeyReused() *AppError {
	return &AppError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Code:       "IDEMPOTENCY_KEY_REUSED",
		Message:    "Idempotency-Key was already used with a different request",
	}
}

// Fingerprint hashes the parts of a request that decide its effect, in order.
func Fingerprint(parts ...any) string {
	payload, _ := json.Marshal(parts)
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
