package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
)

func TestConcurrentClaimsDoNotOverlap(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	for i := range 50 {
		id := fmt.Sprintf("ord_%d", i)
		addOrder(t, pool, id)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sync_jobs (order_id, tenant_id, payload)
		SELECT order_id, tenant_id, payload FROM orders`); err != nil {
		t.Fatal(err)
	}
	queue := postgres.Queue{Pool: pool}

	var mu sync.Mutex
	var wg sync.WaitGroup
	seen := map[string]int{}
	for range 5 {
		wg.Go(func() {
			for {
				claims, err := queue.Claim(ctx, "w", 3, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if len(claims) == 0 {
					return
				}
				mu.Lock()
				for _, c := range claims {
					seen[c.OrderID]++
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if len(seen) != 50 {
		t.Fatalf("claimed %d orders, want 50", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("%s claimed %d times", id, n)
		}
	}
}

func TestLeaseFencingReleaseAndReap(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	addOrder(t, pool, "ord_1")
	if _, err := pool.Exec(ctx, `INSERT INTO sync_jobs (order_id, tenant_id, payload, max_attempts)
		SELECT order_id, tenant_id, payload, 2 FROM orders`); err != nil {
		t.Fatal(err)
	}
	queue := postgres.Queue{Pool: pool}
	claim := func(lease time.Duration) domain.Claim {
		t.Helper()
		claims, err := queue.Claim(ctx, "w", 1, lease)
		if err != nil || len(claims) != 1 {
			t.Fatalf("claim: %v, %v", claims, err)
		}
		return claims[0]
	}
	reap := func() {
		t.Helper()
		time.Sleep(20 * time.Millisecond)
		if n, err := queue.Reap(ctx); err != nil || n != 1 {
			t.Fatalf("reap: %d, %v", n, err)
		}
	}

	// A released job keeps its attempt budget.
	if err := queue.Release(ctx, claim(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// A worker that stalls past its lease can no longer write.
	stale := claim(time.Millisecond)
	if stale.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", stale.Attempts)
	}
	reap()
	current := claim(time.Millisecond)
	if err := queue.Succeed(ctx, stale, []byte(`{}`)); !errors.Is(err, domain.ErrLeaseLost) {
		t.Fatalf("stale write: %v", err)
	}

	// Out of attempts: an expired lease dead-letters instead of looping.
	if current.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", current.Attempts)
	}
	reap()
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM sync_jobs`).Scan(&status); err != nil || status != "dead" {
		t.Fatalf("status = %q, %v", status, err)
	}
}

func TestOutcomesAreStored(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t)
	queue := postgres.Queue{Pool: pool}
	claim := func(id string, maxAttempts int) domain.Claim {
		t.Helper()
		addOrder(t, pool, id)
		if _, err := pool.Exec(ctx, `INSERT INTO sync_jobs (order_id, tenant_id, payload, max_attempts)
			SELECT order_id, tenant_id, payload, $2 FROM orders WHERE order_id = $1`, id, maxAttempts); err != nil {
			t.Fatal(err)
		}
		claims, err := queue.Claim(ctx, "w", 1, time.Minute)
		if err != nil || len(claims) != 1 || claims[0].OrderID != id {
			t.Fatalf("claim %s: %v, %v", id, claims, err)
		}
		return claims[0]
	}
	state := func(id string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', status, erp_response->>'erp_reference', last_error,
			CASE WHEN run_after > now() THEN 'later' END) FROM sync_jobs WHERE order_id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(id, want string, err error) {
		t.Helper()
		if got := state(id); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", id, got, err, want)
		}
	}

	ok := claim("ok", 3)
	check("ok", "succeeded ERP-1", queue.Succeed(ctx, ok, []byte(`{"erp_reference":"ERP-1"}`)))
	check("silent", "succeeded", queue.Succeed(ctx, claim("silent", 3), nil))

	status, err := queue.Retry(ctx, claim("retry", 3), time.Hour, "busy", "bad bytes \x00 \xff")
	check("retry", "pending busy later", err)
	if status != domain.StatusPending {
		t.Errorf("retry status = %s", status)
	}
	status, err = queue.Retry(ctx, claim("last", 1), time.Hour, "busy", "d")
	check("last", "dead busy later", err)
	if status != domain.StatusDead {
		t.Errorf("last attempt status = %s", status)
	}
	check("fail", "failed no", queue.Fail(ctx, claim("fail", 3), "no", "d"))

	if err := queue.Release(ctx, ok); !errors.Is(err, domain.ErrLeaseLost) {
		t.Errorf("release after finish: %v", err)
	}
}
