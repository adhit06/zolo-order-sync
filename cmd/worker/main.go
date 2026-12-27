// Command worker sends queued orders to the ERP.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/platform/config"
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

	slog.Info("ready") // the claim loop arrives in slice 3
	<-ctx.Done()
	return nil
}
