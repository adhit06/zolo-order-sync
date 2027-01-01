package postgres_test

import (
	"context"
	"sync"
	"testing"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
	"order-sync/internal/testsupport"
	"order-sync/internal/usecase"
)

// Needs a real database: the guarantee comes from Postgres, not from Go.
func TestConcurrentSubmitCreatesOneJob(t *testing.T) {
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	const id = "ord_race"
	testsupport.AddOrder(t, pool, id)

	jobs := postgres.Jobs{Pool: pool}
	order, err := postgres.Orders{Pool: pool}.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	// Hit the repository directly, so every call races on the INSERT and none
	// is answered by the "already submitted" shortcut.
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan bool, 20)
	for range 20 {
		wg.Go(func() {
			<-start
			created, err := jobs.Enqueue(ctx, order)
			if err != nil {
				t.Error(err)
			}
			results <- created
		})
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	for created := range results {
		if created {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d calls created a job, want 1", winners)
	}

	svc := usecase.Sync{Orders: postgres.Orders{Pool: pool}, Jobs: jobs}
	job, err := svc.Enqueue(ctx, id)
	if err != nil || job.Status != "pending" {
		t.Fatalf("resubmit: %+v, %v", job, err)
	}
	if job.MaxAttempts != domain.MaxAttempts {
		t.Errorf("max attempts = %d, want %d", job.MaxAttempts, domain.MaxAttempts)
	}
}
