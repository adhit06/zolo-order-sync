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
func (q *oneJob) Release(context.Context, domain.Claim, bool) error { q.released.Add(1); return nil }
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
			Dispatcher:  usecase.Dispatcher{Queue: queue, ERP: erp, Lease: time.Minute},
			Concurrency: 1, Grace: tc.grace, Poll: time.Millisecond, ReapEvery: time.Hour,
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

// reapOnce is stopped while the database is taking back a job.
type reapOnce struct {
	oneJob
	stop  context.CancelFunc
	calls int
}

func (q *reapOnce) Reap(ctx context.Context) ([]domain.Reaped, error) {
	q.stop()
	if q.calls++; q.calls > 1 { // a tick may still win against the stop signal
		return nil, nil
	}
	time.Sleep(20 * time.Millisecond)
	if ctx.Err() != nil { // the update may be committed, but we never learn what it did
		return nil, ctx.Err()
	}
	return []domain.Reaped{{OrderID: "a", Status: domain.StatusDead}}, nil
}

type deadLetters struct {
	usecase.Recorder
	n atomic.Int32
}

func (d *deadLetters) DeadLettered(string) { d.n.Add(1) }
func (d *deadLetters) Dispatched(string)   {}
func (d *deadLetters) Succeeded(string, time.Duration) {
}

func TestJobsReapedDuringShutdownAreCounted(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	counted := &deadLetters{}
	queue := &reapOnce{stop: stop}
	queue.claimed.Store(1) // nothing to dispatch
	usecase.Worker{
		Dispatcher:  usecase.Dispatcher{Queue: queue, Metrics: counted},
		Concurrency: 1, Grace: time.Second, Poll: time.Millisecond, ReapEvery: time.Millisecond,
	}.Run(ctx)
	if counted.n.Load() != 1 {
		t.Errorf("counted %d dead letters, want 1", counted.n.Load())
	}
}
