package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/httpserver"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/ratelimit"
)

// Limits of one stream.
const (
	retryAfter   = 5 * time.Second
	keepAlive    = 20 * time.Second
	writeTimeout = 30 * time.Second
)

// Gate limits how many streams are open in this process, because each holds a
// connection and one of the server's request slots.
type Gate struct {
	PerUser int
	// PerAddress counts the streams of all users at one address; 0 is no limit.
	PerAddress int
	Total      int

	mu    sync.Mutex
	total int
	users map[string]int
	from  map[string]int
}

// Enter counts a stream of a user. It answers 429 TOO_MANY_STREAMS and returns
// false when a limit is reached. leave must be called otherwise.
func (g *Gate) Enter(w http.ResponseWriter, r *http.Request, kind, user string) (leave func(), ok bool) {
	address := ratelimit.AddressKey(common.ClientIP(r))
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.users[user] >= g.PerUser || g.PerAddress > 0 && g.from[address] >= g.PerAddress || g.total >= g.Total {
		obs.IncStreamRefused(kind)
		w.Header().Set("Retry-After", "60")
		common.WriteError(w, r, common.NewAppError("TOO_MANY_STREAMS", "too many open event streams", http.StatusTooManyRequests, nil), "open event stream")
		return nil, false
	}
	if g.users == nil {
		g.users, g.from = map[string]int{}, map[string]int{}
	}
	g.users[user]++
	g.from[address]++
	g.total++
	obs.AddOpenStreams(kind, 1)
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.total--
		if g.users[user]--; g.users[user] == 0 {
			delete(g.users, user)
		}
		if g.from[address]--; g.from[address] == 0 {
			delete(g.from, address)
		}
		obs.AddOpenStreams(kind, -1)
	}, true
}

// Writer sends events to one client.
type Writer struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// Open starts the answer.
func Open(w http.ResponseWriter) (*Writer, error) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx passes every event on at once
	s := &Writer{w: w, rc: http.NewResponseController(w)}
	return s, s.write(fmt.Sprintf("retry: %d\n\n", retryAfter.Milliseconds()))
}

// Send writes an event. An empty id leaves the client's last event id as it is.
func (s *Writer) Send(id, event string, data any) error {
	raw, err := json.Marshal(data) // one line: JSON escapes line breaks
	if err != nil {
		return fmt.Errorf("encode %s: %w", event, err)
	}
	if id != "" {
		id = "id: " + id + "\n"
	}
	return s.write(fmt.Sprintf("%sevent: %s\ndata: %s\n\n", id, event, raw))
}

func (s *Writer) write(text string) error {
	if err := httpserver.KeepOpen(s.w, writeTimeout); err != nil {
		return err
	}
	if _, err := s.w.Write([]byte(text)); err != nil {
		return err
	}
	return s.rc.Flush()
}

// Follow passes every update to handle until handle is done or fails, the row is
// gone, the client leaves, the server stops, or maxAge is over. The client then
// connects again.
func Follow[T any](ctx context.Context, s *Writer, updates <-chan T, maxAge time.Duration, handle func(T) (done bool, err error)) {
	end := time.NewTimer(maxAge)
	defer end.Stop()
	beat := time.NewTicker(keepAlive)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-httpserver.Stopping(ctx):
			return
		case <-end.C:
			return
		case <-beat.C:
			if s.write(": keep-alive\n\n") != nil {
				return
			}
		case state, ok := <-updates:
			if !ok {
				return
			}
			if done, err := handle(state); done || err != nil {
				return
			}
		}
	}
}
