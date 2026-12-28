package payment

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

// recordingGateway answers every request with status and body and counts the
// requests per method and path.
func recordingGateway(t *testing.T, status int, body string) (string, func(string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		seen[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func(op string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[op]
	}
}

func newTestClient(minRequests int) *http.Client {
	return NewHTTPClient(resilience.NewBreaker(minRequests, 0.5, time.Minute))
}

// After an unknown outcome money-moving calls are sent once, lookups twice.
func TestProviderCallsRepeatedOnlyWhenHarmless(t *testing.T) {
	url, count := recordingGateway(t, http.StatusBadGateway, `{"error_code":"SERVER_ERROR"}`)
	ctx := context.Background()
	intent := IntentRequest{OrderID: "order-1", Amount: 10000}
	refund := RefundRequest{OrderID: "order-1", PaymentRef: "inv-1", RefundKey: "k1", Amount: 10000}
	midtrans := Midtrans{ServerKey: "key", BaseURL: url, HTTPClient: newTestClient(100)}
	xendit := Xendit{SecretKey: "key", BaseURL: url, HTTPClient: newTestClient(100)}

	for _, tc := range []struct {
		name string
		op   string
		want int
		call func() error
	}{
		{"midtrans intent", "POST /snap/v1/transactions", 1, func() error { _, err := midtrans.CreateIntent(ctx, intent); return err }},
		{"xendit invoice", "POST /v2/invoices", 1, func() error { _, err := xendit.CreateIntent(ctx, intent); return err }},
		{"midtrans refund", "POST /v2/order-1/refund", 1, func() error { _, err := midtrans.Refund(ctx, refund); return err }},
		{"xendit refund", "POST /refunds", 1, func() error { _, err := xendit.Refund(ctx, refund); return err }},
		{"midtrans lookup", "GET /v2/order-1/status", 2, func() error { _, _, err := midtrans.LookupRefund(ctx, refund); return err }},
		{"xendit lookup", "GET /refunds", 2, func() error { _, _, err := xendit.LookupRefund(ctx, refund); return err }},
	} {
		err := tc.call()
		if err == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
		if IsDefiniteRefundFailure(err) {
			t.Errorf("%s: a 502 must stay an unknown outcome, got %v", tc.name, err)
		}
		if got := count(tc.op); got != tc.want {
			t.Errorf("%s: %d requests, want %d", tc.name, got, tc.want)
		}
	}
}

// A refund refused by the open breaker keeps its key: whether an earlier
// attempt was applied is still unknown.
func TestOpenBreakerKeepsRefundOutcomeUnknown(t *testing.T) {
	url, count := recordingGateway(t, http.StatusServiceUnavailable, "down")
	refund := RefundRequest{OrderID: "order-1", PaymentRef: "inv-1", RefundKey: "k1", Amount: 10000}
	for name, provider := range map[string]RefundProvider{
		"POST /v2/order-1/refund": Midtrans{ServerKey: "key", BaseURL: url, HTTPClient: newTestClient(1)},
		"POST /refunds":           Xendit{SecretKey: "key", BaseURL: url, HTTPClient: newTestClient(1)},
	} {
		if _, err := provider.Refund(context.Background(), refund); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		_, err := provider.Refund(context.Background(), refund)
		if !errors.Is(err, resilience.ErrOpenCircuit) {
			t.Fatalf("%s: got %v, want an open breaker", name, err)
		}
		if IsDefiniteRefundFailure(err) {
			t.Fatalf("%s: an open breaker is not a rejection", name)
		}
		if got := count(name); got != 1 {
			t.Fatalf("%s: %d requests, want 1", name, got)
		}
	}
}

// Rejections by the provider (4xx) never open the breaker, and their text
// still reaches the caller.
func TestProviderRejectionsKeepTheBreakerClosed(t *testing.T) {
	url, count := recordingGateway(t, http.StatusBadRequest, `{"error_code":"DATA_NOT_FOUND","message":"no such invoice"}`)
	xendit := Xendit{SecretKey: "key", BaseURL: url, HTTPClient: newTestClient(1)}
	for range 3 {
		_, err := xendit.Refund(context.Background(), RefundRequest{PaymentRef: "inv-1", RefundKey: "k", Amount: 1})
		if RefundErrorCode(err) != "DATA_NOT_FOUND" || !IsDefiniteRefundFailure(err) {
			t.Fatalf("got %v", err)
		}
	}
	if got := count("POST /refunds"); got != 3 {
		t.Fatalf("%d requests, want 3", got)
	}
}
