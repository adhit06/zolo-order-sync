package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

// Ops is the operator's side of sync_jobs.
type Ops struct{ Pool *pgxpool.Pool }

const selectDetail = `
	SELECT order_id, tenant_id, status, attempts, max_attempts, COALESCE(last_error, ''), updated_at,
		COALESCE(error_detail, ''), COALESCE(trace_context, ''), erp_reference, erp_outcome_unknown, payload,
		created_at, run_after, COALESCE(lease_owner, ''), lease_until, replayed_at, COALESCE(replayed_by, '')
	FROM sync_jobs `

func scanDetail(row pgx.CollectableRow) (domain.JobDetail, error) {
	var d domain.JobDetail
	var traceContext string
	err := row.Scan(&d.OrderID, &d.TenantID, &d.Status, &d.Attempts, &d.MaxAttempts, &d.LastError, &d.UpdatedAt,
		&d.ErrorDetail, &traceContext, &d.ERPReference, &d.OutcomeUnknown, &d.Payload,
		&d.CreatedAt, &d.RunAfter, &d.LeaseOwner, &d.LeaseUntil, &d.ReplayedAt, &d.ReplayedBy)
	d.TraceID = domain.TraceIDOf(traceContext)
	return d, err
}

func (o Ops) Inspect(ctx context.Context, orderID string) (domain.JobDetail, error) {
	rows, err := o.Pool.Query(ctx, selectDetail+`WHERE order_id = $1`, orderID)
	if err != nil {
		return domain.JobDetail{}, fmt.Errorf("inspect: %w", err)
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDetail)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.JobDetail{}, domain.ErrJobNotFound
	}
	if err != nil {
		return domain.JobDetail{}, fmt.Errorf("inspect: %w", err)
	}
	return d, nil
}

func (o Ops) Overview(ctx context.Context) (domain.QueueOverview, error) {
	var v domain.QueueOverview
	var err error
	if v.QueueStats, err = Queue(o).Stats(ctx); err != nil {
		return v, err
	}
	if err := o.Pool.QueryRow(ctx, `SELECT count(*) FROM sync_jobs
		WHERE status = 'in_flight' AND lease_until < now()`).Scan(&v.ExpiredLeases); err != nil {
		return v, fmt.Errorf("expired leases: %w", err)
	}
	rows, err := o.Pool.Query(ctx, `
		SELECT tenant_id, status, COALESCE(last_error, ''), count(*), count(*) FILTER (WHERE erp_outcome_unknown)
		FROM sync_jobs WHERE status IN ('dead', 'failed')
		GROUP BY 1, 2, 3 ORDER BY count(*) DESC, 1, 2, 3 LIMIT 20`)
	if err != nil {
		return v, fmt.Errorf("failures: %w", err)
	}
	if v.Failures, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.FailureGroup]); err != nil {
		return v, fmt.Errorf("failures: %w", err)
	}
	return v, nil
}

// strpos, not LIKE: an operator pastes error text, which may hold % or _.
const replayable = `WHERE status IN ('dead', 'failed')
	AND ($1 = '' OR tenant_id = $1)
	AND ($2 = '' OR strpos(COALESCE(last_error, ''), $2) > 0 OR strpos(COALESCE(error_detail, ''), $2) > 0) `

func (o Ops) FindReplayable(ctx context.Context, f domain.ReplayFilter, after *domain.JobDetail, limit int) ([]domain.JobDetail, usecase.LeftOut, error) {
	var left usecase.LeftOut
	// NULL compares as "not after", so the first page asks for it separately.
	var afterTime *time.Time
	var afterID string
	if after != nil {
		afterTime, afterID = &after.UpdatedAt, after.OrderID
	}
	const isAfter = `($3::timestamptz IS NULL OR (updated_at, order_id) > ($3, $4::text))`
	rows, err := o.Pool.Query(ctx, selectDetail+replayable+`AND NOT erp_outcome_unknown AND `+isAfter+`
		ORDER BY updated_at, order_id LIMIT $5`, f.TenantID, f.Error, afterTime, afterID, limit)
	if err != nil {
		return nil, left, fmt.Errorf("find jobs: %w", err)
	}
	jobs, err := pgx.CollectRows(rows, scanDetail)
	if err != nil {
		return nil, left, fmt.Errorf("find jobs: %w", err)
	}
	var known int
	if err := o.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE erp_outcome_unknown), 
			count(*) FILTER (WHERE NOT erp_outcome_unknown AND `+isAfter+`)
		FROM sync_jobs `+replayable, f.TenantID, f.Error, afterTime, afterID).Scan(&left.Unknown, &known); err != nil {
		return nil, left, fmt.Errorf("find jobs: %w", err)
	}
	left.OverLimit = max(0, known-len(jobs))
	return jobs, left, nil
}

// decide updates a job only if it is still exactly as the operator saw it. Two
// operators, or one who pressed twice, cannot both succeed.
func (o Ops) decide(ctx context.Context, job domain.JobDetail, set string, args ...any) error {
	tag, err := o.Pool.Exec(ctx, `UPDATE sync_jobs SET `+set+`, updated_at = now()
		WHERE order_id = $1 AND updated_at = $2 AND status IN ('dead', 'failed')`,
		append([]any{job.OrderID, job.UpdatedAt}, args...)...)
	if err != nil {
		return fmt.Errorf("update job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrJobChanged
	}
	return nil
}

// The last error stays readable in error_detail until the next outcome.
func (o Ops) Replay(ctx context.Context, job domain.JobDetail, payload json.RawMessage, by string) error {
	return o.decide(ctx, job, `
		status = 'pending', payload = $3, attempts = 0, max_attempts = $4, run_after = now(),
		last_error = NULL, error_detail = left('replayed by ' || $5::text || ', was: ' || COALESCE(error_detail, ''), 2000),
		erp_outcome_unknown = false, replayed_at = now(), replayed_by = $5::text`,
		payload, domain.MaxAttempts, clean(by))
}

func (o Ops) MarkSynced(ctx context.Context, job domain.JobDetail, erpReference, by string) error {
	return o.decide(ctx, job, `
		status = 'succeeded', erp_reference = $3, erp_outcome_unknown = false, last_error = NULL,
		error_detail = left('found in the ERP by ' || $4::text || ', was: ' || COALESCE(error_detail, ''), 2000)`,
		clean(erpReference), clean(by))
}

func (o Ops) Blockers(ctx context.Context, openFor time.Duration) ([]domain.Session, error) {
	rows, err := o.Pool.Query(ctx, `
		WITH s AS MATERIALIZED (
			SELECT pid, clock_timestamp() - xact_start AS open_for, pg_blocking_pids(pid) AS waits_for,
				COALESCE(state, '') AS state, left(regexp_replace(query, '\s+', ' ', 'g'), 80) AS query
			FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND xact_start IS NOT NULL
		)
		SELECT pid, open_for, waits_for, state, query FROM s
		WHERE open_for >= $1::interval OR cardinality(waits_for) > 0 OR pid IN (SELECT unnest(waits_for) FROM s)
		ORDER BY open_for DESC LIMIT 20`, openFor)
	if err != nil {
		return nil, fmt.Errorf("blockers: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Session])
	if err != nil {
		return nil, fmt.Errorf("blockers: %w", err)
	}
	return sessions, nil
}
