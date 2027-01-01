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
	"order-sync/internal/testsupport"
)

func TestConcurrentClaimsDoNotOverlap(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	for i := range 50 {
		id := fmt.Sprintf("ord_%d", i)
		testsupport.AddOrder(t, pool, id)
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
	pool, _ := testsupport.NewDB(t)
	testsupport.AddOrder(t, pool, "ord_1")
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
		if got, err := queue.Reap(ctx); err != nil || len(got) != 1 || got[0].OrderID != "ord_1" {
			t.Fatalf("reap: %v, %v", got, err)
		}
	}

	// A released job keeps its attempt budget.
	if err := queue.Release(ctx, claim(time.Minute), false); err != nil {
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

func failure(public, detail string) *domain.DispatchError {
	return &domain.DispatchError{Public: public, Detail: errors.New(detail)}
}

func TestOutcomesAreStored(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	queue := postgres.Queue{Pool: pool}
	claim := func(id string, maxAttempts int) domain.Claim {
		t.Helper()
		testsupport.AddOrder(t, pool, id)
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
	// Valid JSON that Postgres cannot store. The order is booked all the same.
	check("unstorable", "succeeded", queue.Succeed(ctx, claim("unstorable", 3), []byte(`{"note":"\u0000"}`)))
	check("silent", "succeeded", queue.Succeed(ctx, claim("silent", 3), nil))

	status, err := queue.Retry(ctx, claim("retry", 3), time.Hour, failure("busy", "bad bytes \x00 \xff"))
	check("retry", "pending busy later", err)
	if status != domain.StatusPending {
		t.Errorf("retry status = %s", status)
	}
	status, err = queue.Retry(ctx, claim("last", 1), time.Hour, failure("busy", "d"))
	check("last", "dead busy later", err)
	if status != domain.StatusDead {
		t.Errorf("last attempt status = %s", status)
	}
	check("fail", "failed no", queue.Fail(ctx, claim("fail", 3), failure("no", "d")))

	// The retried job is scheduled in an hour, so nothing is due.
	if claims, err := queue.Claim(ctx, "w", 10, time.Minute); err != nil || len(claims) != 0 {
		t.Errorf("claimed before run_after: %v, %v", claims, err)
	}

	if err := queue.Release(ctx, ok, false); !errors.Is(err, domain.ErrLeaseLost) {
		t.Errorf("release after finish: %v", err)
	}
}

// A second worker must not queue up behind rows another one is claiming.
func TestClaimPassesOverLockedRows(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	for _, id := range []string{"locked", "free"} {
		testsupport.AddOrder(t, pool, id)
		if _, err := pool.Exec(ctx, `INSERT INTO sync_jobs (order_id, tenant_id, payload)
			SELECT order_id, tenant_id, payload FROM orders WHERE order_id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM sync_jobs WHERE order_id = 'locked' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	claims, err := postgres.Queue{Pool: pool}.Claim(short, "w", 2, time.Minute)
	if err != nil || len(claims) != 1 || claims[0].OrderID != "free" {
		t.Fatalf("got %v, %v; want only the unlocked job, without waiting", claims, err)
	}
}

func TestSucceedStoresTheERPReference(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 2)
	queue := postgres.Queue{Pool: pool}
	claims, err := queue.Claim(ctx, "w", 2, time.Minute)
	if err != nil || len(claims) != 2 {
		t.Fatalf("claim: %v, %v", claims, err)
	}
	want := map[string]string{claims[0].OrderID: "ERP-7", claims[1].OrderID: ""}
	if err := queue.Succeed(ctx, claims[0], []byte(`{"erp_reference":"ERP-7"}`)); err != nil {
		t.Fatal(err)
	}
	if err := queue.Succeed(ctx, claims[1], nil); err != nil { // unreadable answer
		t.Fatal(err)
	}
	for id, ref := range want {
		var got string
		if err := pool.QueryRow(ctx, `SELECT erp_reference FROM sync_jobs WHERE order_id = $1`, id).Scan(&got); err != nil || got != ref {
			t.Errorf("%s: erp_reference %q, %v; want %q", id, got, err, ref)
		}
	}
}

func TestBackfillFillsOldRowsOnce(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 5, 1) // loaded without a reference

	for run, want := range []int64{5, 0} {
		got, err := postgres.BackfillERPReference(ctx, pool, 2)
		if err != nil || got != want {
			t.Fatalf("run %d: updated %d, %v; want %d", run+1, got, err, want)
		}
	}
	var wrong int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM sync_jobs
		WHERE erp_reference <> CASE WHEN status = 'succeeded' THEN 'OLD-' || order_id ELSE '' END`).Scan(&wrong)
	if err != nil || wrong != 0 {
		t.Fatalf("%d rows wrong, %v", wrong, err)
	}
}

// Orders keep arriving while the backfill runs. It must still come to an end.
func TestBackfillEndsWhileOrdersArrive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 5, 0)
	// Every batch the backfill writes brings one new order with it.
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION add_order() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE new_id text := 'live_' || gen_random_uuid();
		BEGIN
			INSERT INTO orders (order_id, tenant_id, payload) VALUES (new_id, 'tenant_alpha', '{}');
			INSERT INTO sync_jobs (order_id, tenant_id, payload) VALUES (new_id, 'tenant_alpha', '{}');
			RETURN NULL;
		END $$;
		CREATE TRIGGER arrivals AFTER UPDATE ON sync_jobs FOR EACH STATEMENT EXECUTE FUNCTION add_order()`); err != nil {
		t.Fatal(err)
	}

	if got, err := postgres.BackfillERPReference(ctx, pool, 2); err != nil || got != 5 {
		t.Fatalf("updated %d, %v; want 5", got, err)
	}
}
