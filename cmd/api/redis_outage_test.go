package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

// Rows of the "Redis outage" table in docs/ops/RUNBOOK.md: the shop stays open
// and answers quickly while Redis is away, and recovers by itself.
func TestRedisOutage(t *testing.T) {
	mr := miniredis.RunT(t)
	t.Setenv("REDIS_URL", "redis://"+mr.Addr())
	c := newContract(t)
	item := c.seedCatalog("jacket")
	address := c.call(request{op: "POST /api/v1/users/me/addresses", as: c.customer, want: 201, body: addressBody()}).str("data.id")
	require.Equal(t, "ok", c.call(request{op: "GET /health/ready", want: 200}).str("redis"))

	mr.Close()
	start := time.Now()
	c.customer = c.signIn(c.customer)
	c.call(request{op: "GET /api/v1/products", want: 200})
	c.call(request{op: "GET /api/v1/products/{slug}", path: []string{item.slug}, want: 200})
	c.call(request{op: "GET /api/v1/categories", want: 200})
	key := map[string]string{"Idempotency-Key": "outage-" + c.run}
	c.call(request{op: "POST /api/v1/carts", header: key, want: 201, body: obj{"anonId": "outage-" + c.run}})
	order := c.order(item, address)
	c.call(request{op: "GET /api/v1/orders/{orderId}", path: []string{order}, as: c.customer, want: 200})
	c.call(request{op: "POST /api/v1/payments/intent", as: c.customer, want: 200, body: obj{"orderId": order, "channel": "snap"}})
	require.Equal(t, 1, int(c.db.Int(`SELECT count(*) FROM payments WHERE order_id = $1`, order)), "one payment without the lock")
	ready := c.call(request{op: "GET /health/ready", want: 200})
	require.Equal(t, "unavailable", ready.str("redis"))
	require.Less(t, time.Since(start), 10*time.Second, "requests do not wait for Redis one by one")

	// Provider callbacks are answered with 503, so the provider sends them again.
	paid := c.midtransCallback(order, "settlement")
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 503, body: paid})
	require.Equal(t, 0, int(c.db.Int(`SELECT count(*) FROM orders WHERE id = $1 AND status = 'PAID'`, order)))
	// What could not be queued stays in the outbox for the worker's relay.
	require.Positive(t, int(c.db.Int(`SELECT count(*) FROM domain_events WHERE tenant_id = $1 AND dispatched_at IS NULL`, c.tenant)))

	require.NoError(t, mr.Restart())
	require.Eventually(t, func() bool {
		return c.call(request{op: "GET /health/ready", want: http.StatusOK}).str("redis") == "ok"
	}, 10*time.Second, 100*time.Millisecond)
	c.call(request{op: "POST /api/v1/webhooks/payment/{provider}", path: []string{"midtrans"}, want: 204, body: paid})
	require.Equal(t, 1, int(c.db.Int(`SELECT count(*) FROM orders WHERE id = $1 AND status = 'PAID'`, order)))
}
