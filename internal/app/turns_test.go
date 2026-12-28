package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
)

func from(address, path string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = address + ":4711"
	return r
}

// All requests that an address may send in a minute, at the same moment.
func TestOneAddressTakesTurns(t *testing.T) {
	const most = 4
	release := make(chan struct{})
	var running, highest atomic.Int32
	served := prometheus.NewGauge(prometheus.GaugeOpts{Name: "served"})
	shop := inFlight(400, most, served, never, isOwn)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			if now := running.Add(1); now > highest.Load() {
				highest.Store(now)
			}
			defer running.Add(-1)
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	send := func(r *http.Request) int {
		rec := httptest.NewRecorder()
		shop.ServeHTTP(rec, r)
		return rec.Code
	}
	codes := make(chan int, 50)
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() { codes <- send(from("198.51.100.1", "/slow")) })
	}
	require.Eventually(t, func() bool { return running.Load() == most }, 5*time.Second, time.Millisecond)
	require.EqualValues(t, most, testutil.ToFloat64(served), "those that wait do not count")
	require.Equal(t, http.StatusNoContent, send(from("198.51.100.2", "/products")), "somebody else")
	require.Equal(t, http.StatusNoContent, send(from("198.51.100.1", "/orders/1/events")), "a stream")
	require.Equal(t, http.StatusNoContent, send(from("198.51.100.1", "/api/v1/webhooks/payment/midtrans")), "a callback")
	close(release)
	all.Wait()
	close(codes)
	for code := range codes {
		require.Equal(t, http.StatusNoContent, code, "the others wait")
	}
	require.EqualValues(t, most, highest.Load())
	require.Zero(t, testutil.ToFloat64(served))
}

// A courier service that does not answer must not keep the others of the address waiting.
func TestWaitingForAnotherServiceTakesNoTurn(t *testing.T) {
	release := make(chan struct{})
	var waiting atomic.Int32
	shop := inFlight(400, 1, nil, never, isOwn)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/quote" {
			common.LeaveTurn(r.Context())
			waiting.Add(1)
			<-release
		}
	}))
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() { shop.ServeHTTP(httptest.NewRecorder(), from("198.51.100.1", "/quote")) })
	}
	require.Eventually(t, func() bool { return waiting.Load() == 3 }, 5*time.Second, time.Millisecond)
	shop.ServeHTTP(httptest.NewRecorder(), from("198.51.100.1", "/products"))
	close(release)
	all.Wait()
}

func TestTheLineOfAnAddress(t *testing.T) {
	const me = "198.51.100.1"
	all := turns{most: 2, lines: map[string]*line{}}
	people := func() int {
		all.mu.Lock()
		defer all.mu.Unlock()
		if all.lines[me] == nil {
			return 0
		}
		return all.lines[me].people
	}
	var leaving []func()
	for range 2 {
		leave, ok := all.take(t.Context(), me)
		require.True(t, ok)
		leaving = append(leaving, leave)
	}
	ctx, giveUp := context.WithCancel(t.Context())
	var waiting sync.WaitGroup
	for range maxWaiting {
		waiting.Go(func() {
			_, ok := all.take(ctx, me)
			assert.False(t, ok)
		})
	}
	require.Eventually(t, func() bool { return people() == 2+maxWaiting }, 5*time.Second, time.Millisecond)
	_, ok := all.take(t.Context(), me)
	require.False(t, ok, "the line is full")

	giveUp()
	waiting.Wait()
	require.Equal(t, 2, people())
	leaving[0]()
	leaving[0]() // leaves once
	leave, ok := all.take(t.Context(), me)
	require.True(t, ok)
	leave()
	leaving[1]()
	require.Empty(t, all.lines, "nothing stays behind")
}

func TestTheServerOfTheStorefrontTakesNoTurns(t *testing.T) {
	var running atomic.Int32
	release := make(chan struct{})
	shop := inFlight(400, 1, nil, never, isOwn)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		running.Add(1)
		<-release
	}))
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() { shop.ServeHTTP(httptest.NewRecorder(), from("203.0.113.9", "/products")) })
	}
	require.Eventually(t, func() bool { return running.Load() == 20 }, 5*time.Second, time.Millisecond)
	close(release)
	all.Wait()
}
