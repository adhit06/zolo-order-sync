// Command worker sends queued orders to the ERP.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"order-sync/internal/adapter/erp"
	"order-sync/internal/adapter/postgres"
	"order-sync/internal/platform/config"
	"order-sync/internal/usecase"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("svc", "worker"))
	if err := run(); err != nil {
		slog.Error("worker stopped", "error", err)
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
	if err := postgres.Migrate(ctx, cfg.DatabaseURL); err != nil {
		return err
	}

	wcfg, err := config.LoadWorker()
	if err != nil {
		return err
	}
	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close() // runs after the worker has drained

	host, err := os.Hostname()
	if err != nil {
		return err
	}
	worker := usecase.Worker{
		Dispatcher: usecase.Dispatcher{
			Queue:     postgres.Queue{Pool: pool},
			ERP:       erp.NewClient(wcfg.ERPBaseURL, wcfg.ERPTimeout),
			BaseDelay: time.Second,
			MaxDelay:  2 * time.Minute,
		},
		Owner:       fmt.Sprintf("%s/%d", host, os.Getpid()),
		Concurrency: wcfg.Concurrency,
		Lease:       wcfg.Lease,
		Grace:       wcfg.DrainGrace,
		Poll:        500 * time.Millisecond,
		ReapEvery:   5 * time.Second,
	}
	slog.Info("ready", "concurrency", wcfg.Concurrency)
	worker.Run(ctx)
	return nil
}
