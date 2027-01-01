package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/domain"
)

// Queue is the worker side of sync_jobs. All times come from the database
// clock, so replicas with skewed clocks agree on when a lease expires.
type Queue struct{ Pool *pgxpool.Pool }

// claimSQL: SKIP LOCKED makes a second worker pass over rows another one is
// claiming instead of waiting for them. attempts is counted here, not on
// failure, so a job that kills its worker still uses up its budget.
const claimSQL = `
WITH next AS MATERIALIZED (
	SELECT id FROM sync_jobs
	WHERE status = 'pending' AND run_after <= now() AND attempts < max_attempts
	ORDER BY run_after, id
	LIMIT $1
	FOR UPDATE SKIP LOCKED
)
UPDATE sync_jobs j SET
	status      = 'in_flight',
	attempts    = j.attempts + 1,
	lease_token = gen_random_uuid(),
	lease_until = now() + make_interval(secs => $2),
	lease_owner = $3,
	updated_at  = now()
FROM next
WHERE j.id = next.id
RETURNING j.id, j.order_id, j.tenant_id, j.payload, j.attempts, j.max_attempts, j.lease_token::text,
	COALESCE(j.trace_context, ''), COALESCE(j.replayed_at, j.created_at)`

func (q Queue) Claim(ctx context.Context, owner string, n int, lease time.Duration) ([]domain.Claim, error) {
	rows, err := q.Pool.Query(ctx, claimSQL, n, lease.Seconds(), owner)
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Claim, error) {
		var c domain.Claim
		err := row.Scan(&c.JobID, &c.OrderID, &c.TenantID, &c.Payload, &c.Attempts, &c.MaxAttempts, &c.LeaseToken, &c.TraceContext, &c.QueuedAt)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	return claims, nil
}

// finish runs an update fenced by the lease token. $1 is the job id and $2 the
// token; matching no row means the lease was taken away.
func (q Queue) finish(ctx context.Context, c domain.Claim, set string, args ...any) (domain.Status, error) {
	var status domain.Status
	err := q.Pool.QueryRow(ctx, `UPDATE sync_jobs SET `+set+`,
			lease_token = NULL, lease_until = NULL, lease_owner = NULL, updated_at = now()
		WHERE id = $1 AND lease_token = $2::uuid
		RETURNING status`,
		append([]any{c.JobID, c.LeaseToken}, args...)...,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrLeaseLost
	}
	if err != nil {
		return "", fmt.Errorf("update job: %w", err)
	}
	return status, nil
}

// Succeed keeps what the ERP answered. If Postgres cannot store the answer, it
// records the success without it: that the ERP has the order matters more.
func (q Queue) Succeed(ctx context.Context, c domain.Claim, erpResponse []byte) error {
	var response any // NULL when the ERP gave nothing readable
	if erpResponse != nil {
		response = string(erpResponse)
	}
	err := q.succeed(ctx, c, response)
	var pgErr *pgconn.PgError
	if response != nil && errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, dataException) {
		slog.WarnContext(ctx, "could not store the ERP answer", "order_id", c.OrderID, "error", err)
		err = q.succeed(ctx, c, nil)
	}
	return err
}

// dataException is the SQLSTATE class for values a type cannot hold.
const dataException = "22"

func (q Queue) succeed(ctx context.Context, c domain.Claim, response any) error {
	_, err := q.finish(ctx, c,
		`status = 'succeeded', erp_response = $3::jsonb, last_error = NULL, error_detail = NULL,
		erp_reference = COALESCE($3::jsonb->>'erp_reference', '')`,
		response)
	return err
}

// clean makes outside text storable: Postgres rejects NUL and invalid UTF-8,
// and a rejected write would leave the job in flight until it is sent again.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "")
}

// An unknown outcome sticks to the job: a later attempt that clearly failed says
// nothing about an earlier one that may have been booked.
func (q Queue) Retry(ctx context.Context, c domain.Claim, delay time.Duration, failure *domain.DispatchError) (domain.Status, error) {
	return q.finish(ctx, c, `
		status = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'pending' END,
		run_after = now() + make_interval(secs => $3),
		last_error = $4, error_detail = $5, erp_outcome_unknown = erp_outcome_unknown OR $6`,
		delay.Seconds(), clean(failure.Public), clean(failure.Detail.Error()), failure.OutcomeUnknown)
}

func (q Queue) Fail(ctx context.Context, c domain.Claim, failure *domain.DispatchError) error {
	_, err := q.finish(ctx, c, `
		status = 'failed', last_error = $3, error_detail = $4, erp_outcome_unknown = erp_outcome_unknown OR $5`,
		clean(failure.Public), clean(failure.Detail.Error()), failure.OutcomeUnknown)
	return err
}

func (q Queue) Release(ctx context.Context, c domain.Claim, outcomeUnknown bool) error {
	_, err := q.finish(ctx, c, `
		status = 'pending', attempts = attempts - 1, run_after = now(),
		erp_outcome_unknown = erp_outcome_unknown OR $3`, outcomeUnknown)
	return err
}

// Reap returns expired jobs to the queue. Without the max_attempts check, a
// job that crashes its worker every time would loop forever.
func (q Queue) Reap(ctx context.Context) ([]domain.Reaped, error) {
	rows, err := q.Pool.Query(ctx, `
		UPDATE sync_jobs SET
			status = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'pending' END,
			run_after = now(),
			last_error = 'the sync was interrupted before the ERP answered',
			error_detail = 'lease expired, owner ' || COALESCE(lease_owner, 'unknown'),
			lease_token = NULL, lease_until = NULL, lease_owner = NULL,
			erp_outcome_unknown = true,
			updated_at = now()
		WHERE status = 'in_flight' AND lease_until < now()
		RETURNING order_id, tenant_id, status, attempts, COALESCE(trace_context, '')`)
	if err != nil {
		return nil, fmt.Errorf("reap: %w", err)
	}
	reaped, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Reaped])
	if err != nil {
		return nil, fmt.Errorf("reap: %w", err)
	}
	return reaped, nil
}
