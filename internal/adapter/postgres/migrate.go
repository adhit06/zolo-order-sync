// Package postgres holds the schema, the migration runner and the repositories.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationLockKey is an arbitrary number shared by every process of this app.
const migrationLockKey int64 = 7_411_001

// A statement gives up after lockTimeout rather than make everyone queue behind
// it, then tries again.
const (
	lockTimeout  = "2s"
	lockAttempts = 15
	lockPause    = time.Second
)

// Without this, Postgres finishes the statement of a client that was killed
// before it notices, and keeps the migration lock for as long as an index build
// takes.
const clientCheckInterval = "2s"

// noTxMarker on the first line runs a file outside a transaction, which
// CREATE INDEX CONCURRENTLY requires. Such a file must hold ONE statement:
// Postgres wraps a multi-statement query in an implicit transaction.
const noTxMarker = "-- no-transaction"

// Migrate applies pending migrations. It is safe to call from several
// processes at once: one applies, the others wait and then find nothing to do.
func Migrate(ctx context.Context, databaseURL string, password PasswordFunc) error {
	// Bounds connecting and waiting for the lock, not the migrations themselves:
	// a process that cannot start must fail loudly.
	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	conn, err := connect(startCtx, databaseURL, password)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())

	if err := lock(startCtx, conn); err != nil {
		return err
	}

	// Give up rather than queue behind a long transaction and block everyone
	// queued behind us.
	if err := setLockTimeout(ctx, conn, lockTimeout); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	for _, name := range names {
		if err := applyPatiently(ctx, conn, name); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	return nil
}

// connect opens a dedicated connection, because the advisory lock belongs to
// the session. Closing it releases the lock, also if this process dies.
func connect(ctx context.Context, databaseURL string, password PasswordFunc) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("database url: %w", err)
	}
	if err := password.apply(ctx, cfg); err != nil {
		return nil, fmt.Errorf("database password: %w", err)
	}
	cfg.RuntimeParams["client_connection_check_interval"] = clientCheckInterval
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return conn, nil
}

func setLockTimeout(ctx context.Context, conn *pgx.Conn, value string) error {
	if _, err := conn.Exec(ctx, `SELECT set_config('lock_timeout', $1, false)`, value); err != nil {
		return fmt.Errorf("set lock_timeout: %w", err)
	}
	return nil
}

// lock polls instead of blocking in pg_advisory_lock. A blocked call is a
// running statement holding a snapshot, and CREATE INDEX CONCURRENTLY in the
// lock holder would wait for that snapshot: a deadlock.
func lock(ctx context.Context, conn *pgx.Conn) error {
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, migrationLockKey).Scan(&got); err != nil {
			return fmt.Errorf("advisory lock: %w", err)
		}
		if got {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for migration lock: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func applyPatiently(ctx context.Context, conn *pgx.Conn, name string) error {
	for attempt := 1; ; attempt++ {
		err := apply(ctx, conn, name)
		var pgErr *pgconn.PgError
		if attempt == lockAttempts || !errors.As(err, &pgErr) || pgErr.Code != pgerrcodeLockNotAvailable {
			return err
		}
		slog.Warn("migration could not get its lock, trying again", "migration", name, "attempt", attempt)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPause):
		}
	}
}

const pgerrcodeLockNotAvailable = "55P03"

var concurrentIndex = regexp.MustCompile(`(?i)CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+IF\s+NOT\s+EXISTS\s+(\w+)`)

// dropInvalidIndex removes what a failed concurrent build leaves behind. Without
// this, IF NOT EXISTS would accept the unusable index as done.
func dropInvalidIndex(ctx context.Context, conn *pgx.Conn, statement string) error {
	match := concurrentIndex.FindStringSubmatch(statement)
	if match == nil {
		return nil
	}
	var invalid bool
	err := conn.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass($1) AND NOT indisvalid)`,
		match[1]).Scan(&invalid)
	if err != nil || !invalid {
		return err
	}
	_, err = conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+match[1]) // \w+ from our own file
	return err
}

// applyConcurrently waits for as long as it takes. A concurrent build waits for
// every older transaction, a long backup included, but blocks no reads or writes
// meanwhile. Giving up would throw the finished build away and start over.
func applyConcurrently(ctx context.Context, conn *pgx.Conn, statement string) error {
	if err := setLockTimeout(ctx, conn, "0"); err != nil {
		return err
	}
	if err := dropInvalidIndex(ctx, conn, statement); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, statement); err != nil {
		return err
	}
	return setLockTimeout(ctx, conn, lockTimeout)
}

func apply(ctx context.Context, conn *pgx.Conn, name string) error {
	var done bool
	err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, name).Scan(&done)
	if err != nil || done {
		return err
	}

	body, err := migrationFiles.ReadFile(name)
	if err != nil {
		return err
	}
	const record = `INSERT INTO schema_migrations (version) VALUES ($1)`

	if strings.HasPrefix(string(body), noTxMarker) {
		if err := applyConcurrently(ctx, conn, string(body)); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, record, name)
		return err
	}

	// Schema change and bookkeeping commit together or not at all.
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, record, name)
		return err
	})
}
