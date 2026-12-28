// Package httpserver runs the HTTP server of the API: its timeouts and the
// order in which it shuts down.
package httpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog"
)

// Timeouts are the connection deadlines of the server. Zero means no limit.
type Timeouts struct {
	// ReadHeader bounds reading the request line and headers.
	ReadHeader time.Duration
	// Read bounds reading the whole request, body included.
	Read time.Duration
	// Write bounds handling the request and writing the answer. It must be
	// longer than the slowest handler; streams lift it with KeepOpen.
	Write time.Duration
	// Idle bounds how long a kept-alive connection waits for its next request.
	Idle time.Duration
}

// maxHeaderBytes caps the request line and headers. Several of them end up in the log.
const maxHeaderBytes = 16 << 10

// New returns a server for handler with the given timeouts.
func New(handler http.Handler, t Timeouts) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: t.ReadHeader,
		ReadTimeout:       t.Read,
		WriteTimeout:      t.Write,
		IdleTimeout:       t.Idle,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// Options control the shutdown of Serve.
type Options struct {
	// SetReady switches the readiness probe.
	SetReady func(bool)
	// Drain is how long the server keeps answering after readiness turned off,
	// so that a load balancer can stop sending requests first.
	Drain time.Duration
	// Grace bounds the wait for requests in flight and for Stop.
	Grace time.Duration
	// Stop ends background work, at the same time as the requests in flight.
	Stop []func(context.Context) error
	// Finish waits for work that requests have started, after the last request
	// and within the same grace period.
	Finish func(context.Context) error
	Logger zerolog.Logger
}

// Serve answers requests from ln until ctx is done, then shuts down:
//
//  1. readiness turns off while requests are still answered, for Drain;
//  2. Stopping is closed, which ends long-lived streams;
//  3. the listener closes, so new connections are refused;
//  4. requests in flight and the Stop functions, then Finish, share Grace;
//  5. whatever is left is cut off: its context is cancelled and its connection
//     closed.
//
// The caller closes Redis and the database afterwards. Serve returns an error
// only when the server stopped for another reason than ctx.
func Serve(ctx context.Context, srv *http.Server, ln net.Listener, o Options) error {
	stopping := make(chan struct{})
	base, cut := context.WithCancel(context.WithValue(context.Background(), stoppingKey{}, (<-chan struct{})(stopping)))
	defer cut()
	srv.BaseContext = func(net.Listener) context.Context { return base }

	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	setReady(o, true)
	o.Logger.Info().Str("addr", ln.Addr().String()).Msg("server started")
	select {
	case err := <-served:
		setReady(o, false)
		return err
	case <-ctx.Done():
	}

	setReady(o, false)
	o.Logger.Info().Dur("drain", o.Drain).Dur("grace", o.Grace).Msg("server shutting down")
	if o.Drain > 0 {
		select {
		case err := <-served:
			return err
		case <-time.After(o.Drain):
		}
	}
	close(stopping)
	graceCtx, cancel := context.WithTimeout(context.Background(), o.Grace)
	defer cancel()
	stopped := make(chan error, len(o.Stop))
	for _, stop := range o.Stop {
		go func() { stopped <- stop(graceCtx) }()
	}
	if err := srv.Shutdown(graceCtx); err != nil {
		o.Logger.Error().Err(err).Msg("requests still in flight after the grace period are cut off")
		cut()
		_ = srv.Close()
	}
	for range o.Stop {
		if err := <-stopped; err != nil {
			o.Logger.Warn().Err(err).Msg("background work did not finish within the grace period")
		}
	}
	if o.Finish != nil {
		if err := o.Finish(graceCtx); err != nil {
			o.Logger.Warn().Err(err).Msg("work started by requests did not finish within the grace period")
		}
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	o.Logger.Info().Msg("server stopped")
	return nil
}

func setReady(o Options, ready bool) {
	if o.SetReady != nil {
		o.SetReady(ready)
	}
}

type stoppingKey struct{}

// Stopping returns a channel that is closed when the server starts to shut
// down. A handler that keeps a stream open must return when it closes; the
// server otherwise waits the whole grace period for it. Outside Serve (tests)
// the channel is nil and never closes.
func Stopping(ctx context.Context) <-chan struct{} {
	ch, _ := ctx.Value(stoppingKey{}).(<-chan struct{})
	return ch
}

// KeepOpen gives the response d more time to write, from now on, in place of
// the server's write timeout. Streams call it before every write (including
// their keep-alive comments), so a client that stopped reading is still
// dropped after d. A writer without deadlines (httptest) is left alone.
func KeepOpen(w http.ResponseWriter, d time.Duration) error {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

// CloseWithin runs a close function that may wait for its users and reports
// whether it finished within d. pgxpool.Pool.Close, for example, waits for
// every connection to be returned.
func CloseWithin(d time.Duration, closeFn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeFn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
