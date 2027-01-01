package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/testsupport"
)

// console runs commands against one database, as an operator would.
type console struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func newConsole(t *testing.T) console {
	t.Helper()
	pool, dbURL := testsupport.NewDB(t)
	t.Setenv("DATABASE_URL", dbURL)
	return console{t, pool}
}

// job stores a job in a given state.
func (c console) job(id, status string, unknown bool) {
	c.t.Helper()
	testsupport.AddOrder(c.t, c.pool, id)
	_, err := c.pool.Exec(c.t.Context(), `
		INSERT INTO sync_jobs (order_id, tenant_id, payload, status, attempts, max_attempts, last_error, error_detail, erp_outcome_unknown,
			lease_token, lease_until)
		SELECT order_id, tenant_id, payload, $2, 3, 3, 'the ERP is having problems', 'ERP answered 500', $3,
			CASE WHEN $2 = 'in_flight' THEN gen_random_uuid() END, CASE WHEN $2 = 'in_flight' THEN now() + interval '1 hour' END
		FROM orders WHERE order_id = $1`, id, status, unknown)
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c console) ok(want string, args ...string) string {
	c.t.Helper()
	var out strings.Builder
	if err := run(c.t.Context(), args, &out); err != nil || !strings.Contains(out.String(), want) {
		c.t.Errorf("opsctl %v: %v, want %q in:\n%s", args, err, want, out.String())
	}
	return out.String()
}

func (c console) refused(want string, args ...string) {
	c.t.Helper()
	var out strings.Builder
	if err := run(c.t.Context(), args, &out); err == nil || !strings.Contains(err.Error(), want) {
		c.t.Errorf("opsctl %v: %v, want an error with %q\n%s", args, err, want, out.String())
	}
}

// state is everything stored about all jobs: a dry run must not change a byte.
func (c console) state() string {
	c.t.Helper()
	var s string
	if err := c.pool.QueryRow(c.t.Context(), `SELECT string_agg(j::text, E'\n' ORDER BY id) FROM sync_jobs j`).Scan(&s); err != nil {
		c.t.Fatal(err)
	}
	return s
}

func (c console) status(id string) string {
	c.t.Helper()
	var s string
	if err := c.pool.QueryRow(c.t.Context(), `SELECT status || ' ' || attempts || ' ' || COALESCE(replayed_by, '-')
		FROM sync_jobs WHERE order_id = $1`, id).Scan(&s); err != nil {
		c.t.Fatal(err)
	}
	return s
}

func TestDryRunsAndRefusalsChangeNothing(t *testing.T) {
	c := newConsole(t)
	c.job("dead", "dead", false)
	c.job("maybe", "dead", true)
	for _, s := range []string{"pending", "in_flight", "succeeded"} {
		c.job(s, s, false)
	}
	before := c.state()

	c.ok("dead", "queue-stats")
	c.ok("Next: opsctl replay dead", "inspect", "dead")
	c.ok("mark-synced maybe --erp-reference", "inspect", "maybe")
	c.ok("Dry run", "replay", "dead")
	c.ok("Dry run", "replay", "maybe", "--erp-checked")
	c.ok("--expect 1 --execute", "replay", "--tenant", "tenant_alpha")
	c.ok("Dry run", "mark-synced", "maybe", "--erp-reference", "ERP-1")

	yes := []string{"--execute", "--by", "ana"}
	for _, s := range []string{"pending", "in_flight", "succeeded"} {
		c.refused("only dead and failed", append([]string{"replay", s, "--erp-checked"}, yes...)...)
		c.refused("only dead and failed", append([]string{"mark-synced", s, "--erp-reference", "R"}, yes...)...)
	}
	c.refused("may already have", append([]string{"replay", "maybe"}, yes...)...)
	c.refused("needs --by", "replay", "dead", "--execute")
	c.refused("needs --expect", append([]string{"replay", "--tenant", "tenant_alpha"}, yes...)...)
	c.refused("1 jobs match now, not 2", append([]string{"replay", "--tenant", "tenant_alpha", "--expect", "2"}, yes...)...)
	c.refused("one order at a time", append([]string{"replay", "--tenant", "tenant_alpha", "--expect", "1", "--erp-checked"}, yes...)...)
	c.refused("either an order id", append([]string{"replay", "dead", "--tenant", "tenant_alpha"}, yes...)...)
	c.refused("either an order id", append([]string{"replay"}, yes...)...)
	c.refused("needs --erp-reference", append([]string{"mark-synced", "maybe"}, yes...)...)
	c.refused("not been submitted", "inspect", "nope")
	c.refused("unknown command", "reply", "dead")
	c.refused("not defined", "replay", "dead", "--exceute")

	if after := c.state(); after != before {
		t.Errorf("something changed:\n%s\n\n%s", before, after)
	}
}

func TestReplayAndMarkSynced(t *testing.T) {
	c := newConsole(t)
	c.job("dead", "dead", false)
	c.job("maybe", "dead", true)
	c.job("booked", "failed", true)

	c.ok("queued again", "replay", "dead", "--execute", "--by", "ana")
	c.ok("queued again", "replay", "--execute", "--by=ana", "--erp-checked", "maybe") // flags first
	for _, id := range []string{"dead", "maybe"} {
		if got := c.status(id); got != "pending 0 ana" {
			t.Errorf("%s is %q", id, got)
		}
		c.ok("was: ERP answered 500", "inspect", id) // the old error is not lost
	}
	c.refused("only dead and failed", "replay", "dead", "--execute", "--by", "ben")

	c.ok("closed as ERP-9", "mark-synced", "booked", "--erp-reference", "ERP-9", "--execute", "--by", "ana")
	c.ok("ERP-9", "inspect", "booked")
	if got := c.status("booked"); !strings.HasPrefix(got, "succeeded") {
		t.Errorf("booked is %q", got)
	}
}

func TestBulkReplay(t *testing.T) {
	c := newConsole(t)
	for i := range 3 {
		c.job(fmt.Sprintf("dead_%d", i), "dead", false)
	}
	c.job("maybe", "dead", true)
	c.job("broken", "failed", false)
	if _, err := c.pool.Exec(context.Background(), `UPDATE orders SET payload = payload || '{"items": []}' WHERE order_id = 'broken'`); err != nil {
		t.Fatal(err)
	}

	c.ok("0 jobs would be sent", "replay", "--error", "100%") // text, not a pattern
	out := c.ok("--expect 3 --execute", "replay", "--error", "answered 500")
	for _, want := range []string{"broken  the order itself is not valid", "1 jobs the ERP may already have"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	c.ok("3 jobs are queued again", "replay", "--error", "answered 500", "--expect", "3", "--execute", "--by", "ana")
	for id, want := range map[string]string{"dead_0": "pending 0 ana", "dead_2": "pending 0 ana", "maybe": "dead 3 -", "broken": "failed 3 -"} {
		if got := c.status(id); got != want {
			t.Errorf("%s is %q, want %q", id, got, want)
		}
	}
}
