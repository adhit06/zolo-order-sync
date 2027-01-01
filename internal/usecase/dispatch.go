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

// writeTimeout bounds queue writes, which must still run during shutdown.
const writeTimeout = 5 * time.Second

// Dispatcher sends one claimed job and records the outcome.
type Dispatcher struct {
	Queue     Queue
	ERP       ERP
	BaseDelay time.Duration
	MaxDelay  time.Duration
	Metrics   Recorder
}

// Dispatch sends the job. ctx is cancelled only when the drain grace period
// has run out; the outcome is written even then.
func (d Dispatcher) Dispatch(ctx context.Context, c domain.Claim) {
	ctx, span := jobSpan(ctx, "dispatch attempt", c.TraceContext, c.OrderID, c.TenantID, c.Attempts)
	defer span.End()

	a := attempt{
		Dispatcher: d,
		claim:      c,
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
	// If the write fails the lease runs out and another worker takes the job.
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
	claim   domain.Claim
	metrics Recorder
	log     *slog.Logger
}

// record picks the outcome and returns what the job became.
func (a attempt) record(ctx context.Context, response []byte, sendErr error) (domain.Status, error) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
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

func (a attempt) succeed(ctx, writeCtx context.Context, response []byte) error {
	err := a.Queue.Succeed(writeCtx, a.claim, response)
	if writeFailed(err) {
		// Often a stale connection: try once more before giving anything up.
		err = a.Queue.Succeed(writeCtx, a.claim, response)
	}
	if writeFailed(err) {
		// Perhaps the database cannot store the answer. Recording that the
		// ERP has the order matters more than keeping what it said.
		a.log.WarnContext(ctx, "could not store the ERP answer", "error", err)
		err = a.Queue.Succeed(writeCtx, a.claim, nil)
	}
	if err != nil {
		return err
	}
	a.metrics.Succeeded(a.claim.TenantID, time.Since(a.claim.CreatedAt))
	a.log.InfoContext(ctx, "order synced")
	return nil
}

// writeFailed reports whether writing again can help. A lost lease is final.
func writeFailed(err error) bool {
	return err != nil && !errors.Is(err, domain.ErrLeaseLost)
}

// release handles a call cut off by shutdown. The ERP may or may not have the
// order; the next attempt sends the same order id so the ERP can deduplicate.
func (a attempt) release(ctx, writeCtx context.Context, sendErr error) error {
	err := a.Queue.Release(writeCtx, a.claim)
	a.log.WarnContext(ctx, "released unfinished job on shutdown", "error", sendErr)
	return err
}

func (a attempt) fail(ctx, writeCtx context.Context, failure *domain.DispatchError) error {
	err := a.Queue.Fail(writeCtx, a.claim, failure.Public, failure.Detail.Error())
	if err == nil {
		a.metrics.Failed(a.claim.TenantID)
	}
	a.log.WarnContext(ctx, "order failed permanently", "error", failure)
	return err
}

func (a attempt) retry(ctx, writeCtx context.Context, public string, sendErr error) (domain.Status, error) {
	delay := domain.Backoff(a.claim.Attempts, a.BaseDelay, a.MaxDelay)
	status, err := a.Queue.Retry(writeCtx, a.claim, delay, public, sendErr.Error())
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
