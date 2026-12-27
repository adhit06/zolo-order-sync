package postgres_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

// `make explain` writes the plan of the claim query on a large table.
func TestExplainClaim(t *testing.T) {
	out := os.Getenv("EXPLAIN_OUT")
	if out == "" {
		t.Skip("run with make explain")
	}
	ctx := context.Background()
	pool, _ := testsupport.NewDB(t)
	testsupport.LoadJobs(t, pool, 100_000, 1_000)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) // ANALYZE really runs the update: undo it
	rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+postgres.ClaimSQL,
		pgx.QueryExecModeSimpleProtocol, 4, 30.0, "explain")
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "sync_jobs_claim_idx") {
		t.Errorf("the claim query no longer uses its index:\n%s", plan)
	}
	header := fmt.Sprintf("Claim query with 100,000 finished and 1,000 pending jobs (make explain).\n%s\n\n", postgres.ClaimSQL)
	if err := os.WriteFile(out, []byte(header+plan+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
