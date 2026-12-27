// Package usecase holds what the service does, independent of HTTP and SQL.
package usecase

import (
	"context"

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
