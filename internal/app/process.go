// Package app puts the programs together: what the API and the worker share
// (process.go, delivery.go), and the HTTP API with its services, limits and routes.
package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/extra/redisotel/v9"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/noah-isme/backend-toko/internal/config"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/redisclient"
	"github.com/noah-isme/backend-toko/internal/resilience"
)

// NewLogger is the logger of a process, set up by OBS_LOG_FORMAT and OBS_LOG_LEVEL.
// Every line has the field key. Code without a logger of its own, such as a
// background job, uses it too.
func NewLogger(key, value string) zerolog.Logger {
	logger := obs.NewLogger(env("OBS_LOG_FORMAT", "json"), env("OBS_LOG_LEVEL", "info")).With().Str(key, value).Logger()
	zerolog.DefaultContextLogger = &logger
	return logger
}

// MetricsNamespace is the first word of every metric's name.
func MetricsNamespace() string { return env("OBS_METRICS_NAMESPACE", "toko") }

// MetricsEnabled reports whether the API serves /metrics.
func MetricsEnabled() bool { return envBool("OBS_ENABLE_PROMETHEUS", true) }

// StartTracing sends traces unless OBS_ENABLE_TRACING is off. The returned function
// sends what is left.
func StartTracing(appEnv string, logger zerolog.Logger) (enabled bool, stop func()) {
	nothing := func() {}
	if !envBool("OBS_ENABLE_TRACING", true) {
		return false, nothing
	}
	shutdown, err := obs.InitTracer(context.Background(), obs.TracingConfig{
		ServiceName:   "toko-api",
		Endpoint:      env("OBS_OTLP_ENDPOINT", ""),
		Exporter:      env("OBS_TRACING_EXPORTER", "otlp"),
		SamplingRatio: envFloat("OBS_TRACING_SAMPLING_RATIO", 1.0),
		Environment:   appEnv,
	})
	if err != nil {
		logger.Error().Err(err).Msg("initialise tracing")
		return false, nothing
	}
	return true, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdown(ctx); err != nil {
			logger.Error().Err(err).Msg("shutdown tracer")
		}
	}
}

// OpenDatabase connects to the database under the name of the program. maxOpen and
// maxIdle limit its pool; 0 keeps the default.
func OpenDatabase(ctx context.Context, cfg *config.Config, name string, maxOpen, maxIdle int) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database config: %w", err)
	}
	pc.ConnConfig.Tracer = obs.PGXTracer{}
	if pc.ConnConfig.RuntimeParams == nil {
		pc.ConnConfig.RuntimeParams = map[string]string{}
	}
	pc.ConnConfig.RuntimeParams["application_name"] = name
	if cfg.DBStatementCacheCapacity >= 0 {
		pc.ConnConfig.StatementCacheCapacity = cfg.DBStatementCacheCapacity
	}
	if maxOpen > 0 {
		pc.MaxConns = int32(maxOpen)
		maxIdle = min(maxIdle, maxOpen)
	}
	if maxIdle > 0 {
		pc.MinConns = int32(maxIdle)
		pc.MinIdleConns = int32(maxIdle)
	}
	if cfg.DBConnMaxLifetime > 0 {
		pc.MaxConnLifetime = cfg.DBConnMaxLifetime
		pc.MaxConnIdleTime = max(cfg.DBConnMaxLifetime/2, 1)
	}
	if pc.HealthCheckPeriod <= 0 {
		pc.HealthCheckPeriod = time.Minute
	}
	// Statements are prepared once per connection. After five uses Postgres may keep one
	// plan for all values, which knows nothing about the store: the product list then took
	// ten times as long. A pooler that refuses the setting is no reason to refuse work.
	pc.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, _ = conn.Exec(ctx, "SET plan_cache_mode = force_custom_plan")
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// OpenRedis connects to Redis. It must answer at the start, so that a wrong REDIS_URL
// fails the deploy; losing it later does not stop the API (docs/ops/RUNBOOK.md "Redis
// outage"). The breaker is optional.
func OpenRedis(ctx context.Context, cfg *config.Config, logger zerolog.Logger, breaker *resilience.Breaker) (*redis.Client, error) {
	redisclient.LogTo(logger)
	client, err := redisclient.New(cfg.RedisURL, breaker)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	if err := redisotel.InstrumentTracing(client); err != nil {
		logger.Error().Err(err).Msg("instrument redis tracing")
	}
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return client, nil
}

// development reports whether the process runs on a developer's machine.
func development(cfg *config.Config) bool {
	return strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "development")
}
