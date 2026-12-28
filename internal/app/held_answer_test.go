package app

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/httpserver"
)

func never(*http.Request) bool { return false }

// isOwn stands for the server of the storefront.
func isOwn(r *http.Request) bool { return strings.HasPrefix(r.RemoteAddr, "203.0.113.9:") }

// stuck is the connection of a client that does not read.
type stuck struct {
	*httptest.ResponseRecorder
	reached, release chan struct{}
}

func (s *stuck) Unwrap() http.ResponseWriter { return s.ResponseRecorder }

func (s *stuck) Write([]byte) (int, error) {
	close(s.reached)
	<-s.release
	return 0, errors.New("client gone")
}

func TestClientsThatDoNotReadHoldNoSlot(t *testing.T) {
	shop := inFlight(1, 0, nil, never, isOwn)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 50_000))
	}))
	get := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/api/v1/products", nil) }
	client := &stuck{ResponseRecorder: httptest.NewRecorder(), reached: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		shop.ServeHTTP(client, get())
	}()
	<-client.reached
	served := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		shop.ServeHTTP(rec, get())
		served <- rec.Body.Len()
	}()
	select {
	case n := <-served:
		require.Equal(t, 50_000, n)
	case <-time.After(5 * time.Second):
		t.Error("the next request waits for the client that does not read")
	}
	close(client.release)
	<-done
}

// Large answers take a slot for transfers, and one address gets a few of them only.
func TestLargeAnswersHoldNoSlotOfTheShop(t *testing.T) {
	shop := inFlight(40, 0, nil, never, isOwn)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size := 10
		if r.URL.Path == "/large" {
			size = maxHeld + 1
		}
		_, _ = w.Write(make([]byte, size))
	}))
	get := func(path, from string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = from + ":1234"
		return r
	}
	var clients sync.WaitGroup
	release := make(chan struct{})
	refused := func(from string) int {
		n := 0
		for range maxTransfersPerAddress + 2 {
			client := &stuck{ResponseRecorder: httptest.NewRecorder(), reached: make(chan struct{}), release: release}
			clients.Go(func() { shop.ServeHTTP(client, get("/large", from)) })
			<-client.reached
			if client.Code == http.StatusTooManyRequests {
				n++
			}
		}
		return n
	}
	require.Equal(t, 2, refused("198.51.100.1"))
	saved := &stuck{ResponseRecorder: httptest.NewRecorder(), reached: make(chan struct{}), release: release}
	change := get("/large", "198.51.100.1")
	change.Method = http.MethodPost
	clients.Go(func() { shop.ServeHTTP(saved, change) })
	<-saved.reached
	require.Equal(t, http.StatusOK, saved.Code, "a change that was made is not refused afterwards")
	require.Equal(t, maxTransfersPerAddress, refused("198.51.100.2"), "all ten slots for transfers are taken")
	for range 39 {
		rec := httptest.NewRecorder()
		shop.ServeHTTP(rec, get("/small", "198.51.100.3"))
		require.Equal(t, 10, rec.Body.Len())
	}
	close(release)
	clients.Wait()
	rec := httptest.NewRecorder()
	shop.ServeHTTP(rec, get("/large", "198.51.100.1"))
	require.Equal(t, maxHeld+1, rec.Body.Len(), "every slot was given back")
}

// deadlines records what is written, and until when.
type deadlines struct {
	*httptest.ResponseRecorder
	writes []int
	until  []time.Duration
}

func (d *deadlines) Unwrap() http.ResponseWriter { return d.ResponseRecorder }

func (d *deadlines) SetWriteDeadline(at time.Time) error {
	d.until = append(d.until, time.Until(at).Round(time.Second))
	return nil
}

func (d *deadlines) Write(p []byte) (int, error) {
	d.writes = append(d.writes, len(p))
	return d.ResponseRecorder.Write(p)
}

func TestAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(w http.ResponseWriter)
		status  int
		body    string
		writes  []int
		until   []time.Duration
	}{
		"nothing":  {handler: func(http.ResponseWriter) {}, status: 200},
		"a status": {handler: func(w http.ResponseWriter) { w.WriteHeader(204); w.WriteHeader(500) }, status: 204},
		"small writes go together": {handler: func(w http.ResponseWriter) {
			w.WriteHeader(201)
			_, _ = w.Write([]byte("a"))
			_, _ = w.Write([]byte("b"))
		}, status: 201, body: "ab", writes: []int{2}, until: []time.Duration{10 * time.Second}},
		"a large one passes through": {handler: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte("a"))
			_, _ = w.Write(bytes.Repeat([]byte("b"), 1<<20))
		}, status: 200, body: "a" + string(bytes.Repeat([]byte("b"), 1<<20)), writes: []int{1, 1 << 20}, until: []time.Duration{10 * time.Second, 26 * time.Second}},
		"a stream": {handler: func(w http.ResponseWriter) {
			_ = httpserver.KeepOpen(w, time.Minute)
			_, _ = w.Write([]byte("a"))
			if err := http.NewResponseController(w).Flush(); err != nil {
				panic(err)
			}
			_, _ = w.Write([]byte("b"))
		}, status: 200, body: "ab", writes: []int{1, 1}, until: []time.Duration{time.Minute}},
	} {
		t.Run(name, func(t *testing.T) {
			out := &deadlines{ResponseRecorder: httptest.NewRecorder()}
			held := &heldAnswer{ResponseWriter: out, large: func() bool { return true }}
			tc.handler(held)
			require.NoError(t, held.send())
			require.Equal(t, tc.status, out.Code)
			require.Equal(t, tc.body, out.Body.String())
			require.Equal(t, tc.writes, out.writes)
			require.Equal(t, tc.until, out.until)
		})
	}
}

func TestOwnServersMayTakeEverySlotForTransfers(t *testing.T) {
	shop := inFlight(4*(maxTransfersPerAddress+4), 0, nil, never, isOwn)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, maxHeld+1))
	}))
	var clients sync.WaitGroup
	release := make(chan struct{})
	for range maxTransfersPerAddress + 4 {
		client := &stuck{ResponseRecorder: httptest.NewRecorder(), reached: make(chan struct{}), release: release}
		r := httptest.NewRequest(http.MethodGet, "/api/v1/vouchers", nil)
		r.RemoteAddr = "203.0.113.9:1"
		clients.Go(func() { shop.ServeHTTP(client, r) })
		<-client.reached
		require.Equal(t, http.StatusOK, client.Code)
	}
	close(release)
	clients.Wait()
}
