package usecase_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

// oneJob hands out a single job and counts what happens to it.
type oneJob struct {
	usecase.Queue
	claimed, released, succeeded atomic.Int32
}

func (q *oneJob) Claim(context.Context, string, int, time.Duration) ([]domain.Claim, error) {
	if q.claimed.Add(1) == 1 {
		return []domain.Claim{{OrderID: "a", Attempts: 1}}, nil
	}
	return nil, nil
}
func (q *oneJob) Release(context.Context, domain.Claim) error { q.released.Add(1); return nil }
func (q *oneJob) Succeed(context.Context, domain.Claim, []byte) error {
	q.succeeded.Add(1)
	return nil
}
func (q *oneJob) Reap(context.Context) ([]domain.Reaped, error) { return nil, nil }

type slowERP struct {
	delay   time.Duration
	started chan struct{}
}

func (e slowERP) Send(ctx context.Context, _ domain.Claim) ([]byte, error) {
	close(e.started)
	select {
	case <-time.After(e.delay):
		return []byte(`{}`), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestShutdownWaitsThenReleases(t *testing.T) {
	for name, tc := range map[string]struct {
		delay, grace        time.Duration
		succeeded, released int32
	}{
		"finishes within grace": {50 * time.Millisecond, time.Second, 1, 0},
		"released after grace":  {time.Minute, 50 * time.Millisecond, 0, 1},
	} {
		queue := &oneJob{}
		erp := slowERP{delay: tc.delay, started: make(chan struct{})}
		w := usecase.Worker{
			Dispatcher:  usecase.Dispatcher{Queue: queue, ERP: erp},
			Concurrency: 1, Grace: tc.grace, Poll: time.Millisecond, ReapEvery: time.Hour, Lease: time.Minute,
		}
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { w.Run(ctx); close(done) }()

		<-erp.started
		stop() // SIGTERM mid-dispatch
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: worker did not stop", name)
		}
		if s, r := queue.succeeded.Load(), queue.released.Load(); s != tc.succeeded || r != tc.released {
			t.Errorf("%s: succeeded=%d released=%d", name, s, r)
		}
	}
}
