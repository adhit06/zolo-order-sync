package usecase

import (
	"context"
	"errors"

	"order-sync/internal/domain"
)

// Sync handles the order taker's side: submit an order and watch it.
type Sync struct {
	Orders OrderRepo
	Jobs   JobRepo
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
	if _, err := s.Jobs.Enqueue(ctx, order); err != nil {
		return domain.Job{}, err
	}
	return s.Jobs.Get(ctx, orderID)
}
