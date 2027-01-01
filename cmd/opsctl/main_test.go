package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/testsupport"
	"order-sync/internal/usecase"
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

// seen takes the code out of what a command printed.
func (c console) seen(args ...string) string {
	c.t.Helper()
	m := regexp.MustCompile(`--seen ([0-9a-f]+)`).FindStringSubmatch(c.ok("--seen", args...))
	if m == nil {
		c.t.Fatal("no code printed")
	}
	return m[1]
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
	maybe, dead := c.seen("inspect", "maybe"), c.seen("replay", "dead")
	c.ok("an attempt is under way", "inspect", "in_flight")
	c.ok("Dry run", "replay", "dead")
	c.ok("Dry run", "replay", "maybe", "--erp-checked", "--seen", maybe)
	c.ok("1 jobs would be sent", "replay", "--tenant", "tenant_alpha")
	c.ok("Dry run", "mark-synced", "maybe", "--erp-reference", "ERP-1")

	yes := []string{"--execute", "--by", "ana", "--seen", "0123456789"} // a code of something else
	for _, s := range []string{"pending", "in_flight", "succeeded"} {
		c.refused("only dead and failed", append([]string{"replay", s, "--erp-checked"}, yes...)...)
		c.refused("only dead and failed", append([]string{"mark-synced", s, "--erp-reference", "R"}, yes...)...)
	}
	c.refused("may already have", append([]string{"replay", "maybe"}, yes...)...)
	c.refused("needs --by", "replay", "dead", "--execute")
	c.refused("needs --seen", "replay", "dead", "--execute", "--by", "ana")
	c.refused("needs --seen", "replay", "--tenant", "tenant_alpha", "--execute", "--by", "ana")
	c.refused("needs --seen", "replay", "maybe", "--erp-checked")
	c.refused("needs --seen", "mark-synced", "maybe", "--erp-reference", "R", "--execute", "--by", "ana")
	c.refused("may already have", "replay", "maybe", "--seen", maybe, "--execute", "--by", "ana")
	c.refused("changed in the meantime", append([]string{"replay", "dead"}, yes...)...)
	c.refused("changed in the meantime", "replay", "maybe", "--erp-checked", "--seen", dead)
	c.refused("changed in the meantime", append([]string{"replay", "--tenant", "tenant_alpha"}, yes...)...)
	c.refused("changed in the meantime", append([]string{"mark-synced", "maybe", "--erp-reference", "R"}, yes...)...)
	c.refused("one order at a time", append([]string{"replay", "--tenant", "tenant_alpha", "--erp-checked"}, yes...)...)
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

	c.ok("queued again", "replay", "dead", "--execute", "--by", "ana", "--seen", c.seen("replay", "dead"))
	c.ok("queued again", "replay", "--execute", "--by=ana", "--seen", c.seen("inspect", "maybe"), "--erp-checked", "maybe") // flags first
	for _, id := range []string{"dead", "maybe"} {
		if got := c.status(id); got != "pending 0 ana" {
			t.Errorf("%s is %q", id, got)
		}
		c.ok("was: ERP answered 500", "inspect", id) // the old error is not lost
	}
	c.refused("only dead and failed", "replay", "dead", "--execute", "--by", "ben", "--seen", "0123456789")

	c.ok("closed as ERP-9", "mark-synced", "booked", "--erp-reference", "ERP-9", "--execute", "--by", "ana", "--seen", c.seen("inspect", "booked"))
	c.ok("ERP-9", "inspect", "booked")
	if got := c.status("booked"); !strings.HasPrefix(got, "succeeded") {
		t.Errorf("booked is %q", got)
	}
}

// Ana looks in the ERP and does not find the order. Before she acts, Ben replays
// it, the ERP books it without answering, and the job is dead again. It looks
// the same as before, but a replay would now book the order twice.
func TestALookInTheERPExpires(t *testing.T) {
	c := newConsole(t)
	c.job("maybe", "dead", true)
	ana := c.seen("inspect", "maybe")
	c.ok("queued again", "replay", "maybe", "--erp-checked", "--seen", c.seen("inspect", "maybe"), "--execute", "--by", "ben")
	if _, err := c.pool.Exec(t.Context(), `UPDATE sync_jobs SET status = 'dead', erp_outcome_unknown = true, updated_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	c.refused("changed in the meantime", "replay", "maybe", "--erp-checked", "--seen", ana) // or it would print a fresh code
	c.refused("changed in the meantime", "replay", "maybe", "--erp-checked", "--seen", ana, "--execute", "--by", "ana")
	c.refused("changed in the meantime", "mark-synced", "maybe", "--erp-reference", "R", "--seen", ana)
	c.refused("changed in the meantime", "mark-synced", "maybe", "--erp-reference", "R", "--seen", ana, "--execute", "--by", "ana")
}

// A round that fails again must not keep the other jobs from their turn.
func TestBulkReplayReachesEveryJob(t *testing.T) {
	c := newConsole(t)
	testsupport.LoadJobs(t, c.pool, 0, usecase.BulkLimit+20)
	if _, err := c.pool.Exec(t.Context(), `UPDATE sync_jobs SET status = 'dead', last_error = 'down', erp_outcome_unknown = false`); err != nil {
		t.Fatal(err)
	}
	round := func(want string) {
		t.Helper()
		c.ok(want, "replay", "--error", "down", "--execute", "--by", "ana", "--seen", c.seen("replay", "--error", "down"))
		if _, err := c.pool.Exec(t.Context(), `UPDATE sync_jobs SET status = 'dead', last_error = 'down', updated_at = clock_timestamp()
			WHERE status = 'pending'`); err != nil {
			t.Fatal(err)
		}
	}
	round("20 more jobs for a next round")
	round("100 jobs are queued again")
	var never int
	if err := c.pool.QueryRow(t.Context(), `SELECT count(*) FROM sync_jobs WHERE replayed_at IS NULL`).Scan(&never); err != nil || never != 0 {
		t.Errorf("%d jobs never got a turn, %v", never, err)
	}
}

// Orders that are not valid are never sent, so they stay at the head of the line.
func TestBulkReplayGetsPastInvalidOrders(t *testing.T) {
	c := newConsole(t)
	testsupport.LoadJobs(t, c.pool, 0, usecase.BulkLimit+20)
	if _, err := c.pool.Exec(t.Context(), `UPDATE sync_jobs SET status = 'dead', last_error = 'down', erp_outcome_unknown = false;
		UPDATE orders SET payload = payload || '{"items": []}' WHERE order_id IN (SELECT order_id FROM sync_jobs ORDER BY id LIMIT 105)`); err != nil {
		t.Fatal(err)
	}
	if out := c.ok("15 jobs would be sent", "replay", "--error", "down"); strings.Contains(out, "next round") {
		t.Errorf("nothing is left for a next round:\n%s", out)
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
	out := c.ok("3 jobs would be sent", "replay", "--error", "answered 500")
	for _, want := range []string{"broken  the order itself is not valid", "1 jobs the ERP may already have"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	c.ok("3 jobs are queued again", "replay", "--error", "answered 500", "--seen", c.seen("replay", "--error", "answered 500"), "--execute", "--by", "ana")
	for id, want := range map[string]string{"dead_0": "pending 0 ana", "dead_2": "pending 0 ana", "maybe": "dead 3 -", "broken": "failed 3 -"} {
		if got := c.status(id); got != want {
			t.Errorf("%s is %q, want %q", id, got, want)
		}
	}
}

// The operator saw the order in a dry run. If it is another one by now, say so.
func TestReplaySaysThatTheOrderChanged(t *testing.T) {
	c := newConsole(t)
	c.job("one", "dead", false)
	c.job("many", "dead", false)
	one, many := c.seen("replay", "one"), "" // before the change
	if _, err := c.pool.Exec(t.Context(), `UPDATE orders SET payload = payload || '{"currency": "SGD"}'`); err != nil {
		t.Fatal(err)
	}
	c.ok("changed since it was submitted", "replay", "one", "--seen", one, "--execute", "--by", "ana")
	many = c.seen("replay", "--error", "answered 500")
	c.ok("many  dead  the ERP is having problems  (order changed)", "replay", "--error", "answered 500")
	c.ok("order changed  many", "replay", "--error", "answered 500", "--seen", many, "--execute", "--by", "ana")
}

// A session that holds a lock on the queue, and the one that waits for it.
func TestBlockersNamesWhoHoldsTheLock(t *testing.T) {
	c := newConsole(t)
	c.ok("No transaction has been open", "blockers")
	c.job("one", "dead", false)
	ctx := t.Context()
	holder, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `LOCK TABLE sync_jobs`); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() {
		_, err := c.pool.Exec(ctx, `UPDATE sync_jobs SET updated_at = now()`)
		waiting <- err
	}()
	var out string
	for range 50 {
		if out = c.ok("LOCK TABLE sync_jobs", "blockers", "--min", "0s"); strings.Contains(out, "UPDATE sync_jobs") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	holderPID := fmt.Sprint(holder.Conn().PgConn().PID())
	row := regexp.MustCompile(`(?m)^\d+ +\S+ +` + holderPID + ` .*UPDATE sync_jobs`)
	if !row.MatchString(out) {
		t.Errorf("no row says that the update waits for %s:\n%s", holderPID, out)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; err != nil {
		t.Fatal(err)
	}
}
