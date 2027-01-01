package main

import (
	"context"
	"flag"
	"log/slog"

	"order-sync/internal/adapter/postgres"
)

// migrate is for schema changes that take long. Services migrate when they
// start, but on ECS a task that is not healthy within minutes is killed.
func migrate(ctx context.Context, args []string) error {
	if _, err := parse(flag.NewFlagSet("migrate", flag.ContinueOnError), args, 0, 0); err != nil {
		return err
	}
	cfg, password, err := settings(ctx)
	if err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, cfg.DatabaseURL, password); err != nil {
		return err
	}
	slog.Info("schema is up to date")
	return nil
}

// backfill is to run once a release that writes erp_reference has fully
// replaced the previous one. Running it again is harmless.
func backfill(ctx context.Context, args []string) error {
	if _, err := parse(flag.NewFlagSet("backfill-erp-reference", flag.ContinueOnError), args, 0, 0); err != nil {
		return err
	}
	pool, err := connect(ctx, postgres.NewPool)
	if err != nil {
		return err
	}
	defer pool.Close()
	updated, err := postgres.BackfillERPReference(ctx, pool, 1000)
	slog.Info("backfill finished", "updated", updated, "complete", err == nil)
	return err
}
