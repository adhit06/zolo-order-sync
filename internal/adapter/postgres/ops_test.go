package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
	"order-sync/internal/testsupport"
	"order-sync/internal/usecase"
)

func by(name string, job domain.JobDetail) usecase.Decision {
	return usecase.Decision{By: name, Seen: domain.SeenCode(job)}
}

// Which endings leave it open whether the ERP has the order.
func TestUnknownOutcomesAreRemembered(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 1)
	queue, ops := postgres.Queue{Pool: pool}, postgres.Ops{Pool: pool}
	claim := func(lease time.Duration) domain.Claim {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET run_after = now()`); err != nil {
			t.Fatal(err)
		}
		claims, err := queue.Claim(ctx, "w", 1, lease)
		if err != nil || len(claims) != 1 {
			t.Fatalf("claim: %v, %v", claims, err)
		}
		return claims[0]
	}
	forget := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET erp_outcome_unknown = false`); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want bool, err error) {
		t.Helper()
		job, inspectErr := ops.Inspect(ctx, "todo_1")
		if err != nil || inspectErr != nil || job.OutcomeUnknown != want {
			t.Errorf("%s: unknown = %v, %v, %v; want %v", when, job.OutcomeUnknown, err, inspectErr, want)
		}
	}
	retry := func(unknown bool) error {
		f := failure("p", "d")
		f.OutcomeUnknown = unknown
		_, err := queue.Retry(ctx, claim(time.Minute), 0, f)
		return err
	}

	check("new", false, nil)
	check("clear failure", false, retry(false))
	check("released before sending", false, queue.Release(ctx, claim(time.Minute), false))
	check("no answer", true, retry(true))
	check("clear failure after no answer", true, retry(false)) // it sticks
	forget()
	check("cut off by shutdown", true, queue.Release(ctx, claim(time.Minute), true))
	forget()
	claim(time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	_, err := queue.Reap(ctx)
	check("worker died", true, err)
	check("rejected after no answer", true, queue.Fail(ctx, claim(time.Minute), failure("p", "d")))
}

// Two operators see the same dead job and both decide to replay it.
func TestConcurrentReplaysQueueTheJobOnce(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 1)
	if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET status = 'dead', created_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	ops := usecase.Ops{Orders: postgres.Orders{Pool: pool}, Jobs: postgres.Ops{Pool: pool}}
	plan, err := ops.PlanReplay(ctx, "todo_1", "")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var won atomic.Int32
	for range 10 {
		wg.Go(func() {
			switch err := ops.Replay(ctx, plan, by("ana", plan.Job)); {
			case err == nil:
				won.Add(1)
			case !errors.Is(err, domain.ErrJobChanged):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("%d replays went through, want 1", won.Load())
	}

	// It is dead again when the second operator, who looked at it before the
	// first replay, gets round to it. What they saw is out of date.
	if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET status = 'dead', updated_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	if err := ops.Replay(ctx, plan, by("ben", plan.Job)); !errors.Is(err, domain.ErrJobChanged) {
		t.Errorf("replay from an old view: %v", err)
	}

	// An order from two days ago, replayed now, has not been waiting for two days.
	if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	queue := postgres.Queue{Pool: pool}
	if stats, err := queue.Stats(ctx); err != nil || stats.OldestAge > time.Minute {
		t.Errorf("oldest age %v, %v", stats.OldestAge, err)
	}
	claims, err := queue.Claim(ctx, "w", 1, time.Minute)
	if err != nil || len(claims) != 1 || time.Since(claims[0].QueuedAt) > time.Hour {
		t.Errorf("claimed %+v, %v", claims, err)
	}
}

// A corrected order must be sent as corrected.
func TestReplaySendsTheOrderAsItIsNow(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 0, 1)
	if _, err := pool.Exec(ctx, `UPDATE sync_jobs SET status = 'failed';
		UPDATE orders SET payload = jsonb_set(payload, '{customer,external_ref}', '"CUST-2"')`); err != nil {
		t.Fatal(err)
	}
	ops := usecase.Ops{Orders: postgres.Orders{Pool: pool}, Jobs: postgres.Ops{Pool: pool}}
	plan, err := ops.PlanReplay(ctx, "todo_1", "")
	if err != nil || !plan.PayloadChanged {
		t.Fatalf("changed = %v, %v", plan.PayloadChanged, err)
	}
	if err := ops.Replay(ctx, plan, by("ana", plan.Job)); err != nil {
		t.Fatal(err)
	}
	plan.Job, err = ops.Jobs.Inspect(ctx, "todo_1")
	if err != nil || string(plan.Job.Payload) != string(plan.Payload) {
		t.Errorf("job holds %s, %v", plan.Job.Payload, err)
	}
}

func TestReadOnlyPoolCannotWrite(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testsupport.NewDB(t)
	pool, err := postgres.NewReadOnlyPool(ctx, dbURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM sync_jobs`); err == nil {
		t.Error("the write went through")
	}
}
