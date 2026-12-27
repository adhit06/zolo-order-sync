// Command opsctl holds the operator's tasks.
//
//	opsctl backfill-erp-reference
//
// Run the backfill once a release that writes erp_reference has fully replaced
// the previous one. Running it again is harmless.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/adapter/secrets"
	"order-sync/internal/platform/config"
	"order-sync/internal/platform/telemetry"
)

func main() {
	slog.SetDefault(telemetry.NewLogger(os.Stderr, "opsctl"))
	if err := run(os.Args[1:]); err != nil {
		slog.Error("opsctl failed", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 || args[0] != "backfill-erp-reference" {
		return errors.New("usage: opsctl backfill-erp-reference")
	}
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
	pool, err := postgres.NewPool(ctx, cfg.DatabaseURL, password)
	if err != nil {
		return err
	}
	defer pool.Close()

	updated, err := postgres.BackfillERPReference(ctx, pool, 1000)
	slog.Info("backfill finished", "updated", updated, "complete", err == nil)
	return err
}
