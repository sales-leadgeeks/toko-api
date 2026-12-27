package resilience_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

func always(*http.Request) bool { return true }

func post(t *testing.T, client *http.Client, ctx context.Context, url string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("amount=1"))
	require.NoError(t, err)
	return client.Do(req)
}

// provider answers with the given status codes in turn, then repeats the last.
func provider(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		body, _ := io.ReadAll(r.Body)
		if string(body) != "amount=1" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(statuses[min(n, len(statuses))-1])
		_, _ = io.WriteString(w, "answer body")
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestTransportSendsOnceByDefault(t *testing.T) {
	srv, calls := provider(t, http.StatusBadGateway)
	client := resilience.NewProviderClient(time.Second, resilience.Transport{MaxAttempts: 3, BaseBackoff: time.Millisecond})

	resp, err := post(t, client, context.Background(), srv.URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	require.Equal(t, "answer body", string(body), "the caller still reads the provider's error")
	require.Equal(t, int32(1), calls.Load())
}

func TestTransportRepeatsRetrySafeRequests(t *testing.T) {
	srv, calls := provider(t, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusOK)
	client := resilience.NewProviderClient(time.Second, resilience.Transport{RetrySafe: always, MaxAttempts: 3, BaseBackoff: time.Millisecond})

	resp, err := post(t, client, context.Background(), srv.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "every attempt carries the full body")
	require.Equal(t, int32(3), calls.Load())
}

func TestTransportOpensAndRecovers(t *testing.T) {
	srv, calls := provider(t, 500, 500, 200)
	breaker := resilience.NewBreaker(2, 0.5, 50*time.Millisecond)
	client := resilience.NewProviderClient(time.Second, resilience.Transport{Breaker: breaker})
	call := func() (int, error) {
		resp, err := post(t, client, context.Background(), srv.URL)
		if err != nil {
			return 0, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	for range 2 {
		status, err := call()
		require.NoError(t, err)
		require.Equal(t, 500, status)
	}
	_, err := call()
	require.ErrorIs(t, err, resilience.ErrOpenCircuit)
	require.Equal(t, int32(2), calls.Load(), "an open breaker sends nothing")

	time.Sleep(60 * time.Millisecond)
	status, err := call()
	require.NoError(t, err)
	require.Equal(t, 200, status)
	_, err = call()
	require.NoError(t, err)
}

func TestTransportClientErrorsDoNotOpenTheBreaker(t *testing.T) {
	srv, calls := provider(t, http.StatusBadRequest)
	client := resilience.NewProviderClient(time.Second, resilience.Transport{Breaker: resilience.NewBreaker(1, 0.5, time.Minute)})
	for range 5 {
		resp, err := post(t, client, context.Background(), srv.URL)
		require.NoError(t, err)
		_ = resp.Body.Close()
	}
	require.Equal(t, int32(5), calls.Load())
}

func TestTransportTimeouts(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	t.Run("a slow provider is a failure", func(t *testing.T) {
		breaker := resilience.NewBreaker(1, 0.5, time.Minute)
		client := resilience.NewProviderClient(30*time.Millisecond, resilience.Transport{Breaker: breaker})
		_, err := post(t, client, context.Background(), srv.URL)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, breaker.Allow(context.Background()))
	})
	t.Run("the attempt deadline applies without a client timeout", func(t *testing.T) {
		client := resilience.NewProviderClient(0, resilience.Transport{AttemptTimeout: 30 * time.Millisecond})
		_, err := post(t, client, context.Background(), srv.URL)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("a caller that goes away is not a failure", func(t *testing.T) {
		breaker := resilience.NewBreaker(1, 0.5, time.Minute)
		client := resilience.NewProviderClient(time.Second, resilience.Transport{Breaker: breaker})
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		_, err := post(t, client, ctx, srv.URL)
		require.ErrorIs(t, err, context.Canceled)
		require.True(t, breaker.Allow(context.Background()))
	})
}

func TestProviderClientDoesNotFollowRedirects(t *testing.T) {
	target, calls := provider(t, 200)
	srv := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	t.Cleanup(srv.Close)
	resp, err := post(t, resilience.NewProviderClient(time.Second, resilience.Transport{}), context.Background(), srv.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	require.Zero(t, calls.Load())
}

func TestBreakerHalfOpenLetsOneProbeThrough(t *testing.T) {
	ctx := context.Background()
	breaker := resilience.NewBreaker(1, 0.5, 40*time.Millisecond)
	require.True(t, breaker.Allow(ctx))
	breaker.Report(ctx, false)
	time.Sleep(50 * time.Millisecond)

	require.True(t, breaker.Allow(ctx), "first probe")
	require.False(t, breaker.Allow(ctx), "the others wait for its result")
	breaker.Release()
	require.True(t, breaker.Allow(ctx), "a released probe makes room for the next")
	time.Sleep(50 * time.Millisecond)
	require.True(t, breaker.Allow(ctx), "a probe that never reports is given up")
	breaker.Report(ctx, true)
	require.True(t, breaker.Allow(ctx))
	require.True(t, breaker.Allow(ctx))
}

// The body of an answer stays readable after Do returned, also when it arrives
// later than the headers.
func TestHTTPClientBodyReadableAfterDo(t *testing.T) {
	large := strings.Repeat("x", 256<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(w, large)
	}))
	t.Cleanup(srv.Close)
	client := resilience.HTTPClient{Client: srv.Client(), Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(context.Background(), req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Len(t, body, len(large))
}

func TestHTTPClientCancelledCallerIsNotAFailure(t *testing.T) {
	breaker := resilience.NewBreaker(1, 0.5, time.Minute)
	client := resilience.HTTPClient{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}, Breaker: breaker}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	req, err := http.NewRequest(http.MethodGet, "https://example.test", nil)
	require.NoError(t, err)
	_, err = client.Do(ctx, req)
	require.True(t, errors.Is(err, context.Canceled), "got %v", err)
	require.True(t, breaker.Allow(context.Background()))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
