// Command api serves the HTTP API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"order-sync/internal/adapter/erp"
	"order-sync/internal/adapter/httpapi"
	"order-sync/internal/adapter/metrics"
	"order-sync/internal/adapter/postgres"
	"order-sync/internal/adapter/secrets"
	"order-sync/internal/platform/config"
	"order-sync/internal/platform/telemetry"
	"order-sync/internal/usecase"
)

func main() {
	slog.SetDefault(telemetry.NewLogger(os.Stdout, "api"))
	if err := run(); err != nil {
		slog.Error("api stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	password, err := secrets.Source(ctx, cfg.DBSecretARN)
	if err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, cfg.DatabaseURL, password); err != nil {
		return err
	}

	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, password)
	if err != nil {
		return err
	}
	defer pool.Close() // runs after the server has drained

	flush, err := telemetry.SetupTracing(ctx, "order-sync-api")
	if err != nil {
		return err
	}
	defer flushTraces(flush)

	orders := postgres.Orders{Pool: pool}
	if cfg.SeedOrders {
		if err := orders.Seed(ctx); err != nil {
			return err
		}
	}

	recorder := metrics.New(postgres.Queue{Pool: pool}.Stats, erp.Tenants())
	sync := usecase.Sync{Orders: orders, Jobs: postgres.Jobs{Pool: pool}, Metrics: recorder}
	e := httpapi.NewRouter(sync, pool, recorder.Handler())

	serveErr := make(chan error, 1)
	go func() { serveErr <- e.Start(cfg.HTTPAddr) }()
	slog.Info("listening", "addr", cfg.HTTPAddr)

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	// Let in-flight requests finish. ctx is already cancelled, so use a new one.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return e.Shutdown(shutdownCtx)
}

// flushTraces exports the last spans. Losing them must not block shutdown.
func flushTraces(flush func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := flush(ctx); err != nil {
		slog.Warn("could not flush traces", "error", err)
	}
}
