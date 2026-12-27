package health

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"
)

// Checker represents dependencies that can be probed for readiness.
type Checker interface {
	PingDB(ctx context.Context, timeout time.Duration) error
	PingRedis(ctx context.Context, timeout time.Duration) error
}

// Handler exposes HTTP handlers for health endpoints.
type Handler struct {
	Checker      Checker
	DBTimeout    time.Duration
	RedisTimeout time.Duration
	// OnError receives why a dependency check failed; the public answer only
	// says that it did.
	OnError func(dependency string, err error)
}

var ready atomic.Bool

func init() {
	ready.Store(true)
}

// SetReady updates the readiness flag used by Ready handler.
func SetReady(v bool) {
	ready.Store(v)
}

// Live reports liveness status.
func (h Handler) Live(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// unavailable is what a failed check reports. The cause can name hosts and
// users, and the endpoint is public.
const unavailable = "unavailable"

// Ready reports whether this instance should receive traffic. Without the
// database it cannot serve anything, so the answer is 503. Without Redis it
// still serves the catalog and checkout: taking every instance out of rotation
// would turn a degraded shop into a closed one, so the answer stays 200 and the
// body says which dependency is missing.
func (h Handler) Ready(w http.ResponseWriter, r *http.Request) {
	if !ready.Load() {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	if h.Checker == nil {
		http.Error(w, "dependencies unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	status := map[string]string{
		"db":    h.report("db", h.Checker.PingDB(ctx, h.dbTimeout())),
		"redis": h.report("redis", h.Checker.PingRedis(ctx, h.redisTimeout())),
	}
	w.Header().Set("Content-Type", "application/json")
	if status["db"] != "ok" {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(status)
}

func (h Handler) report(dependency string, err error) string {
	if err == nil {
		return "ok"
	}
	if h.OnError != nil {
		h.OnError(dependency, err)
	}
	return unavailable
}

func (h Handler) dbTimeout() time.Duration {
	if h.DBTimeout <= 0 {
		return 500 * time.Millisecond
	}
	return h.DBTimeout
}

func (h Handler) redisTimeout() time.Duration {
	if h.RedisTimeout <= 0 {
		return 300 * time.Millisecond
	}
	return h.RedisTimeout
}
