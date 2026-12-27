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

	metrics := orNop(d.Metrics)
	log := slog.With("order_id", c.OrderID, "tenant_id", c.TenantID, "attempt", c.Attempts)
	metrics.Dispatched(c.TenantID)
	response, sendErr := d.ERP.Send(ctx, c)

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	writeCtx, writeSpan := tracer.Start(writeCtx, "db record outcome")
	defer writeSpan.End()

	var (
		err     error
		failure *domain.DispatchError
		status  domain.Status // what the job became
	)
	switch {
	case sendErr == nil:
		status = domain.StatusSucceeded
		err = d.Queue.Succeed(writeCtx, c, response)
		if err != nil && !errors.Is(err, domain.ErrLeaseLost) {
			// Often a stale connection: try once more before giving anything up.
			err = d.Queue.Succeed(writeCtx, c, response)
		}
		if err != nil && !errors.Is(err, domain.ErrLeaseLost) {
			// Perhaps the database cannot store the answer. Recording that the
			// ERP has the order matters more than keeping what it said.
			log.WarnContext(ctx, "could not store the ERP answer", "error", err)
			err = d.Queue.Succeed(writeCtx, c, nil)
		}
		if err == nil {
			metrics.Succeeded(c.TenantID, time.Since(c.CreatedAt))
			log.InfoContext(ctx, "order synced")
		}
	case ctx.Err() != nil:
		// Cut off by shutdown. The ERP may or may not have the order; the next
		// attempt sends the same order id so the ERP can deduplicate.
		status = domain.StatusPending
		err = d.Queue.Release(writeCtx, c)
		log.WarnContext(ctx, "released unfinished job on shutdown", "error", sendErr)
	case errors.As(sendErr, &failure) && failure.Permanent:
		status = domain.StatusFailed
		err = d.Queue.Fail(writeCtx, c, failure.Public, failure.Detail.Error())
		if err == nil {
			metrics.Failed(c.TenantID)
		}
		log.WarnContext(ctx, "order failed permanently", "error", sendErr)
	default:
		public := "the ERP is not available"
		if failure != nil {
			public = failure.Public
		}
		delay := domain.Backoff(c.Attempts, d.BaseDelay, d.MaxDelay)
		status, err = d.Queue.Retry(writeCtx, c, delay, public, sendErr.Error())
		if err == nil && status == domain.StatusDead {
			metrics.DeadLettered(c.TenantID)
		} else if err == nil {
			metrics.Retried(c.TenantID)
		}
		log.WarnContext(ctx, "attempt failed", "error", sendErr, "next_status", status, "delay_ms", delay.Milliseconds())
	}

	if sendErr != nil {
		span.RecordError(sendErr)
		span.SetStatus(codes.Error, "attempt failed")
	}
	// If the write fails the lease runs out and another worker takes the job.
	if err != nil {
		span.RecordError(err)
		log.ErrorContext(ctx, "could not record outcome", "error", err)
		return
	}
	span.SetAttributes(attribute.String("job.status", string(status)))
}
