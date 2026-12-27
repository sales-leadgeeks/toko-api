// Package redisclient builds the Redis client of the API and the worker:
// bounded waits, error metrics and an optional circuit breaker. What each
// feature does without Redis is listed in docs/ops/RUNBOOK.md ("Redis outage").
package redisclient

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/resilience"
)

var (
	commandsTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "redis_client_commands_total",
		Help: "Redis commands sent by this process (a pipeline counts once)",
	})
	errorsTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "redis_client_errors_total",
		Help: "Redis commands that failed, including those refused by the open breaker",
	})
)

func init() {
	prometheus.MustRegister(commandsTotal, errorsTotal)
}

// Defaults for settings the REDIS_URL does not carry (dial_timeout,
// read_timeout, write_timeout and max_retries are valid query parameters).
// Redis is next to the application and every caller can do without it, so a
// short wait beats a complete one: a request makes several Redis calls.
const (
	dialTimeout = 2 * time.Second
	ioTimeout   = time.Second
)

// New returns a client for url without connecting. With a breaker, commands
// fail at once with resilience.ErrOpenCircuit while Redis is unreachable.
func New(url string, breaker *resilience.Breaker) (*redis.Client, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	if opts.DialTimeout == 0 {
		opts.DialTimeout = dialTimeout
	}
	if opts.ReadTimeout == 0 {
		opts.ReadTimeout = ioTimeout
	}
	if opts.WriteTimeout == 0 {
		opts.WriteTimeout = ioTimeout
	}
	if opts.MaxRetries == 0 {
		opts.MaxRetries = 1
	}
	opts.DialerRetries = 1
	// Only Redis Enterprise answers this handshake.
	opts.MaintNotificationsConfig = &maintnotifications.Config{Mode: maintnotifications.ModeDisabled}
	opts.ContextTimeoutEnabled = true
	client := redis.NewClient(opts)
	client.AddHook(hook{breaker: breaker})
	return client, nil
}

// NewBreaker returns the breaker the API puts in front of Redis. It opens after
// a few failures in a row and probes every few seconds, so an outage costs one
// request a short wait now and then instead of every request a long one.
func NewBreaker() *resilience.Breaker {
	return resilience.NewBreaker(3, 0.5, 3*time.Second).WithTarget("redis")
}

// LogTo sends the client library's own messages (failed dials, for example) to
// logger instead of stderr. It is process-wide: call it once, before New.
func LogTo(logger zerolog.Logger) { redis.SetLogger(libraryLog{logger}) }

type libraryLog struct{ logger zerolog.Logger }

func (l libraryLog) Printf(_ context.Context, format string, v ...any) {
	l.logger.Warn().Str("component", "go-redis").Msgf(format, v...)
}

type hook struct{ breaker *resilience.Breaker }

func (h hook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (h hook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := h.run(ctx, func(ctx context.Context) error { return next(ctx, cmd) })
		if errors.Is(err, resilience.ErrOpenCircuit) {
			cmd.SetErr(err)
		}
		return err
	}
}

func (h hook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := h.run(ctx, func(ctx context.Context) error { return next(ctx, cmds) })
		if errors.Is(err, resilience.ErrOpenCircuit) {
			for _, cmd := range cmds {
				cmd.SetErr(err)
			}
		}
		return err
	}
}

// sending marks the context of a command under way. The client opens its
// connections with commands of its own, which pass these hooks again: they are
// part of that command.
type sending struct{}

func (h hook) run(ctx context.Context, send func(context.Context) error) error {
	if ctx.Value(sending{}) != nil {
		return send(ctx)
	}
	commandsTotal.Inc()
	if h.breaker != nil && !h.breaker.Allow(ctx) {
		errorsTotal.Inc()
		return resilience.ErrOpenCircuit
	}
	err := send(context.WithValue(ctx, sending{}, true))
	answered, failed := classify(err)
	if failed {
		errorsTotal.Inc()
	}
	if h.breaker != nil {
		if !answered && errors.Is(ctx.Err(), context.Canceled) {
			h.breaker.Release()
		} else {
			h.breaker.Report(ctx, answered)
		}
	}
	return err
}

// classify tells whether Redis answered, and whether the command failed. A
// missing key is an answer; an error reply is an answer that failed.
func classify(err error) (answered, failed bool) {
	var reply redis.Error
	switch {
	case err == nil, errors.Is(err, redis.Nil), errors.Is(err, redis.TxFailedErr):
		return true, false
	case redis.HasErrorPrefix(err, "NOSCRIPT"):
		return true, false // the first use of a script; the client sends it in full next
	case errors.Is(err, context.Canceled):
		return false, false
	case errors.As(err, &reply):
		return true, true
	default:
		return false, true
	}
}
