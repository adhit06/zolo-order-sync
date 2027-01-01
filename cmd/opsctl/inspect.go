package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
)

func queueStats(ctx context.Context, args []string, out io.Writer) error {
	if _, err := parse(flag.NewFlagSet("queue-stats", flag.ContinueOnError), args, 0, 0); err != nil {
		return err
	}
	pool, err := connect(ctx, postgres.NewReadOnlyPool)
	if err != nil {
		return err
	}
	defer pool.Close()
	v, err := newOps(pool).Jobs.Overview(ctx)
	if err != nil {
		return err
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, s := range []domain.Status{domain.StatusPending, domain.StatusInFlight, domain.StatusFailed, domain.StatusDead} {
		fmt.Fprintf(w, "%s\t%d\n", s, v.Jobs[s])
	}
	fmt.Fprintf(w, "oldest waiting\t%s\n", v.OldestAge.Round(time.Second))
	fmt.Fprintf(w, "expired leases\t%d\n", v.ExpiredLeases)
	fmt.Fprintf(w, "late orders\t%d of the %d that were due in the last %.0f minutes\n", v.Late, v.Due, domain.SyncWindow.Minutes())
	if len(v.Failures) > 0 {
		fmt.Fprintln(w, "\nJOBS\tMAYBE IN ERP\tSTATUS\tTENANT\tREASON")
		for _, f := range v.Failures {
			fmt.Fprintf(w, "%d\t%d\t%s\t%s\t%s\n", f.Jobs, f.Unknown, f.Status, f.TenantID, f.Reason)
		}
	}
	if v.ExpiredLeases > 0 {
		fmt.Fprintln(w, "\nExpired leases that stay mean no worker is running: they are taken back within seconds.")
	}
	return w.Flush()
}

func inspect(ctx context.Context, args []string, out io.Writer) error {
	ids, err := parse(flag.NewFlagSet("inspect", flag.ContinueOnError), args, 1, 1)
	if err != nil {
		return err
	}
	pool, err := connect(ctx, postgres.NewReadOnlyPool)
	if err != nil {
		return err
	}
	defer pool.Close()
	job, err := newOps(pool).Jobs.Inspect(ctx, ids[0])
	if err != nil {
		return err
	}
	return printJob(out, job)
}

func printJob(out io.Writer, j domain.JobDetail) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	row := func(name, value string) {
		if value != "" {
			fmt.Fprintf(w, "%s\t%s\n", name, value)
		}
	}
	at := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	row("order", j.OrderID)
	row("tenant", j.TenantID)
	row("status", string(j.Status))
	row("attempts", fmt.Sprintf("%d of %d", j.Attempts, j.MaxAttempts))
	row("last error", j.LastError)
	row("detail", j.ErrorDetail)
	row("trace id", j.TraceID)
	row("erp reference", j.ERPReference)
	row("submitted", at(&j.CreatedAt))
	row("last change", at(&j.UpdatedAt))
	if j.Status == domain.StatusPending {
		row("next attempt", at(&j.RunAfter))
	}
	row("lease", j.LeaseOwner)
	row("lease until", at(j.LeaseUntil))
	row("replayed", at(j.ReplayedAt))
	row("replayed by", j.ReplayedBy)
	if j.Status != domain.StatusSucceeded {
		row("in the ERP", inERP(j))
	}
	if err := w.Flush(); err != nil {
		return err
	}

	switch err := j.CheckReplay(false); {
	case err == nil:
		fmt.Fprintf(out, "\nNext: opsctl replay %s\n", j.OrderID)
	case errors.Is(err, domain.ErrOutcomeUnknown):
		fmt.Fprint(out, lookInERP(j))
	}
	return nil
}

func inERP(j domain.JobDetail) string {
	switch {
	case j.Status == domain.StatusInFlight:
		return "maybe: an attempt is under way"
	case j.OutcomeUnknown:
		return "maybe: an attempt ended without a clear answer"
	}
	return "no"
}

// lookInERP says what to do when an attempt may have been booked.
func lookInERP(j domain.JobDetail) string {
	return fmt.Sprintf(`
Next: look for order %[1]s in the ERP.
  It is there:      opsctl mark-synced %[1]s --seen %[2]s --erp-reference <its reference>
  It is not there:  opsctl replay %[1]s --seen %[2]s --erp-checked
`, j.OrderID, domain.SeenCode(j))
}

func blockers(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("blockers", flag.ContinueOnError)
	openFor := fs.Duration("min", 10*time.Second, "")
	if _, err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	pool, err := connect(ctx, postgres.NewReadOnlyPool)
	if err != nil {
		return err
	}
	defer pool.Close()
	sessions, err := newOps(pool).Jobs.Blockers(ctx, *openFor)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Fprintf(out, "No transaction has been open for %s, and nobody waits for a lock.\n", *openFor)
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PID\tOPEN FOR\tWAITS FOR\tSTATE\tQUERY")
	for _, s := range sessions {
		waitsFor := "-"
		if len(s.WaitsFor) > 0 {
			waitsFor = strings.Trim(fmt.Sprint(s.WaitsFor), "[]")
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", s.PID, s.OpenFor.Round(time.Second), waitsFor, s.State, s.Query)
	}
	return w.Flush()
}
