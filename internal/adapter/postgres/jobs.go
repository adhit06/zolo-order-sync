package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/domain"
)

// Jobs is the queue.
type Jobs struct{ Pool *pgxpool.Pool }

// Enqueue relies on UNIQUE (order_id). Under concurrent calls exactly one
// INSERT wins; the others wait for it to commit and then do nothing. A
// check-then-insert in Go would let two requests both pass the check.
func (j Jobs) Enqueue(ctx context.Context, o domain.OrderRecord) (bool, error) {
	ctx, span := startSpan(ctx, "db enqueue job")
	defer span.End()
	tag, err := j.Pool.Exec(ctx, `
		INSERT INTO sync_jobs (order_id, tenant_id, payload, trace_context, max_attempts)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5)
		ON CONFLICT (order_id) DO NOTHING`,
		o.ID, o.TenantID, o.Payload, traceparent(ctx), domain.MaxAttempts)
	if err != nil {
		return false, fmt.Errorf("enqueue: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (j Jobs) Get(ctx context.Context, orderID string) (domain.Job, error) {
	job := domain.Job{OrderID: orderID}
	err := j.Pool.QueryRow(ctx, `
		SELECT tenant_id, status, attempts, max_attempts, COALESCE(last_error, ''), updated_at
		FROM sync_jobs WHERE order_id = $1`, orderID,
	).Scan(&job.TenantID, &job.Status, &job.Attempts, &job.MaxAttempts, &job.LastError, &job.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Job{}, domain.ErrJobNotFound
	}
	if err != nil {
		return domain.Job{}, fmt.Errorf("get job: %w", err)
	}
	return job, nil
}
