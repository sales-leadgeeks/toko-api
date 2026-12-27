package notify

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

// A receiver that is down must not stop the deliveries to the others.
func TestEachEndpointHasItsBreaker(t *testing.T) {
	d := &Dispatcher{HTTP: &resilience.HTTPClient{}, NewBreaker: func() *resilience.Breaker { return resilience.NewBreaker(1, 0.5, time.Minute) }}
	first, second := pgtype.UUID{Bytes: uuid.New(), Valid: true}, pgtype.UUID{Bytes: uuid.New(), Valid: true}
	down := d.clientFor(first).Breaker
	for range 3 {
		if down.Allow(t.Context()) {
			down.Report(t.Context(), false)
		}
	}
	require.False(t, d.clientFor(first).Breaker.Allow(t.Context()))
	require.True(t, d.clientFor(second).Breaker.Allow(t.Context()))
}
