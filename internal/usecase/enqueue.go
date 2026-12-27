package usecase

import (
	"context"
	"errors"
	"log/slog"

	"order-sync/internal/domain"
)

// Sync handles the order taker's side: submit an order and watch it.
type Sync struct {
	Orders  OrderRepo
	Jobs    JobRepo
	Metrics Recorder
}

// Enqueue queues the order. Calling it again returns the existing job
// unchanged: replaying a failed job is an operator action, not a double click.
func (s Sync) Enqueue(ctx context.Context, orderID string) (domain.Job, error) {
	// Already submitted: answer from the job, even if the order changed since.
	job, err := s.Jobs.Get(ctx, orderID)
	if !errors.Is(err, domain.ErrJobNotFound) {
		return job, err
	}

	order, err := s.Orders.Get(ctx, orderID)
	if err != nil {
		return domain.Job{}, err
	}
	if err := order.CheckSyncable(); err != nil {
		return domain.Job{}, err
	}
	// Two requests can both reach this line. The repository settles the race.
	created, err := s.Jobs.Enqueue(ctx, order)
	if err != nil {
		return domain.Job{}, err
	}
	if created {
		orNop(s.Metrics).Enqueued(order.TenantID)
		slog.InfoContext(ctx, "order enqueued", "order_id", orderID, "tenant_id", order.TenantID)
	}
	return s.Jobs.Get(ctx, orderID)
}
