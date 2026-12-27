package postgres_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/adapter/postgres"
)

// newDB creates a migrated, empty database and drops it after the test.
// TEST_DATABASE_URL must be a URL with the right to create databases.
func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		admin.Close(ctx)
	})

	u.Path = "/" + name
	if err := postgres.Migrate(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.NewPool(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // runs before the database is dropped
	return pool
}

// addOrder stores a confirmed one-line order.
func addOrder(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO orders (order_id, tenant_id, confirmed_at, payload)
		VALUES ($1, 'tenant_alpha', now(), jsonb_build_object(
			'order_id', $1::text, 'tenant_id', 'tenant_alpha', 'currency', 'MYR',
			'customer', jsonb_build_object('external_ref', 'CUST-1'),
			'items', jsonb_build_array(jsonb_build_object('sku', 'A', 'qty', 1, 'unit_price', 1))))`, id)
	if err != nil {
		t.Fatal(err)
	}
}
