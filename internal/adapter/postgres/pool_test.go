package postgres_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

// The database password changes while the process is running.
func TestRotatedPasswordNeedsNoRestart(t *testing.T) {
	admin, dbURL := testsupport.NewDB(t)
	ctx := context.Background()
	role := fmt.Sprintf("rotating_%d", time.Now().UnixNano())
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE ROLE " + role + " LOGIN PASSWORD 'first'")
	t.Cleanup(func() { exec("DROP ROLE " + role) })

	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(role) // no password in the URL

	current := "first"
	pool, err := postgres.NewPool(ctx, u.String(), func(context.Context) (string, error) { return current, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}

	exec("ALTER ROLE " + role + " PASSWORD 'second'")
	pool.Reset() // drop open connections, so the next query logs in again
	if err := pool.Ping(ctx); err == nil {
		t.Fatal("old password still accepted: this test proves nothing")
	}
	current = "second"
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
}
