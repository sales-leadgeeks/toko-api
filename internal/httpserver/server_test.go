package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/httpserver"
)

type running struct {
	addr  string
	stop  context.CancelFunc
	done  chan error
	ready atomic.Bool
}

func serve(t *testing.T, h http.Handler, timeouts httpserver.Timeouts, o httpserver.Options) *running {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{addr: ln.Addr().String(), stop: cancel, done: make(chan error, 1)}
	o.SetReady = r.ready.Store
	o.Logger = zerolog.Nop()
	go func() { r.done <- httpserver.Serve(ctx, httpserver.New(h, timeouts), ln, o) }()
	t.Cleanup(cancel)
	require.Eventually(t, r.ready.Load, time.Second, time.Millisecond)
	return r
}

func (r *running) get(path string) (string, error) {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + r.addr + path)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

func TestShutdownOrder(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var answered, finished atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		answered.Store(true)
		_, _ = io.WriteString(w, "finished")
	})
	mux.HandleFunc("/fast", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	background := make(chan struct{})
	r := serve(t, mux, httpserver.Timeouts{}, httpserver.Options{
		Drain: 200 * time.Millisecond, Grace: 5 * time.Second,
		Stop:   []func(context.Context) error{func(context.Context) error { close(background); return nil }},
		Finish: func(ctx context.Context) error { finished.Store(answered.Load() && ctx.Err() == nil); return nil },
	})
	slow := make(chan string, 1)
	go func() {
		body, err := r.get("/slow")
		slow <- fmt.Sprint(body, err)
	}()
	<-entered
	r.stop()

	require.Eventually(t, func() bool { return !r.ready.Load() }, time.Second, time.Millisecond)
	body, err := r.get("/fast")
	require.NoError(t, err, "requests are answered after readiness turned off")
	require.Equal(t, "ok", body)

	require.Eventually(t, func() bool { _, err := r.get("/fast"); return err != nil }, 2*time.Second, 10*time.Millisecond,
		"new connections are refused after the drain")
	<-background
	select {
	case err := <-r.done:
		t.Fatalf("Serve returned %v with a request in flight", err)
	default:
	}
	close(release)
	require.Equal(t, "finished<nil>", <-slow)
	require.NoError(t, <-r.done)
	require.True(t, finished.Load(), "work of the last request is waited for after it")
}

func TestShutdownIsBounded(t *testing.T) {
	entered, ended := make(chan struct{}), make(chan error, 1)
	r := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(entered)
		<-req.Context().Done()
		ended <- req.Context().Err()
	}), httpserver.Timeouts{}, httpserver.Options{
		Grace: 100 * time.Millisecond,
		Stop:  []func(context.Context) error{func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
	})
	go func() { _, _ = r.get("/") }()
	<-entered
	start := time.Now()
	r.stop()
	require.NoError(t, <-r.done)
	require.Less(t, time.Since(start), 2*time.Second)
	require.ErrorIs(t, <-ended, context.Canceled, "a request past the grace period is cancelled")
}

func TestServeReportsAFailedServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, ln.Close())
	err = httpserver.Serve(context.Background(), httpserver.New(http.NotFoundHandler(), httpserver.Timeouts{}), ln, httpserver.Options{Logger: zerolog.Nop()})
	require.Error(t, err)
	require.False(t, errors.Is(err, http.ErrServerClosed))
}

// closedWithin reports whether the server ends conn within d.
func closedWithin(t *testing.T, conn net.Conn, d time.Duration) bool {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(d)))
	_, err := io.Copy(io.Discard, conn)
	var netErr net.Error
	return !errors.As(err, &netErr) || !netErr.Timeout()
}

func TestSlowClientsAreDropped(t *testing.T) {
	r := serve(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			w.WriteHeader(http.StatusRequestTimeout)
		}
	}), httpserver.Timeouts{ReadHeader: 50 * time.Millisecond, Read: 100 * time.Millisecond, Idle: 50 * time.Millisecond}, httpserver.Options{})
	for name, sent := range map[string]string{
		"headers never end": "GET / HTTP/1.1\r\nHost: x\r\n",
		"body never ends":   "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nabc",
		"idle keep-alive":   "GET / HTTP/1.1\r\nHost: x\r\n\r\n",
	} {
		conn, err := net.Dial("tcp", r.addr)
		require.NoError(t, err)
		_, err = io.WriteString(conn, sent)
		require.NoError(t, err)
		require.True(t, closedWithin(t, conn, 3*time.Second), name)
		_ = conn.Close()
	}
	resp, err := http.Get("http://" + r.addr + "/?q=" + strings.Repeat("x", 80<<10))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusRequestHeaderFieldsTooLarge, resp.StatusCode)
}

func TestKeepOpenOutlivesTheWriteTimeout(t *testing.T) {
	const events = 8
	stream := func(extend bool) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			for i := range events {
				if extend {
					if err := httpserver.KeepOpen(w, time.Second); err != nil {
						t.Errorf("keep open: %v", err)
					}
				}
				_, _ = fmt.Fprintf(w, "data: %d\n\n", i)
				_ = http.NewResponseController(w).Flush()
				select {
				case <-httpserver.Stopping(req.Context()):
					return
				case <-time.After(30 * time.Millisecond):
				}
			}
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/stream", stream(true))
	mux.Handle("/plain", stream(false))
	r := serve(t, mux, httpserver.Timeouts{Read: 50 * time.Millisecond, Write: 100 * time.Millisecond}, httpserver.Options{})
	body, err := r.get("/stream")
	require.NoError(t, err)
	require.Equal(t, events, strings.Count(body, "data:"))
	_, err = r.get("/plain")
	require.Error(t, err, "without KeepOpen the write timeout ends the response")
}

func TestStoppingEndsStreams(t *testing.T) {
	entered := make(chan struct{})
	r := serve(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, "data: hello\n\n")
		_ = http.NewResponseController(w).Flush()
		close(entered)
		<-httpserver.Stopping(req.Context())
		_, _ = io.WriteString(w, "event: bye\n\n")
	}), httpserver.Timeouts{}, httpserver.Options{Grace: 30 * time.Second})
	body := make(chan string, 1)
	go func() {
		b, err := r.get("/")
		body <- fmt.Sprint(b, err)
	}()
	<-entered
	start := time.Now()
	r.stop()
	require.NoError(t, <-r.done)
	require.Less(t, time.Since(start), 5*time.Second, "a stream does not use up the grace period")
	require.Equal(t, "data: hello\n\nevent: bye\n\n<nil>", <-body)
	require.Nil(t, httpserver.Stopping(context.Background()))
}

func TestCloseWithin(t *testing.T) {
	require.True(t, httpserver.CloseWithin(time.Second, func() {}))
	block := make(chan struct{})
	defer close(block)
	require.False(t, httpserver.CloseWithin(10*time.Millisecond, func() { <-block }))
}
