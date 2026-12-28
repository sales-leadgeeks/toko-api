package app

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/noah-isme/backend-toko/internal/common"
)

const (
	// maxWaiting is how many requests of one address may wait for their turn, and turnWait
	// how long.
	maxWaiting = 100
	turnWait   = 30 * time.Second
)

// turns lets a few requests of one address run at once; its others wait. The limits count
// requests per minute, and all of a minute sent at the same moment would keep every
// database connection busy for everybody.
type turns struct {
	most  int
	mu    sync.Mutex
	lines map[string]*line
}

type line struct {
	running chan struct{}
	people  int // running and waiting
}

// take waits for a turn. leave gives it back.
func (t *turns) take(ctx context.Context, from string) (leave func(), ok bool) {
	t.mu.Lock()
	l := t.lines[from]
	if l == nil {
		l = &line{running: make(chan struct{}, t.most)}
		t.lines[from] = l
	}
	if l.people >= t.most+maxWaiting {
		t.mu.Unlock()
		return nil, false
	}
	l.people++
	t.mu.Unlock()
	goAway := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if l.people--; l.people == 0 {
			delete(t.lines, from)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, turnWait)
	defer cancel()
	select {
	case l.running <- struct{}{}:
		return sync.OnceFunc(func() {
			<-l.running
			goAway()
		}), true
	case <-ctx.Done():
		goAway()
		return nil, false
	}
}

// isStream tells an event stream, which lasts for minutes and has limits of its own.
func isStream(r *http.Request) bool {
	parts := strings.Split(r.URL.Path, "/")
	n := len(parts)
	return r.Method == http.MethodGet && n > 3 && parts[n-1] == "events" && (parts[n-3] == "orders" || parts[n-3] == "tickets")
}

func tooManyAtOnce(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", "5")
	common.JSONError(w, http.StatusTooManyRequests, "RATE_LIMIT_EXCEEDED", message, map[string]any{"retryAfter": 5})
}
