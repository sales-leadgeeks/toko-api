// Command api serves the HTTP API. internal/app wires it.
package main

import (
	"context"
	"net"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/extra/redisotel/v9"

	"github.com/noah-isme/backend-toko/internal/app"
	"github.com/noah-isme/backend-toko/internal/config"
	"github.com/noah-isme/backend-toko/internal/health"
	"github.com/noah-isme/backend-toko/internal/httpserver"
	"github.com/noah-isme/backend-toko/internal/notify"
	"github.com/noah-isme/backend-toko/internal/obs"
	"github.com/noah-isme/backend-toko/internal/redisclient"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		panic(err)
	}
	if err := cfg.ValidateAPI(); err != nil {
		panic(err)
	}
	logger := app.NewLogger("env", cfg.AppEnv)
	app.WarnIgnored(cfg.Ignored...)
	if cfg.AppEnv == "development" && cfg.ShippingProvider == "rajaongkir-mock" {
		logger.Warn().Msg("shipping provider is using deterministic mock rates in development")
	}
	if cfg.ShippingWebhookSecret == "" {
		// Logged in development too: APP_ENV defaults to development, so a
		// deploy that forgets APP_ENV would otherwise accept unauthenticated
		// courier calls silently.
		logger.Warn().Msg("SHIPPING_WEBHOOK_SECRET is not set: courier webhooks are rejected outside development")
	}

	metrics := app.MetricsEnabled()
	obs.MustRegisterDomainMetrics(app.MetricsNamespace(), nil)
	tracing, stopTracing := app.StartTracing(cfg.AppEnv, logger)
	defer stopTracing()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := app.OpenDatabase(ctx, cfg, "toko-api", cfg.DBMaxOpenConns, cfg.DBMaxIdleConns)
	if err != nil {
		logger.Fatal().Err(err).Msg("open database")
	}
	defer func() {
		if !httpserver.CloseWithin(5*time.Second, pool.Close) {
			logger.Warn().Msg("database connections still in use at exit")
		}
	}()
	redisClient, err := app.OpenRedis(ctx, cfg, logger, redisclient.NewBreaker().WithLogger(logger))
	if err != nil {
		logger.Fatal().Err(err).Msg("open redis")
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Error().Err(err).Msg("close redis")
		}
	}()
	if metrics {
		obs.RegisterDBPool(app.MetricsNamespace(), pool)
		if err := redisotel.InstrumentMetrics(redisClient); err != nil {
			logger.Error().Err(err).Msg("instrument redis metrics")
		}
	}

	api, err := app.New(ctx, app.Deps{
		Config:         cfg,
		Logger:         logger,
		Pool:           pool,
		Redis:          redisClient,
		Mailer:         notify.NewMailer(cfg, logger),
		MetricsEnabled: metrics,
		TracingEnabled: tracing,
	})
	if err != nil {
		logger.Fatal().Err(err).Msg("build api")
	}

	ln, err := net.Listen("tcp", cfg.HTTPAddr())
	if err != nil {
		logger.Fatal().Err(err).Msg("listen")
	}
	srv := httpserver.New(api.Router, httpserver.Timeouts{
		ReadHeader: cfg.HTTPReadHeaderTimeout,
		Read:       cfg.HTTPReadTimeout,
		Write:      cfg.HTTPWriteTimeout,
		Idle:       cfg.HTTPIdleTimeout,
	})

	api.Alerts.Start(context.Background())
	api.AlertsMail.Start(context.Background())

	runCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(runCtx, stop)
	// Emails the alert runners did not send within the grace period stay in
	// product_alert_deliveries (leased rows become due again when their lease
	// expires) and are sent by the next process.
	if err := httpserver.Serve(runCtx, srv, ln, httpserver.Options{
		SetReady: health.SetReady,
		Drain:    cfg.APIShutdownDrain,
		Grace:    cfg.APIMaxShutdownGrace,
		Stop:     []func(context.Context) error{api.Alerts.Stop, api.AlertsMail.Stop},
		Finish:   api.Background.Wait, // account mail
		Logger:   logger,
	}); err != nil {
		logger.Fatal().Err(err).Msg("server exited unexpectedly")
	}
}
