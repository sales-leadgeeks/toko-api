package shipping

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

func TestRateClientRepeatsAQuoteThenFailsFast(t *testing.T) {
	const quote = `{"rajaongkir":{"status":{"code":200},"results":[{"costs":[{"service":"REG","cost":[{"value":15000,"etd":"2-3"}]}]}]}}`
	var calls atomic.Int32
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("destination") != "501" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 1 || down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, quote)
	}))
	t.Cleanup(srv.Close)
	client := RajaOngkirClient{APIKey: "key", BaseURL: srv.URL, HTTPClient: NewRateHTTPClient(resilience.NewBreaker(4, 0.7, time.Minute))}
	req := RateReq{Origin: "1", Destination: "501", WeightGram: 1000, Courier: "jne"}

	rates, err := client.Rates(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, int64(15000), rates[0].Price)
	require.Equal(t, int32(2), calls.Load())

	down.Store(true)
	for range 2 {
		_, err = client.Rates(context.Background(), req)
		require.Error(t, err)
	}
	before := calls.Load()
	_, err = client.Rates(context.Background(), req)
	require.ErrorIs(t, err, resilience.ErrOpenCircuit)
	require.Equal(t, before, calls.Load(), "no request while the breaker is open")
}
