package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"order-sync/internal/domain"
)

// Stats counts unfinished jobs, and orders that missed their deadline. Both
// queries stay cheap however many jobs have succeeded.
//
// The age of a replayed job counts from its replay, or every replay of an old
// order would look like a stalled queue. Its deadline does not: a replay cannot
// undo that the order was late.
func (q Queue) Stats(ctx context.Context) (domain.QueueStats, error) {
	stats := domain.QueueStats{Jobs: map[domain.Status]int{}}
	rows, err := q.Pool.Query(ctx, `
		SELECT status, count(*), extract(epoch FROM now() - min(COALESCE(replayed_at, created_at)))::float8
		FROM sync_jobs WHERE status <> 'succeeded' GROUP BY status`)
	if err != nil {
		return stats, fmt.Errorf("queue stats: %w", err)
	}
	var (
		status  domain.Status
		count   int
		seconds float64
	)
	_, err = pgx.ForEachRow(rows, []any{&status, &count, &seconds}, func() error {
		stats.Jobs[status] = count
		if status == domain.StatusPending || status == domain.StatusInFlight {
			stats.OldestAge = max(stats.OldestAge, time.Duration(seconds*float64(time.Second)))
		}
		return nil
	})
	if err != nil {
		return stats, fmt.Errorf("queue stats: %w", err)
	}

	// Nothing touches a job after it succeeded, so updated_at is when it did.
	err = q.Pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE status <> 'succeeded' OR updated_at > created_at + $1::interval)
		FROM sync_jobs WHERE created_at > now() - $1::interval - $2::interval AND created_at <= now() - $1::interval`,
		domain.SyncTarget, domain.SyncWindow).Scan(&stats.Due, &stats.Late)
	if err != nil {
		return stats, fmt.Errorf("late orders: %w", err)
	}
	return stats, nil
}
