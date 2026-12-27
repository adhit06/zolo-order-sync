package usecase

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"order-sync/internal/domain"
)

// Worker claims jobs and dispatches them until told to stop.
type Worker struct {
	Dispatcher
	Owner       string // shows in lease_owner
	Concurrency int
	Lease       time.Duration
	Grace       time.Duration // how long in-flight jobs may finish on shutdown
	Poll        time.Duration // idle wait
	ReapEvery   time.Duration
}

// Run blocks until ctx is cancelled and the in-flight jobs are dealt with.
func (w Worker) Run(ctx context.Context) {
	// In-flight work must survive the cancellation that stops claiming.
	dispatchCtx, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()

	// The grace period starts at the shutdown signal, not after the claim loop
	// has noticed it, so that it stays inside the orchestrator's stop timeout.
	context.AfterFunc(ctx, func() {
		time.AfterFunc(w.Grace, func() {
			if dispatchCtx.Err() == nil {
				slog.Warn("grace period over, cancelling in-flight jobs")
				abort()
			}
		})
	})

	var wg sync.WaitGroup
	wg.Go(func() { w.reap(ctx) })

	slots := make(chan struct{}, w.Concurrency) // one token per running job
	freed := make(chan struct{}, 1)

	for ctx.Err() == nil {
		// Claim only what can start now, so no leased job waits in a buffer.
		free := cap(slots) - len(slots)
		if free == 0 {
			select {
			case <-freed:
			case <-ctx.Done():
			}
			continue
		}

		// Not cancelled by shutdown: a cancelled claim could commit in the
		// database while we never learn which jobs we got.
		claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		claims, err := w.Queue.Claim(claimCtx, w.Owner, free, w.Lease)
		cancel()
		if err != nil {
			slog.Error("claim failed", "error", err)
		}

		for _, c := range claims {
			if ctx.Err() != nil { // told to stop while claiming
				wg.Go(func() { w.release(ctx, c) })
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() {
					<-slots
					select {
					case freed <- struct{}{}:
					default:
					}
				}()
				w.Dispatch(dispatchCtx, c)
			})
		}

		if len(claims) == 0 {
			// Jitter keeps replicas from polling in step.
			select {
			case <-time.After(w.Poll + rand.N(w.Poll)):
			case <-ctx.Done():
			}
		}
	}

	slog.Info("draining", "in_flight", len(slots))
	wg.Wait() // once the grace period is over, each job releases itself
	slog.Info("drained")
}

// release gives back a job that was claimed but never started.
func (w Worker) release(ctx context.Context, c domain.Claim) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := w.Queue.Release(ctx, c); err != nil {
		slog.Error("release failed", "order_id", c.OrderID, "error", err)
	}
}

// reap runs in every replica: it is safe to run concurrently, and a single
// reaper would be a single point of failure.
func (w Worker) reap(ctx context.Context) {
	ticker := time.NewTicker(w.ReapEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reapCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			reaped, err := w.Queue.Reap(reapCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Error("reap failed", "error", err)
			}
			for _, r := range reaped {
				w.recordReaped(ctx, r)
			}
		}
	}
}

// recordReaped puts the lost attempt on the order's trace: the worker that held
// it may have died without exporting its own span.
func (w Worker) recordReaped(ctx context.Context, r domain.Reaped) {
	ctx, span := jobSpan(ctx, "lease expired", r.TraceContext, r.OrderID, r.TenantID, r.Attempts)
	defer span.End()
	if r.Status == domain.StatusDead {
		orNop(w.Metrics).DeadLettered(r.TenantID)
	} else {
		orNop(w.Metrics).Retried(r.TenantID)
	}
	slog.WarnContext(ctx, "reclaimed expired lease", "order_id", r.OrderID, "tenant_id", r.TenantID, "next_status", r.Status)
}
