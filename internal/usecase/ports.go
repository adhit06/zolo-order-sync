// Package usecase holds what the service does, independent of HTTP and SQL.
package usecase

import (
	"context"
	"time"

	"order-sync/internal/domain"
)

type OrderRepo interface {
	// Get returns domain.ErrOrderNotFound if there is no such order.
	Get(ctx context.Context, orderID string) (domain.OrderRecord, error)
}

type JobRepo interface {
	// Enqueue creates the job unless the order already has one. created is
	// false in that case. It must be atomic under concurrent calls.
	Enqueue(ctx context.Context, order domain.OrderRecord) (created bool, err error)
	// Get returns domain.ErrJobNotFound if the order was never submitted.
	Get(ctx context.Context, orderID string) (domain.Job, error)
}

// Queue is the worker's view of the jobs. Every method that takes a Claim
// writes only while the claim's lease token is current, and returns
// domain.ErrLeaseLost otherwise.
type Queue interface {
	// Claim leases up to n due jobs. Concurrent callers never get the same job.
	Claim(ctx context.Context, owner string, n int, lease time.Duration) ([]domain.Claim, error)
	Succeed(ctx context.Context, c domain.Claim, erpResponse []byte) error
	// Retry schedules another attempt, or dead-letters the job if none are left.
	Retry(ctx context.Context, c domain.Claim, delay time.Duration, failure *domain.DispatchError) (domain.Status, error)
	Fail(ctx context.Context, c domain.Claim, failure *domain.DispatchError) error
	// Release gives the job back without using up the attempt. outcomeUnknown is
	// false for a job that was never sent.
	Release(ctx context.Context, c domain.Claim, outcomeUnknown bool) error
	// Reap takes back jobs whose lease expired.
	Reap(ctx context.Context) ([]domain.Reaped, error)
}

// ERP sends one order. Errors are *domain.DispatchError.
type ERP interface {
	Send(ctx context.Context, c domain.Claim) (response []byte, err error)
}

// Recorder counts what happens to jobs. A nil Recorder counts nothing.
type Recorder interface {
	Enqueued(tenant string)
	Dispatched(tenant string)
	Succeeded(tenant string, age time.Duration)
	Retried(tenant string)
	Failed(tenant string)
	DeadLettered(tenant string)
}

type noRecorder struct{}

func (noRecorder) Enqueued(string)                 {}
func (noRecorder) Dispatched(string)               {}
func (noRecorder) Succeeded(string, time.Duration) {}
func (noRecorder) Retried(string)                  {}
func (noRecorder) Failed(string)                   {}
func (noRecorder) DeadLettered(string)             {}

func orNop(r Recorder) Recorder {
	if r == nil {
		return noRecorder{}
	}
	return r
}
