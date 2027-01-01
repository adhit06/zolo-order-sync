package postgres_test

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

// A long transaction holds the table for longer than lock_timeout. The
// migration must step aside and try again, not fail the start-up.
func TestMigrationWaitsOutALock(t *testing.T) {
	ctx := context.Background()
	pool, dbURL := testsupport.NewDB(t)
	if _, err := pool.Exec(ctx, `ALTER TABLE sync_jobs DROP COLUMN erp_reference;
		DELETE FROM schema_migrations WHERE version LIKE '%0002%'`); err != nil {
		t.Fatal(err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM sync_jobs`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- postgres.Migrate(ctx, dbURL, nil) }()
	select {
	case err := <-done:
		t.Fatalf("migration ended while the table was held: %v", err)
	case <-time.After(3 * time.Second):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A concurrent build that failed leaves an INVALID index behind.
func TestInvalidIndexIsRebuilt(t *testing.T) {
	ctx := context.Background()
	pool, dbURL := testsupport.NewDB(t)
	if _, err := pool.Exec(ctx, `
		UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'sync_jobs_tenant_status_idx'::regclass;
		DELETE FROM schema_migrations WHERE version LIKE '%0003%'`); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, dbURL, nil); err != nil {
		t.Fatal(err)
	}
	var valid bool
	err := pool.QueryRow(ctx, `SELECT indisvalid FROM pg_index
		WHERE indexrelid = 'sync_jobs_tenant_status_idx'::regclass`).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("index valid = %v, %v", valid, err)
	}
}

// The index build must not stop writes, claims included. A plain CREATE INDEX
// would queue behind the open transaction, and every later write behind it.
// The load test is too small to show this: there the build takes milliseconds.
func TestIndexBuildDoesNotBlockWrites(t *testing.T) {
	ctx := context.Background()
	pool, dbURL := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 2)
	if _, err := pool.Exec(ctx, `DROP INDEX sync_jobs_tenant_status_idx;
		DELETE FROM schema_migrations WHERE version LIKE '%0003%'`); err != nil {
		t.Fatal(err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const touch = `UPDATE sync_jobs SET updated_at = now() WHERE order_id = $1`
	if _, err := tx.Exec(ctx, touch, "todo_1"); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- postgres.Migrate(ctx, dbURL, nil) }()
	time.Sleep(500 * time.Millisecond) // let the build start waiting
	const indexOID = `SELECT 'sync_jobs_tenant_status_idx'::regclass::oid`
	var building, built uint32
	if err := pool.QueryRow(ctx, indexOID).Scan(&building); err != nil {
		t.Fatal(err)
	}

	writeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if _, err := pool.Exec(writeCtx, touch, "todo_2"); err != nil {
		t.Errorf("a write was blocked while the index was being built: %v", err)
	}
	// Longer than lock_timeout: the build must wait, not fail and start over.
	time.Sleep(2500 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, indexOID).Scan(&built); err != nil || built != building {
		t.Errorf("index %d became %d, %v: the build was started over", building, built, err)
	}
}

// A migrator that is killed in the middle of an index build. Postgres must
// notice, or the migration lock stays taken until the build is done.
func TestKilledMigratorGivesUpTheLock(t *testing.T) {
	ctx := context.Background()
	if dbURL := os.Getenv("MIGRATE_AND_BE_KILLED"); dbURL != "" {
		t.Fatal(postgres.Migrate(ctx, dbURL, nil)) // the process started below
	}
	pool, dbURL := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 1)
	if _, err := pool.Exec(ctx, `DROP INDEX sync_jobs_tenant_status_idx;
		DELETE FROM schema_migrations WHERE version LIKE '%0003%'`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx) // the build waits for this transaction
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE sync_jobs SET updated_at = now()`); err != nil {
		t.Fatal(err)
	}

	migrator := exec.Command(os.Args[0], "-test.run=^TestKilledMigratorGivesUpTheLock$")
	migrator.Env = append(os.Environ(), "MIGRATE_AND_BE_KILLED="+dbURL)
	if err := migrator.Start(); err != nil {
		t.Fatal(err)
	}
	locks := func(want int) bool {
		for range 100 {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == want {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		return false
	}
	started := locks(1)
	time.Sleep(500 * time.Millisecond) // let the build start waiting
	if err := migrator.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = migrator.Wait()
	if !started {
		t.Fatal("the migrator never took the lock")
	}
	if !locks(0) {
		t.Error("the killed migrator still holds the migration lock after 10 seconds")
	}
}
