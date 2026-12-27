package postgres

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/domain"
)

//go:embed seed.sql
var seedSQL string

// Orders reads confirmed orders.
type Orders struct{ Pool *pgxpool.Pool }

func (o Orders) Get(ctx context.Context, orderID string) (domain.OrderRecord, error) {
	ctx, span := startSpan(ctx, "db get order")
	defer span.End()
	r := domain.OrderRecord{ID: orderID}
	err := o.Pool.QueryRow(ctx,
		`SELECT tenant_id, confirmed_at, payload FROM orders WHERE order_id = $1`, orderID,
	).Scan(&r.TenantID, &r.ConfirmedAt, &r.Payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderRecord{}, domain.ErrOrderNotFound
	}
	if err != nil {
		return domain.OrderRecord{}, fmt.Errorf("get order: %w", err)
	}
	return r, nil
}

// Seed inserts the demo orders. Existing rows are left alone.
func (o Orders) Seed(ctx context.Context) error {
	if _, err := o.Pool.Exec(ctx, seedSQL); err != nil {
		return fmt.Errorf("seed orders: %w", err)
	}
	return nil
}
