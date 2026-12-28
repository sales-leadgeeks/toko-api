package ratelimit

import (
	"context"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/noah-isme/backend-toko/internal/common"
)

// Config describes how to derive a rate limit key and thresholds.
type Config struct {
	Key    func(*http.Request) string
	Window time.Duration
	Max    int
}

// Handler enforces rate limits before delegating to the next handler.
type Handler struct {
	Limiter Limiter
	Config  Config
	OnError func(error)
}

// Middleware implements the http.Handler middleware interface.
func (h Handler) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.Config.Key == nil {
			next.ServeHTTP(w, r)
			return
		}
		// Requests without a key are not limited.
		if key := h.Config.Key(r); key != "" && !h.Allow(w, r, key) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Allow counts a request against key. It writes the 429 and returns false when
// the limit is reached. Handlers call it for a key only the request body names.
func (h Handler) Allow(w http.ResponseWriter, r *http.Request, key string) bool {
	allowed, remaining, resetAt, err := h.Limiter.Allow(r.Context(), key, h.Config.Window, h.Config.Max)
	if err != nil {
		if h.OnError != nil {
			h.OnError(err)
		}
		return true
	}

	headers := w.Header()
	headers.Set("X-RateLimit-Limit", strconv.Itoa(max(h.Config.Max, 0)))
	headers.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	headers.Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
	if !allowed {
		h.Refuse(w, resetAt)
	}
	return allowed
}

// Refuse answers with 429.
func (h Handler) Refuse(w http.ResponseWriter, resetAt time.Time) {
	retryAfter := max(int(time.Until(resetAt).Seconds()), 0)
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	common.JSONError(w, http.StatusTooManyRequests, "RATE_LIMIT_EXCEEDED", "too many requests, please try again later", map[string]any{"retryAfter": retryAfter})
}

// Reached reports whether key was counted as often as allowed, and until when at most.
// It counts nothing: together with Count it limits only what went wrong.
func (h Handler) Reached(r *http.Request, key string) (until time.Time, reached bool) {
	n, err := h.Limiter.Count(r.Context(), key, h.Config.Window)
	if err != nil && h.OnError != nil {
		h.OnError(err)
	}
	return time.Now().Add(h.Config.Window), err == nil && h.Config.Max > 0 && n >= int64(h.Config.Max)
}

// Count counts one event against key and tells whether it is within the limit. The event
// happened, so it counts also when the client is gone.
func (h Handler) Count(r *http.Request, key string) bool {
	return h.Try(nil, r.WithContext(context.WithoutCancel(r.Context())), key) == nil
}

// Try counts one event against key. Above the limit it returns the 429 for a handler that
// answers later, and sets its headers on w unless that is nil.
func (h Handler) Try(w http.ResponseWriter, r *http.Request, key string) error {
	_, err := h.Hold(w, r, key)
	return err
}

// Hold is Try for an event that may turn out not to happen: undo takes it back.
func (h Handler) Hold(w http.ResponseWriter, r *http.Request, key string) (undo func(), refused error) {
	undo, allowed, _, resetAt, err := h.Limiter.hold(r.Context(), key, h.Config.Window, h.Config.Max)
	if err != nil && h.OnError != nil {
		h.OnError(err)
	}
	if err != nil || allowed {
		return undo, nil
	}
	retryAfter := max(int(time.Until(resetAt).Seconds()), 0)
	if w != nil {
		headers := w.Header()
		headers.Set("Retry-After", strconv.Itoa(retryAfter))
		headers.Set("X-RateLimit-Limit", strconv.Itoa(max(h.Config.Max, 0)))
		headers.Set("X-RateLimit-Remaining", "0")
		headers.Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
	}
	return undo, &common.AppError{Code: "RATE_LIMIT_EXCEEDED", Message: "too many requests, please try again later", HTTPStatus: http.StatusTooManyRequests, Details: map[string]any{"retryAfter": retryAfter}}
}

// EmailKey names an email address in a key without showing it.
func EmailKey(email string) string {
	return common.Fingerprint(strings.ToLower(strings.TrimSpace(email)))
}

// AddressKey names a network address in a key. A connection usually has a whole /64 of
// IPv6 addresses, so that is what counts.
func AddressKey(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return "unknown"
	}
	if ip = ip.Unmap().WithZone(""); ip.Is6() {
		prefix, _ := ip.Prefix(64)
		return prefix.String()
	}
	return ip.String()
}
