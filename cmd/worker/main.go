// Command worker sends queued orders to the ERP.
//
// With -healthcheck it only asks a running worker whether it is alive. The
// image has no shell, so container health checks call the binary itself.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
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
	healthcheck := flag.Bool("healthcheck", false, "check a running worker and exit")
	flag.Parse()
	slog.SetDefault(telemetry.NewLogger(os.Stdout, "worker"))

	task := run
	if *healthcheck {
		task = check
	}
	if err := task(); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func check() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(cfg.HTTPAddr)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz answered %d", res.StatusCode)
	}
	return nil
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// Before migrating: a release with a bad setting must not change the schema.
	wcfg, err := config.LoadWorker()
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
	defer pool.Close() // runs after the worker has drained

	flush, err := telemetry.SetupTracing(ctx, "order-sync-worker")
	if err != nil {
		return err
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := flush(flushCtx); err != nil {
			slog.Warn("could not flush traces", "error", err)
		}
	}()

	queue := postgres.Queue{Pool: pool}
	recorder := metrics.New(queue.Stats, erp.Tenants())

	// Probes and metrics keep answering while the worker drains.
	listener, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return err
	}
	ops := httpapi.NewOpsRouter(pool, recorder.Handler())
	ops.Listener = listener
	go func() {
		if err := ops.Start(""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("ops server stopped", "error", err)
		}
	}()
	defer ops.Close()

	host, err := os.Hostname()
	if err != nil {
		return err
	}
	worker := usecase.Worker{
		Dispatcher: usecase.Dispatcher{
			Queue:     queue,
			ERP:       erp.NewClient(wcfg.ERPBaseURL, wcfg.ERPTimeout, wcfg.Concurrency),
			BaseDelay: time.Second,
			MaxDelay:  2 * time.Minute,
			Metrics:   recorder,
		},
		Owner:       fmt.Sprintf("%s/%d", host, os.Getpid()),
		Concurrency: wcfg.Concurrency,
		Lease:       wcfg.Lease,
		Grace:       wcfg.DrainGrace,
		Poll:        500 * time.Millisecond,
		ReapEvery:   5 * time.Second,
	}
	slog.Info("ready", "concurrency", wcfg.Concurrency, "addr", listener.Addr().String())
	worker.Run(ctx)
	return nil
}
