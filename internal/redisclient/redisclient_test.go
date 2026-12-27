package redisclient

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

func newClient(t *testing.T, addr string, breaker *resilience.Breaker) *redis.Client {
	t.Helper()
	client, err := New("redis://"+addr, breaker)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestOutageFailsFastAndRecovers(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	breaker := resilience.NewBreaker(3, 0.5, 100*time.Millisecond)
	client := newClient(t, mr.Addr(), breaker)
	require.NoError(t, client.Set(ctx, "k", "v", 0).Err())

	mr.Close()
	start := time.Now()
	for range 10 {
		require.Error(t, client.Get(ctx, "k").Err())
	}
	_, err := client.Pipelined(ctx, func(p redis.Pipeliner) error { p.Get(ctx, "k"); return nil })
	require.ErrorIs(t, err, resilience.ErrOpenCircuit)
	cmd := client.Get(ctx, "k")
	require.ErrorIs(t, cmd.Err(), resilience.ErrOpenCircuit)
	require.Less(t, time.Since(start), 2*time.Second)

	require.NoError(t, mr.Restart())
	require.Eventually(t, func() bool { return client.Get(ctx, "k").Val() == "v" }, 2*time.Second, 20*time.Millisecond)
}

// A Redis that accepts connections but never answers costs a bounded wait.
func TestSilentRedisIsBounded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	client := newClient(t, ln.Addr().String(), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.Error(t, client.Ping(ctx).Err())
	require.Less(t, time.Since(start), time.Second, "the caller's deadline applies")
}

func TestOnlyMissingAnswersOpenTheBreaker(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	client := newClient(t, mr.Addr(), resilience.NewBreaker(1, 0.5, time.Minute))
	errorsBefore, commandsBefore := testutil.ToFloat64(errorsTotal), testutil.ToFloat64(commandsTotal)

	require.ErrorIs(t, client.Get(ctx, "missing").Err(), redis.Nil)
	require.NoError(t, client.Set(ctx, "text", "v", 0).Err())
	require.Equal(t, 0.0, testutil.ToFloat64(errorsTotal)-errorsBefore)
	require.Error(t, client.ZCard(ctx, "text").Err(), "wrong type: Redis answered")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, client.Get(cancelled, "text").Err(), context.Canceled)
	require.NoError(t, client.Get(ctx, "text").Err())
	require.Equal(t, int64(3), redis.NewScript("return 3").Run(ctx, client, nil).Val().(int64), "a script the server has not seen is not a failure")
	require.Equal(t, 1.0, testutil.ToFloat64(errorsTotal)-errorsBefore)
	require.Equal(t, 7.0, testutil.ToFloat64(commandsTotal)-commandsBefore)
}

func TestURLSettingsWin(t *testing.T) {
	client := newClient(t, "localhost:1/3?read_timeout=7s&max_retries=4", nil)
	opts := client.Options()
	require.Equal(t, 7*time.Second, opts.ReadTimeout)
	require.Equal(t, 4, opts.MaxRetries)
	require.Equal(t, dialTimeout, opts.DialTimeout)
	require.Equal(t, 3, opts.DB)
	_, err := New("http://nope", nil)
	require.Error(t, err)
}
