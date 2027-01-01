package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

// decision holds the flags every changing command needs before it acts.
type decision struct {
	execute bool
	usecase.Decision
}

func (d *decision) register(fs *flag.FlagSet) {
	fs.BoolVar(&d.execute, "execute", false, "")
	fs.StringVar(&d.By, "by", "", "")
	fs.StringVar(&d.Seen, "seen", "", "")
}

func (d *decision) check() error {
	switch {
	case d.execute && d.By == "":
		return errors.New("--execute needs --by NAME: the job keeps who decided this")
	case d.execute && d.Seen == "":
		return errors.New("--execute needs --seen CODE, which the dry run prints")
	}
	return nil
}

// pool is read only for a dry run, so that it cannot change anything even if
// the code were wrong.
func (d *decision) pool() poolFunc {
	if d.execute {
		return postgres.NewPool
	}
	return postgres.NewReadOnlyPool
}

func replay(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	var d decision
	d.register(fs)
	var filter domain.ReplayFilter
	fs.StringVar(&filter.TenantID, "tenant", "", "")
	fs.StringVar(&filter.Error, "error", "", "")
	erpChecked := fs.Bool("erp-checked", false, "")
	ids, err := parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	if err := d.check(); err != nil {
		return err
	}
	bulk := filter != (domain.ReplayFilter{})
	switch {
	case bulk == (len(ids) == 1):
		return errors.New("give either an order id, or --tenant and/or --error")
	case bulk && *erpChecked:
		return errors.New("--erp-checked is for one order at a time")
	case *erpChecked && d.Seen == "":
		return errors.New("--erp-checked needs --seen CODE, which inspect printed before you looked in the ERP")
	}

	pool, err := connect(ctx, d.pool())
	if err != nil {
		return err
	}
	defer pool.Close()
	if bulk {
		return replayMany(ctx, newOps(pool), filter, d, out)
	}
	return replayOne(ctx, newOps(pool), ids[0], *erpChecked, d, out)
}

func replayOne(ctx context.Context, ops usecase.Ops, orderID string, erpChecked bool, d decision, out io.Writer) error {
	var checked string
	if erpChecked {
		checked = d.Seen
	}
	plan, err := ops.PlanReplay(ctx, orderID, checked)
	if errors.Is(err, domain.ErrOutcomeUnknown) {
		fmt.Fprintf(out, "See the job, and what to do next: opsctl inspect %s\n", orderID)
	}
	if err != nil {
		return err
	}
	if !d.execute {
		fmt.Fprintf(out, "Dry run, nothing was changed. Order %s would be sent to the ERP of %s again.\n", orderID, plan.Job.TenantID)
		fmt.Fprintf(out, "It is %s: %s\n", plan.Job.Status, plan.Job.LastError)
		if plan.PayloadChanged {
			fmt.Fprintln(out, "The order was changed since it was submitted: the new version would be sent.")
		} else if plan.Job.Status == domain.StatusFailed {
			fmt.Fprintln(out, "The order was not changed since it was rejected: expect the same answer.")
		}
		fmt.Fprintf(out, "To do it: opsctl replay %s%s --seen %s --execute --by NAME\n", orderID,
			map[bool]string{true: " --erp-checked"}[erpChecked], domain.SeenCode(plan.Job))
		return nil
	}
	if err := ops.Replay(ctx, plan, d.Decision); err != nil {
		return err
	}
	slog.Info("order replayed", "order_id", orderID, "tenant_id", plan.Job.TenantID, "by", d.By, "erp_checked", erpChecked,
		"trace_id", plan.Job.TraceID, "was", plan.Job.Status, "detail", plan.Job.ErrorDetail)
	if plan.PayloadChanged {
		fmt.Fprintln(out, "The order was changed since it was submitted: the new version is sent.")
	}
	fmt.Fprintf(out, "Order %s is queued again. Follow it with: opsctl inspect %s\n", orderID, orderID)
	return nil
}

func replayMany(ctx context.Context, ops usecase.Ops, f domain.ReplayFilter, d decision, out io.Writer) error {
	bulk, err := ops.PlanBulkReplay(ctx, f)
	if err != nil {
		return err
	}
	for id, reason := range bulk.Invalid {
		fmt.Fprintf(out, "left out  %s  %s\n", id, reason)
	}
	if bulk.Unknown > 0 {
		fmt.Fprintf(out, "left out  %d jobs the ERP may already have: inspect them one by one\n", bulk.Unknown)
	}
	if bulk.OverLimit > 0 {
		fmt.Fprintf(out, "left out  %d more jobs for a next round\n", bulk.OverLimit)
	}
	if !d.execute {
		for _, p := range bulk.Plans {
			fmt.Fprintf(out, "replay    %s  %s  %s%s\n", p.Job.OrderID, p.Job.Status, p.Job.LastError,
				map[bool]string{true: "  (order changed)"}[p.PayloadChanged])
		}
		fmt.Fprintf(out, "Dry run, nothing was changed. %d jobs would be sent again (at most %d at a time).\n", len(bulk.Plans), usecase.BulkLimit)
		if len(bulk.Plans) > 0 {
			fmt.Fprintf(out, "To do it, add: --seen %s --execute --by NAME\n", bulk.Seen())
		}
		return nil
	}
	for _, p := range bulk.Plans {
		if p.PayloadChanged {
			fmt.Fprintf(out, "order changed  %s  the new version is sent\n", p.Job.OrderID)
		}
	}
	done, changed, err := ops.BulkReplay(ctx, bulk, d.Decision)
	slog.Info("bulk replay", "by", d.By, "tenant", f.TenantID, "error_filter", f.Error, "replayed", done, "changed", changed)
	fmt.Fprintf(out, "%d jobs are queued again.\n", done)
	for _, id := range changed {
		fmt.Fprintf(out, "left out  %s  %s\n", id, domain.ErrJobChanged)
	}
	return err
}

func markSynced(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("mark-synced", flag.ContinueOnError)
	var d decision
	d.register(fs)
	reference := fs.String("erp-reference", "", "")
	ids, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	if err := d.check(); err != nil {
		return err
	}
	if *reference == "" {
		return errors.New("mark-synced needs --erp-reference, the order's reference in the ERP")
	}
	pool, err := connect(ctx, d.pool())
	if err != nil {
		return err
	}
	defer pool.Close()
	ops := newOps(pool)
	job, err := ops.PlanMarkSynced(ctx, ids[0], d.Seen)
	if err != nil {
		return err
	}
	if !d.execute {
		fmt.Fprintf(out, "Dry run, nothing was changed. Order %s would be closed as %s, and never be sent.\n", job.OrderID, *reference)
		fmt.Fprintf(out, "To do it, add: --seen %s --execute --by NAME\n", domain.SeenCode(job))
		return nil
	}
	if err := ops.MarkSynced(ctx, job, *reference, d.Decision); err != nil {
		return err
	}
	slog.Info("order marked as synced", "order_id", job.OrderID, "tenant_id", job.TenantID, "by", d.By, "erp_reference", *reference, "trace_id", job.TraceID)
	fmt.Fprintf(out, "Order %s is closed as %s.\n", job.OrderID, *reference)
	return nil
}
