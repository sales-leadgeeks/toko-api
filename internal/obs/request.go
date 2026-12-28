package obs

import (
	"net/http"
	"regexp"
	"runtime/debug"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/common"
)

// validRequestID accepts the ids proxies and clients generate. Anything else is
// replaced, because the id is copied to the logs and to the response.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._:/+=-]{1,128}$`)

// RequestID gives every request an id, taken from its X-Request-Id header when it
// has a usable one, and sends it back in the same header of the response.
func RequestID(next http.Handler) http.Handler {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(common.RequestIDHeader, middleware.GetReqID(r.Context()))
		next.ServeHTTP(w, r)
	})
	withID := middleware.RequestID(echo)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get(common.RequestIDHeader); id != "" && !validRequestID.MatchString(id) {
			r.Header.Del(common.RequestIDHeader)
		}
		withID.ServeHTTP(w, r)
	})
}

// Recoverer answers a panic with the standard 500 error and logs it with its
// stack. Mount it inside RequestLogger too, so that the access log and the metrics
// see the 500.
func Recoverer(logger zerolog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			recorder := NewStatusRecorder(w)
			recorder.status = 0
			defer func() {
				p := recover()
				if p == nil {
					return
				}
				if p == http.ErrAbortHandler {
					// The server's own way to drop a connection.
					panic(p)
				}
				logger.Error().
					Interface("panic", p).
					Bytes("stack", debug.Stack()).
					Str("method", r.Method).
					Str("path", r.URL.Path).
					Str("request_id", middleware.GetReqID(r.Context())).
					Msg("request handler panicked")
				if recorder.Status() == 0 && recorder.BytesWritten() == 0 {
					common.JSONError(w, http.StatusInternalServerError, "INTERNAL", "internal server error", nil)
				}
			}()
			next.ServeHTTP(recorder, r)
		})
	}
}
