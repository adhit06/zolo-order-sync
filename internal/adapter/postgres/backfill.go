package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// BackfillERPReference copies the reference out of stored ERP answers for jobs
// finished by workers that did not write the column. It walks the table by id
// in batches, each its own transaction, so no lock is held for long and it can
// be stopped and run again at any time. It stops at the newest job that existed
// when it began: later ones are written by workers that fill the column, and
// chasing them would never end while orders keep arriving.
func BackfillERPReference(ctx context.Context, pool *pgxpool.Pool, batchSize int) (int64, error) {
	var lastID, total, endID int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM sync_jobs`).Scan(&endID); err != nil {
		return 0, fmt.Errorf("backfill: %w", err)
	}
	for {
		var maxID *int64 // NULL once there are no rows left
		var updated int64
		err := pool.QueryRow(ctx, `
			WITH batch AS (
				SELECT id FROM sync_jobs WHERE id > $1 AND id <= $3 ORDER BY id LIMIT $2
			), filled AS (
				UPDATE sync_jobs j SET erp_reference = j.erp_response->>'erp_reference'
				FROM batch
				WHERE j.id = batch.id AND j.erp_reference = '' AND j.erp_response->>'erp_reference' <> ''
				RETURNING 1
			)
			SELECT (SELECT max(id) FROM batch), (SELECT count(*) FROM filled)`,
			lastID, batchSize, endID).Scan(&maxID, &updated)
		if err != nil {
			return total, fmt.Errorf("backfill after id %d: %w", lastID, err)
		}
		total += updated
		if maxID == nil {
			return total, nil
		}
		lastID = *maxID
	}
}
