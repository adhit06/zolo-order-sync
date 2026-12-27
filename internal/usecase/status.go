package usecase

import (
	"context"

	"order-sync/internal/domain"
)

// Status returns the sync state of an order.
func (s Sync) Status(ctx context.Context, orderID string) (domain.Job, error) {
	return s.Jobs.Get(ctx, orderID)
}
