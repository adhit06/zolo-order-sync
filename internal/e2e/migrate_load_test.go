package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

// probeClaim takes the locks of a claim and gives them back. It uses only the
// first schema: the current claim query needs the columns being added, which is
// why workers migrate before they claim.
func probeClaim(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		WITH next AS MATERIALIZED (
			SELECT id FROM sync_jobs
			WHERE status = 'pending' AND run_after <= now() AND attempts < max_attempts
			ORDER BY run_after, id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE sync_jobs j SET status = 'in_flight', attempts = j.attempts + 1,
			lease_token = gen_random_uuid(), lease_until = now() + interval '1 minute', lease_owner = 'probe'
		FROM next WHERE j.id = next.id`)
	return int(tag.RowsAffected()), err
}

// lockWaiters names every session that waits for a lock, and who holds it.
func lockWaiters(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT format('%s waits for %s (%s)', left(regexp_replace(a.query, '\s+', ' ', 'g'), 60),
			b.backend_type, left(regexp_replace(b.query, '\s+', ' ', 'g'), 60))
		FROM pg_stat_activity a CROSS JOIN LATERAL unnest(pg_blocking_pids(a.pid)) p(pid)
		JOIN pg_stat_activity b ON b.pid = p.pid
		WHERE a.datname = current_database() AND a.wait_event_type = 'Lock'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// `make migrate-under-load`: the release that adds erp_reference rolls out while
// workers of the previous release chew through a backlog.
func TestMigrateUnderLoad(t *testing.T) {
	oldBinary := os.Getenv("OLD_WORKER_BINARY") // set by the Makefile
	if oldBinary == "" {
		t.Skip("run with make migrate-under-load")
	}
	const history, backlog = 100_000, 3_000
	ctx := context.Background()
	s := newSystemOn(t, testsupport.NewEmptyDB)
	s.control("mode", `{"mode":"slow","delay_ms":50}`)

	old1 := s.startBinary(oldBinary) // creates the previous release's schema
	testsupport.LoadJobs(t, s.pool, history, backlog)
	old2 := s.startBinary(oldBinary)

	count := func(sql string) (n int) {
		if err := s.pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}
	const unfinished = `SELECT count(*) FROM sync_jobs WHERE status IN ('pending', 'in_flight')`
	s.eventually("the workers to be busy", func() bool { return count(unfinished) < backlog-100 })

	// Watch from outside while the migration runs.
	stop := make(chan struct{})
	var watchers sync.WaitGroup
	var maxClaim, maxGap time.Duration
	var claims int
	lockWaits := map[string]int{} // who waited for whom, and in how many samples
	watchers.Go(func() {          // how long does a claim take?
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			start := time.Now()
			n, err := probeClaim(ctx, s.pool)
			maxClaim = max(maxClaim, time.Since(start))
			claims += n
			if err != nil {
				t.Error(err)
			}
		}
	})
	watchers.Go(func() { // does the backlog keep shrinking, and does anyone wait for a lock?
		last, moved := count(unfinished), time.Now()
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			if n := count(unfinished); n < last {
				last, moved = n, time.Now()
			}
			maxGap = max(maxGap, time.Since(moved))
			waits, err := lockWaiters(ctx, s.pool)
			if err != nil {
				t.Error(err)
			}
			for _, w := range waits {
				lockWaits[w]++
			}
		}
	})

	before := count(unfinished)
	start := time.Now()
	if err := postgres.Migrate(ctx, s.dbURL, nil); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	after := count(unfinished)
	time.Sleep(time.Second)
	close(stop)
	watchers.Wait()

	// Finish the rollout one worker at a time, then backfill.
	old1.stop(t)
	s.startWorker()
	old2.stop(t)
	s.startWorker()
	// Thousands of jobs on a small CI runner take longer than the usual wait.
	s.within(2*time.Minute, "the backlog to drain", func() bool { return count(unfinished) == 0 })

	const blank = `SELECT count(*) FROM sync_jobs WHERE status = 'succeeded' AND erp_reference = ''`
	leftByOldWorkers := count(blank)
	start = time.Now()
	filled, err := postgres.BackfillERPReference(ctx, s.pool, 1000)
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("migration took %s with %d of %d jobs still waiting (%d when it ended)", took.Round(time.Millisecond), before, backlog, after)
	t.Logf("while it ran: %d probe claims, slowest %s; longest pause in completions %s; lock waits seen: %v",
		claims, maxClaim.Round(time.Millisecond), maxGap.Round(time.Millisecond), lockWaits)
	t.Logf("backfill filled %d rows in %s", filled, time.Since(start).Round(time.Millisecond))

	if after == 0 {
		t.Error("the backlog was gone before the migration ended: nothing was proven")
	}
	if claims == 0 || maxClaim > time.Second {
		t.Errorf("claiming stalled: %d claims, slowest %s", claims, maxClaim)
	}
	if maxGap > 3*time.Second {
		t.Errorf("no job finished for %s", maxGap)
	}
	if leftByOldWorkers <= history {
		t.Errorf("the old workers finished nothing without a reference (%d blank)", leftByOldWorkers)
	}
	if n := count(blank); n != 0 || count(`SELECT count(*) FROM sync_jobs WHERE status <> 'succeeded'`) != 0 {
		t.Errorf("%d succeeded jobs lack a reference, or not all succeeded", n)
	}
	res, err := http.Get(s.erp + "/_control/received")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var received struct {
		Requests   []erpRequest `json:"requests"`
		Duplicates []any        `json:"duplicates"`
	}
	if err := json.NewDecoder(res.Body).Decode(&received); err != nil {
		t.Fatal(err)
	}
	if len(received.Requests) != backlog || len(received.Duplicates) != 0 {
		t.Errorf("ERP saw %d requests and %d duplicates, want %d and none", len(received.Requests), len(received.Duplicates), backlog)
	}
}
