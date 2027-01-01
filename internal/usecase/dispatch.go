package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"order-sync/internal/domain"
)

// writeTimeout bounds queue work that must still run during shutdown.
const writeTimeout = 5 * time.Second

// An outcome is written again and again until the database takes it.
const (
	writeTry      = 2 * time.Second // one attempt
	writePause    = 100 * time.Millisecond
	writePauseMax = time.Second
)

// Dispatcher sends one claimed job and records the outcome.
type Dispatcher struct {
	Queue     Queue
	ERP       ERP
	Lease     time.Duration // how long a claimed job is ours
	BaseDelay time.Duration
	MaxDelay  time.Duration
	Metrics   Recorder
}

// Dispatch sends the job. ctx is cancelled only when the drain grace period
// has run out; the outcome is written even then.
func (d Dispatcher) Dispatch(ctx context.Context, c domain.Claim) {
	// The claim itself took up to writeTimeout of the lease.
	leaseEnd := time.Now().Add(d.Lease - writeTimeout)
	ctx, span := jobSpan(ctx, "dispatch attempt", c.TraceContext, c.OrderID, c.TenantID, c.Attempts)
	defer span.End()

	a := attempt{
		Dispatcher: d,
		claim:      c,
		leaseEnd:   leaseEnd,
		metrics:    orNop(d.Metrics),
		log:        slog.With("order_id", c.OrderID, "tenant_id", c.TenantID, "attempt", c.Attempts),
	}
	a.metrics.Dispatched(c.TenantID)
	response, sendErr := d.ERP.Send(ctx, c)
	status, err := a.record(ctx, response, sendErr)

	if sendErr != nil {
		span.RecordError(sendErr)
		span.SetStatus(codes.Error, "attempt failed")
	}
	// The lease was lost or is about to run out: another worker takes the job.
	if err != nil {
		span.RecordError(err)
		a.log.ErrorContext(ctx, "could not record outcome", "error", err)
		return
	}
	span.SetAttributes(attribute.String("job.status", string(status)))
}

// attempt is one claim being dispatched. Its methods write an outcome to the
// queue, count it and log it. They take two contexts: ctx for logging, and
// writeCtx for the queue, which outlives a cancelled ctx.
type attempt struct {
	Dispatcher
	claim    domain.Claim
	leaseEnd time.Time
	metrics  Recorder
	log      *slog.Logger
}

// record picks the outcome and returns what the job became.
func (a attempt) record(ctx context.Context, response []byte, sendErr error) (domain.Status, error) {
	writeCtx, cancel := a.writeContext(ctx)
	defer cancel()
	writeCtx, span := tracer.Start(writeCtx, "db record outcome")
	defer span.End()

	var failure *domain.DispatchError
	switch {
	case sendErr == nil:
		return domain.StatusSucceeded, a.succeed(ctx, writeCtx, response)
	case ctx.Err() != nil:
		return domain.StatusPending, a.release(ctx, writeCtx, sendErr)
	case errors.As(sendErr, &failure) && failure.Permanent:
		return domain.StatusFailed, a.fail(ctx, writeCtx, failure)
	default:
		public := "the ERP is not available"
		if failure != nil {
			public = failure.Public
		}
		return a.retry(ctx, writeCtx, public, sendErr)
	}
}

// writeContext allows writing until the lease ends, or for writeTimeout once the
// drain grace period has run out, whichever comes first.
func (a attempt) writeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	writeCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), a.leaseEnd)
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(writeTimeout, cancel) })
	return writeCtx, func() { stop(); cancel() }
}

// write repeats op until the database takes it. Giving up early is costly: what
// we know about the order is lost, and it is sent again when the lease expires.
// If a commit succeeded but its reply was lost, the repeat finds the lease gone
// and reports that; the job itself is then correct.
func (a attempt) write(ctx, writeCtx context.Context, op func(context.Context) error) error {
	for pause := writePause; ; pause = min(pause*2, writePauseMax) {
		tryCtx, cancel := context.WithTimeout(writeCtx, writeTry)
		err := op(tryCtx)
		cancel()
		if err == nil || errors.Is(err, domain.ErrLeaseLost) {
			return err
		}
		a.log.WarnContext(ctx, "could not write the outcome, trying again", "error", err)
		select {
		case <-writeCtx.Done():
			return err
		case <-time.After(pause):
		}
	}
}

func (a attempt) succeed(ctx, writeCtx context.Context, response []byte) error {
	err := a.write(ctx, writeCtx, func(ctx context.Context) error {
		return a.Queue.Succeed(ctx, a.claim, response)
	})
	if err != nil {
		return err
	}
	a.metrics.Succeeded(a.claim.TenantID, time.Since(a.claim.CreatedAt))
	a.log.InfoContext(ctx, "order synced")
	return nil
}

// release handles a call cut off by shutdown. The ERP may or may not have the
// order; the next attempt sends the same order id so the ERP can deduplicate.
func (a attempt) release(ctx, writeCtx context.Context, sendErr error) error {
	err := a.write(ctx, writeCtx, func(ctx context.Context) error {
		return a.Queue.Release(ctx, a.claim)
	})
	a.log.WarnContext(ctx, "released unfinished job on shutdown", "error", sendErr)
	return err
}

func (a attempt) fail(ctx, writeCtx context.Context, failure *domain.DispatchError) error {
	err := a.write(ctx, writeCtx, func(ctx context.Context) error {
		return a.Queue.Fail(ctx, a.claim, failure.Public, failure.Detail.Error())
	})
	if err == nil {
		a.metrics.Failed(a.claim.TenantID)
	}
	a.log.WarnContext(ctx, "order failed permanently", "error", failure)
	return err
}

func (a attempt) retry(ctx, writeCtx context.Context, public string, sendErr error) (domain.Status, error) {
	delay := domain.Backoff(a.claim.Attempts, a.BaseDelay, a.MaxDelay)
	var status domain.Status
	err := a.write(ctx, writeCtx, func(ctx context.Context) (err error) {
		status, err = a.Queue.Retry(ctx, a.claim, delay, public, sendErr.Error())
		return err
	})
	switch {
	case err != nil: // reported by Dispatch
	case status == domain.StatusDead:
		a.metrics.DeadLettered(a.claim.TenantID)
	default:
		a.metrics.Retried(a.claim.TenantID)
	}
	a.log.WarnContext(ctx, "attempt failed", "error", sendErr, "next_status", status, "delay_ms", delay.Milliseconds())
	return status, err
}
