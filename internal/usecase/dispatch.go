package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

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
}

// Dispatch sends the job. ctx is cancelled only when the drain grace period
// has run out; the outcome is written even then.
func (d Dispatcher) Dispatch(ctx context.Context, c domain.Claim) {
	log := slog.With("order_id", c.OrderID, "tenant_id", c.TenantID, "attempt", c.Attempts)
	response, sendErr := d.ERP.Send(ctx, c)

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	var (
		err     error
		failure *domain.DispatchError
	)
	switch {
	case sendErr == nil:
		err = d.Queue.Succeed(writeCtx, c, response)
		if err != nil && !errors.Is(err, domain.ErrLeaseLost) {
			// Perhaps the database cannot store the answer. Recording that the
			// ERP has the order matters more than keeping what it said.
			log.Warn("could not store the ERP answer", "error", err)
			err = d.Queue.Succeed(writeCtx, c, nil)
		}
		if err == nil {
			log.Info("order synced")
		}
	case ctx.Err() != nil:
		// Cut off by shutdown. The ERP may or may not have the order; the next
		// attempt sends the same order id so the ERP can deduplicate.
		err = d.Queue.Release(writeCtx, c)
		log.Warn("released unfinished job on shutdown", "error", sendErr)
	case errors.As(sendErr, &failure) && failure.Permanent:
		err = d.Queue.Fail(writeCtx, c, failure.Public, failure.Detail.Error())
		log.Warn("order failed permanently", "error", sendErr)
	default:
		public := "the ERP is not available"
		if failure != nil {
			public = failure.Public
		}
		delay := domain.Backoff(c.Attempts, d.BaseDelay, d.MaxDelay)
		var status domain.Status
		status, err = d.Queue.Retry(writeCtx, c, delay, public, sendErr.Error())
		log.Warn("attempt failed", "error", sendErr, "next_status", status, "delay_ms", delay.Milliseconds())
	}

	// If the write fails the lease runs out and another worker takes the job.
	if err != nil {
		log.Error("could not record outcome", "error", err)
	}
}
