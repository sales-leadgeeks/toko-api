package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/noah-isme/backend-toko/internal/app"
	"github.com/noah-isme/backend-toko/internal/catalog"
	"github.com/noah-isme/backend-toko/internal/config"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/events"
	"github.com/noah-isme/backend-toko/internal/health"
	"github.com/noah-isme/backend-toko/internal/httpserver"
	"github.com/noah-isme/backend-toko/internal/jobs"
	"github.com/noah-isme/backend-toko/internal/lock"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/push"
	"github.com/noah-isme/backend-toko/internal/queue"
)

// messageRetryBase is the first wait after a mail or push could not be sent. It doubles
// each time, so the default of 8 attempts bridges an outage of more than an hour, and a limit
// that counts per hour.
const messageRetryBase = 45 * time.Second

func main() {
	cfg, err := config.Load()
	if err != nil {
		panic(err)
	}

	logger := app.NewLogger("component", "worker")
	app.WarnIgnored(cfg.Ignored...)
	obs.MustRegisterDomainMetrics(app.MetricsNamespace(), nil)

	// Registered first so it runs last, after the pool and Redis are closed.
	exitCode := 0
	defer func() {
		if exitCode != 0 {
			os.Exit(exitCode)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(ctx, stop)

	pool, err := app.OpenDatabase(ctx, cfg, "toko-worker", cfg.WorkerDBMaxOpenConns, cfg.WorkerDBMaxIdleConns)
	if err != nil {
		logger.Fatal().Err(err).Msg("open database")
	}
	if len(os.Args) > 1 {
		if err := forgetAccount(ctx, pool, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			os.Exit(1)
		}
		fmt.Println("the account is deleted")
		return
	}
	queries := dbgen.New(pool)
	defer func() {
		if !httpserver.CloseWithin(5*time.Second, pool.Close) {
			logger.Warn().Msg("database connections still in use at exit")
		}
	}()
	obs.RegisterDBPool(app.MetricsNamespace(), pool)
	home, err := app.DefaultTenant(ctx, pool)
	if err != nil {
		logger.Fatal().Err(err).Msg("open the store")
	}

	redisClient, err := app.OpenRedis(ctx, cfg, logger, nil)
	if err != nil {
		logger.Fatal().Err(err).Msg("open redis")
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Error().Err(err).Msg("close redis")
		}
	}()

	delivery := app.NewDelivery(cfg, queries, redisClient, logger)
	deliveryWorker := notify.DeliveryWorker{
		Dispatcher: delivery.Webhooks,
		Locker:     lock.Locker{R: redisClient, RetryBackoff: cfg.LockRetryBackoff},
		LockTTL:    cfg.LockTTL,
	}

	dlqStore := queue.NewStore(pool)
	newQueueWorker := func(kind string, concurrency int, retryBase, doneMarkerTTL time.Duration, handle func(context.Context, []byte) error) queue.Worker {
		return queue.Worker{
			DoneMarkerTTL:     doneMarkerTTL,
			R:                 redisClient,
			Prefix:            cfg.QueueRedisPrefix,
			Kind:              kind,
			Concurrency:       concurrency,
			VisibilityTimeout: cfg.QueueVisibilityTimeout,
			RetryBase:         retryBase,
			RetryJitter:       cfg.QueueBackoffJitter,
			Store:             dlqStore,
			HeartbeatInterval: cfg.WorkerHeartbeatInterval,
			SoftDeadline:      cfg.WorkerJobSoftDeadline,
			ShutdownGrace:     cfg.WorkerShutdownGrace,
			Logger:            &logger,
			Handler: func(jobCtx context.Context, task queue.Task) error {
				return handle(jobCtx, task.Payload)
			},
		}
	}

	// Email: rendered from domain_events and sent here, never on the request path.
	emailWorker := delivery.EmailWorker(cfg, queries, home, logger)
	pushWorker := &push.Worker{Svc: delivery.Push, Events: queries, Orders: queries, Logger: &logger}

	// The outbox relay re-dispatches events through the same handlers the API
	// registers on its bus.
	relay := &events.OutboxRelay{
		Store:       queries,
		Bus:         delivery.Bus,
		Locker:      lock.Locker{R: redisClient, RetryBackoff: cfg.LockRetryBackoff},
		Interval:    cfg.OutboxRelayInterval,
		MinAge:      cfg.OutboxRelayMinAge,
		MaxAge:      cfg.OutboxRelayMaxAge,
		MaxAttempts: int32(cfg.OutboxRelayMaxAttempts),
		BatchSize:   100,
		Logger:      &logger,
	}

	components := map[string]func(context.Context) error{
		// Webhook deliveries are idempotent via webhook_deliveries status, so
		// their dedup key is dropped on ack. Email and push are not: keep the
		// marker for the relay window so a re-dispatch cannot send twice.
		"webhook-delivery": newQueueWorker(notify.WebhookDeliveryTask(), cfg.QueueConcurrencyWebhook, cfg.QueueBackoffBase, 0, deliveryWorker.Handle).Run,
		"email-delivery":   newQueueWorker(notify.EmailDeliveryTask(), cfg.QueueConcurrencyEmail, messageRetryBase, cfg.OutboxRelayMaxAge, emailWorker.Handle).Run,
		"push-delivery":    newQueueWorker(push.PushDeliveryTask(), cfg.QueueConcurrencyPush, messageRetryBase, cfg.OutboxRelayMaxAge, pushWorker.Handle).Run,
		"outbox-relay":     relay.Run,
	}

	// What runs, and how often, for the startup log line.
	schedule := zerolog.Dict().Str(events.OutboxRelayJobName, cfg.OutboxRelayInterval.String())
	if cfg.WorkerJobsEnabled {
		// Periodic jobs emit through the same bus as the outbox relay, so their
		// email/push/in-app notifications take the queue path too.
		runner, err := jobs.New(jobs.Deps{Cfg: cfg, Pool: pool, Queries: queries, Redis: redisClient, Logger: &logger, Events: delivery.Bus})
		if err != nil {
			logger.Fatal().Err(err).Msg("build periodic jobs")
		}
		for _, spec := range runner.Jobs {
			schedule = schedule.Str(spec.Job.Name(), spec.Interval.String())
		}
		components["periodic-jobs"] = func(ctx context.Context) error {
			// A failing job runner is logged but does not stop the delivery
			// consumers or the outbox relay.
			if err := runner.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error().Err(err).Msg("periodic jobs stopped")
			}
			return nil
		}
	} else {
		level := zerolog.InfoLevel
		if strings.EqualFold(strings.TrimSpace(cfg.AppEnv), "production") {
			level = zerolog.WarnLevel
		}
		logger.WithLevel(level).Strs("jobs_off", jobs.Names()).
			Msg("periodic jobs are off (WORKER_JOBS_ENABLED=false): unpaid orders keep their stock and shipments are not tracked")
	}

	if cfg.ProductSalesRefresh > 0 {
		popularity := catalog.PopularityRefresher{Pool: pool, Interval: cfg.ProductSalesRefresh, Logger: &logger}
		schedule = schedule.Str(catalog.PopularityJobName, cfg.ProductSalesRefresh.String())
		components["popularity-refresh"] = func(ctx context.Context) error {
			// Like the periodic jobs, a stopped refresher is logged without
			// taking the delivery consumers down with it.
			if err := popularity.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error().Err(err).Msg("popularity refresher stopped")
			}
			return nil
		}
	}

	defer serveMetrics(cfg.WorkerMetricsAddr, logger)()

	logger.Info().
		Strs("queues", []string{notify.WebhookDeliveryTask(), notify.EmailDeliveryTask(), push.PushDeliveryTask()}).
		Dict("jobs", schedule).
		Msg("worker starting")
	group, groupCtx := errgroup.WithContext(ctx)
	for name, run := range components {
		group.Go(func() error {
			logger.Info().Str("worker_component", name).Msg("component started")
			if err := run(groupCtx); err != nil && !errors.Is(err, context.Canceled) {
				return fmt.Errorf("%s: %w", name, err)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		logger.Error().Err(err).Msg("worker stopped with error")
		exitCode = 1
		return
	}
	logger.Info().Msg("worker shutdown complete")
}

// serveMetrics answers /metrics and /health/live on addr and returns the
// function that stops it. The worker's work does not depend on it: a port that
// is taken is logged, not fatal.
func serveMetrics(addr string, logger zerolog.Logger) func() {
	if addr == "" || strings.EqualFold(addr, "off") {
		logger.Info().Msg("metrics listener is off (WORKER_METRICS_ADDR=off)")
		return func() {}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Error().Err(err).Str("addr", addr).Msg("metrics listener not started; set WORKER_METRICS_ADDR to a free address")
		return func() {}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /health/live", health.Handler{}.Live)
	srv := httpserver.New(mux, httpserver.Timeouts{ReadHeader: 5 * time.Second, Read: 5 * time.Second, Write: 30 * time.Second, Idle: time.Minute})
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error().Err(err).Msg("metrics listener stopped")
		}
	}()
	logger.Info().Str("addr", ln.Addr().String()).Msg("metrics listener started")
	return func() { _ = srv.Close() }
}
