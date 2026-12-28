package shipping

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type countingClient struct {
	inner Client
	calls int
	last  RateReq
	err   error
	rates []Rate
}

func (c *countingClient) Rates(ctx context.Context, r RateReq) ([]Rate, error) {
	c.calls++
	c.last = r
	if c.err != nil {
		return nil, c.err
	}
	if c.rates != nil {
		return c.rates, nil
	}
	return c.inner.Rates(ctx, r)
}

func newCachedQuoter(t *testing.T) (*Quoter, *countingClient, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	// No retries, so the Redis-down test fails fast.
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { _ = rdb.Close() })
	client := &countingClient{inner: MockClient{}}
	return &Quoter{
		Client:            client,
		Origin:            "KOTA_KEDIRI",
		DefaultWeightGram: 1000,
		Couriers:          []string{"jne"},
		Cache:             rdb,
		CacheTTL:          15 * time.Minute,
	}, client, mr
}

// A client that hangs up again and again must not get calls that nobody counts.
func TestACallThatTheClientGaveUpCounts(t *testing.T) {
	q, client, _ := newCachedQuoter(t)
	client.err = &NoAnswerError{Err: context.Canceled}
	counted := 0
	ctx, cancel := context.WithCancel(WithAsker(context.Background(), func() (func(), error) {
		counted++
		return func() { counted-- }, nil
	}))
	if _, err := q.Rates(ctx, "tenant-a", "Jakarta", "jne", 0); err == nil || counted != 0 {
		t.Fatalf("no answer: err = %v, counted = %d, want 0", err, counted)
	}
	cancel()
	if _, err := q.Rates(ctx, "tenant-a", "Bandung", "jne", 0); err == nil || counted != 1 {
		t.Fatalf("given up: err = %v, counted = %d, want 1", err, counted)
	}
}

func TestQuoterCacheHitAvoidsSecondClientCall(t *testing.T) {
	q, client, _ := newCachedQuoter(t)
	ctx := context.Background()
	first, err := q.Rates(ctx, "tenant-a", "Jakarta", "jne", 0)
	if err != nil {
		t.Fatalf("first Rates: %v", err)
	}
	second, err := q.Rates(ctx, "tenant-a", "Jakarta", "jne", 0)
	if err != nil {
		t.Fatalf("second Rates: %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("client calls = %d, want 1", client.calls)
	}
	if len(first) != len(second) || first[0] != second[0] {
		t.Fatalf("cached rates differ: %+v vs %+v", first, second)
	}
	// A different tenant has its own entry.
	if _, err := q.Rates(ctx, "tenant-b", "Jakarta", "jne", 0); err != nil {
		t.Fatalf("tenant-b Rates: %v", err)
	}
	if client.calls != 2 {
		t.Fatalf("client calls after other tenant = %d, want 2", client.calls)
	}
}

func TestQuoterRedisErrorFallsThroughToClient(t *testing.T) {
	q, client, mr := newCachedQuoter(t)
	mr.Close() // every Redis command now fails
	rates, err := q.Rates(context.Background(), "tenant-a", "Jakarta", "jne", 0)
	if err != nil {
		t.Fatalf("Rates with Redis down: %v", err)
	}
	if client.calls != 1 || len(rates) != 2 {
		t.Fatalf("calls = %d, rates = %+v; want 1 live call and 2 rates", client.calls, rates)
	}
	if _, err := q.Rates(context.Background(), "tenant-a", "Jakarta", "jne", 0); err != nil {
		t.Fatalf("second Rates with Redis down: %v", err)
	}
	if client.calls != 2 {
		t.Fatalf("calls = %d, want 2 (no cache while Redis is down)", client.calls)
	}
}

func TestQuoterDestinationCaseAndSpacesShareOneEntry(t *testing.T) {
	q, client, _ := newCachedQuoter(t)
	ctx := context.Background()
	if _, err := q.Rates(ctx, "t", "Jakarta Selatan", "jne", 0); err != nil {
		t.Fatalf("Rates: %v", err)
	}
	if client.last.Destination != "Jakarta Selatan" {
		t.Fatalf("provider destination = %q, want trimmed original", client.last.Destination)
	}
	if _, err := q.Rates(ctx, "t", "  jakarta selatan ", "JNE", 0); err != nil {
		t.Fatalf("Rates: %v", err)
	}
	if client.calls != 1 {
		t.Fatalf("client calls = %d, want 1", client.calls)
	}
}

func TestQuoterSendsTrimmedDestinationAndServerWeight(t *testing.T) {
	client := &countingClient{inner: MockClient{}}
	q := &Quoter{Client: client, Origin: "ORIG", DefaultWeightGram: 1250, Couriers: []string{"jne"}}
	if _, err := q.Rates(context.Background(), "t", "  Bandung  ", "jne", 0); err != nil {
		t.Fatalf("Rates: %v", err)
	}
	want := RateReq{Origin: "ORIG", Destination: "Bandung", WeightGram: 1250, Courier: "jne"}
	if client.last != want {
		t.Fatalf("provider request = %+v, want %+v", client.last, want)
	}
}

func TestQuoterUnknownCourierAndServiceAreTyped(t *testing.T) {
	q := NewTestQuoter()
	ctx := context.Background()
	cases := []struct {
		name string
		call func() error
	}{
		{"rates unknown courier", func() error { _, err := q.Rates(ctx, "t", "Jakarta", "tiki", 0); return err }},
		{"rates empty courier", func() error { _, err := q.Rates(ctx, "t", "Jakarta", "", 0); return err }},
		{"resolve unknown courier", func() error { _, err := q.Resolve(ctx, "t", "Jakarta", "tiki-reg", 0); return err }},
		{"resolve unknown service", func() error { _, err := q.Resolve(ctx, "t", "Jakarta", "jne-oke", 0); return err }},
		{"resolve without courier prefix", func() error { _, err := q.Resolve(ctx, "t", "Jakarta", "jne", 0); return err }},
		{"resolve leading hyphen", func() error { _, err := q.Resolve(ctx, "t", "Jakarta", "-reg", 0); return err }},
		{"resolve trailing hyphen", func() error { _, err := q.Resolve(ctx, "t", "Jakarta", "jne-", 0); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var invalid *InvalidServiceError
			if !errors.As(err, &invalid) {
				t.Fatalf("err = %v, want *InvalidServiceError", err)
			}
		})
	}
}

func TestQuoterResolveJneRegFromMockClient(t *testing.T) {
	q := NewTestQuoter()
	for _, id := range []string{"jne-reg", "JNE-REG", " jne-Reg "} {
		rate, err := q.Resolve(context.Background(), "t", "Jakarta", id, 0)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", id, err)
		}
		if rate.Service != "REG" || rate.Price != 15000 || rate.Courier != "jne" || rate.ETD != "2-3" {
			t.Fatalf("Resolve(%q) = %+v, want jne REG 15000 2-3", id, rate)
		}
	}
}

func TestQuoterResolveNormalisesMultiWordService(t *testing.T) {
	client := &countingClient{rates: []Rate{{Service: "Same Day", Price: 40000, ETD: "0"}}}
	q := &Quoter{Client: client, Couriers: []string{"jne"}}
	rate, err := q.Resolve(context.Background(), "t", "Jakarta", "jne-same-day", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rate.Price != 40000 {
		t.Fatalf("rate = %+v", rate)
	}
}

func TestQuoterNeverReturnsNegativePrice(t *testing.T) {
	client := &countingClient{rates: []Rate{{Service: "REG", Price: -500, ETD: "1"}}}
	q := &Quoter{Client: client, Couriers: []string{"jne"}}
	rate, err := q.Resolve(context.Background(), "t", "Jakarta", "jne-reg", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rate.Price != 0 {
		t.Fatalf("price = %d, want 0", rate.Price)
	}
}

func TestQuoterProviderErrorIsNotTyped(t *testing.T) {
	client := &countingClient{err: errors.New("provider down")}
	q := &Quoter{Client: client, Couriers: []string{"jne"}}
	_, err := q.Resolve(context.Background(), "t", "Jakarta", "jne-reg", 0)
	if err == nil {
		t.Fatal("want error")
	}
	var invalid *InvalidServiceError
	if errors.As(err, &invalid) {
		t.Fatalf("provider error must not be an InvalidServiceError: %v", err)
	}
}

type refusingClient struct{ calls int }

func (c *refusingClient) Rates(context.Context, RateReq) ([]Rate, error) {
	c.calls++
	return nil, &RefusedError{Reason: "destination unknown"}
}

// The courier service counts calls.
func TestQuoterAsksOnceForARefusedDestination(t *testing.T) {
	mr := miniredis.RunT(t)
	client := &refusingClient{}
	q := &Quoter{Client: client, Couriers: []string{"jne"}, Cache: redis.NewClient(&redis.Options{Addr: mr.Addr()}), CacheTTL: time.Hour}
	for range 3 {
		_, err := q.Rates(context.Background(), "tenant-a", "Atlantis", "jne", 0)
		var refused *RefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want a refusal", err)
		}
	}
	if client.calls != 1 {
		t.Fatalf("the provider was asked %d times", client.calls)
	}
	mr.FastForward(refusedFor + time.Second)
	limited := errors.New("no more calls")
	if _, err := q.Rates(WithAsker(context.Background(), func() (func(), error) { return nil, limited }), "tenant-a", "Atlantis", "jne", 0); !errors.Is(err, limited) {
		t.Fatalf("err = %v, want the limit", err)
	}
	if client.calls != 1 {
		t.Fatalf("the provider was asked in spite of the limit")
	}
	counted := 0
	ctx := WithAsker(context.Background(), func() (func(), error) {
		counted++
		return func() { counted-- }, nil
	})
	_, _ = q.Rates(ctx, "tenant-a", "Atlantis", "jne", 0)
	q.Client = failingClient{}
	_, _ = q.Rates(ctx, "tenant-a", "Bandung", "jne", 0)
	if counted != 1 {
		t.Fatalf("%d calls counted, want the one that was answered", counted)
	}
}

type failingClient struct{}

func (failingClient) Rates(context.Context, RateReq) ([]Rate, error) {
	return nil, &NoAnswerError{Err: errors.New("connection refused")}
}

func TestQuoterMissingDestination(t *testing.T) {
	_, err := NewTestQuoter().Rates(context.Background(), "t", "   ", "jne", 0)
	if !errors.Is(err, ErrMissingDestination) {
		t.Fatalf("err = %v, want ErrMissingDestination", err)
	}
}

func TestParcelWeight(t *testing.T) {
	q := &Quoter{DefaultWeightGram: 800}
	for name, tc := range map[string]struct {
		lines []WeightLine
		want  int
	}{
		"empty cart":                         {nil, 800},
		"no weights is one default parcel":   {[]WeightLine{{Qty: 3}, {Qty: 2}}, 800},
		"weights add up by quantity":         {[]WeightLine{{Qty: 3, WeightGram: 250}, {Qty: 1, WeightGram: 1200}}, 1950},
		"units without a weight use default": {[]WeightLine{{Qty: 2, WeightGram: 100}, {Qty: 2}}, 1800},
		"bounded":                            {[]WeightLine{{Qty: 1 << 30, WeightGram: 100_000}, {Qty: 1 << 30, WeightGram: 100_000}}, maxParcelWeightGram},
	} {
		if got := q.ParcelWeight(tc.lines); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}
