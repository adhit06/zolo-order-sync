// Package testsupport holds what integration tests share. Only tests import it.
package testsupport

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

// Env returns a setting an integration test needs. Without it the test is
// skipped, or fails when REQUIRE_INTEGRATION=1, so CI cannot skip silently.
func Env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if os.Getenv("REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("%s is not set", name)
		}
		t.Skipf("%s is not set", name)
	}
	return v
}

// NewDB creates a migrated, empty database and drops it after the test, so
// running workers cannot take a test's jobs.
func NewDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool, dbURL := NewEmptyDB(t)
	if err := postgres.Migrate(context.Background(), dbURL, nil); err != nil {
		t.Fatal(err)
	}
	return pool, dbURL
}

// NewEmptyDB is NewDB without a schema. TEST_DATABASE_URL must be a URL with
// the right to create databases.
func NewEmptyDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	base := Env(t, "TEST_DATABASE_URL")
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
	pool, err := postgres.NewPool(ctx, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // runs before the database is dropped
	return pool, u.String()
}

// AddOrder stores a confirmed one-line order.
func AddOrder(t *testing.T, pool *pgxpool.Pool, id string) {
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

// LoadJobs inserts finished history and waiting jobs in bulk. It works on the
// first schema and on every later one.
func LoadJobs(t *testing.T, pool *pgxpool.Pool, succeeded, pending int) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		WITH ids AS (
			SELECT CASE WHEN n <= $1::int THEN 'done_' ELSE 'todo_' END || n AS id, n <= $1::int AS done
			FROM generate_series(1, $1::int + $2::int) AS n
		), orders_in AS (
			INSERT INTO orders (order_id, tenant_id, confirmed_at, payload)
			SELECT id, 'tenant_alpha', now(), jsonb_build_object(
				'order_id', id, 'tenant_id', 'tenant_alpha', 'currency', 'MYR',
				'customer', jsonb_build_object('external_ref', 'CUST-1'),
				'items', jsonb_build_array(jsonb_build_object('sku', 'A', 'qty', 1, 'unit_price', 1)))
			FROM ids
			RETURNING order_id, tenant_id, payload
		)
		INSERT INTO sync_jobs (order_id, tenant_id, payload, status, attempts, erp_response)
		SELECT o.order_id, o.tenant_id, o.payload,
			CASE WHEN ids.done THEN 'succeeded' ELSE 'pending' END,
			CASE WHEN ids.done THEN 1 ELSE 0 END,
			CASE WHEN ids.done THEN jsonb_build_object('erp_reference', 'OLD-' || o.order_id) END
		FROM orders_in o JOIN ids ON ids.id = o.order_id`, succeeded, pending)
	if err != nil {
		t.Fatal(err)
	}
	// As in a table that has been in use: otherwise autovacuum starts on the new
	// rows at some point during the test, and a schema change has to wait for it.
	if _, err := pool.Exec(ctx, `VACUUM (ANALYZE) sync_jobs`); err != nil {
		t.Fatal(err)
	}
}
