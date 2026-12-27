package ratelimit

import (
	"net/http"
	"strconv"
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
		if !h.Allow(w, r, h.Config.Key(r)) {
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
	if allowed {
		return true
	}
	retryAfter := max(int(time.Until(resetAt).Seconds()), 0)
	headers.Set("Retry-After", strconv.Itoa(retryAfter))
	common.JSONError(w, http.StatusTooManyRequests, "RATE_LIMIT_EXCEEDED", "too many requests, please try again later", map[string]any{"retryAfter": retryAfter})
	return false
}
