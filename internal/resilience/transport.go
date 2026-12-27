package resilience

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// Transport is an http.RoundTripper that puts a circuit breaker and a deadline
// per attempt in front of Base. Clients that read error bodies (payment and
// shipping providers) use it through a plain *http.Client; HTTPClient is the
// variant that owns its retries and drops error bodies.
//
// A request is sent once unless RetrySafe says that sending it twice is
// harmless. Transport errors and 5xx answers count as failures of the
// provider. A request whose caller went away says nothing about the provider
// and is not counted.
type Transport struct {
	// Base sends the requests; nil uses http.DefaultTransport.
	Base    http.RoundTripper
	Breaker *Breaker
	// AttemptTimeout bounds one attempt including reading its body; 0 leaves
	// only the client's own Timeout.
	AttemptTimeout time.Duration
	// RetrySafe reports whether req may be sent again after an attempt whose
	// outcome is unknown. nil means never.
	RetrySafe func(req *http.Request) bool
	// MaxAttempts caps the attempts of a RetrySafe request; below 2 means one.
	MaxAttempts int
	BaseBackoff time.Duration
	Jitter      float64
}

// RoundTrip implements http.RoundTripper. While the breaker is open it returns
// ErrOpenCircuit without sending anything.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	attempts := 1
	if t.MaxAttempts > 1 && t.RetrySafe != nil && t.RetrySafe(req) && (req.Body == nil || req.GetBody != nil) {
		attempts = t.MaxAttempts
	}
	ctx := req.Context()
	for attempt := 1; ; attempt++ {
		if t.Breaker != nil && !t.Breaker.Allow(ctx) {
			closeBody(req)
			return nil, ErrOpenCircuit
		}
		resp, err := t.once(req, attempt)
		failed := err != nil || resp.StatusCode >= http.StatusInternalServerError
		if t.Breaker != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				t.Breaker.Release()
			} else {
				t.Breaker.Report(ctx, !failed)
			}
		}
		if !failed || attempt >= attempts || ctx.Err() != nil {
			return resp, err
		}
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}
		timer := time.NewTimer(Backoff(t.BaseBackoff, attempt, t.Jitter))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// once sends one attempt. A repeated attempt gets a fresh body from GetBody.
func (t *Transport) once(req *http.Request, attempt int) (*http.Response, error) {
	ctx, cancel := req.Context(), context.CancelFunc(func() {})
	if t.AttemptTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, t.AttemptTimeout)
	}
	out := req.Clone(ctx)
	if attempt > 1 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			cancel()
			return nil, err
		}
		out.Body = body
	}
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(out)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// cancelOnClose ends an attempt's context when its response body is closed.
// Ending it earlier would cut off a caller that is still reading.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// NewProviderClient returns an http.Client for one provider: connecting and
// the TLS handshake are bounded, timeout bounds the whole call including
// retries and reading the answer, and t adds the breaker. t.Base is replaced
// when it is nil. Redirects are not followed: provider endpoints are fixed, so
// a redirect is a misconfiguration and must not re-send a payment body.
func NewProviderClient(timeout time.Duration, t Transport) *http.Client {
	if t.Base == nil {
		t.Base = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ExpectContinueTimeout: time.Second,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       90 * time.Second,
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: &t,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
