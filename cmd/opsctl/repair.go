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
	by      string
}

func (d *decision) register(fs *flag.FlagSet) {
	fs.BoolVar(&d.execute, "execute", false, "")
	fs.StringVar(&d.by, "by", "", "")
}

func (d *decision) check() error {
	if d.execute && d.by == "" {
		return errors.New("--execute needs --by NAME: the job keeps who decided this")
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
	expect := fs.Int("expect", -1, "")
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
	case !bulk && *expect != -1:
		return errors.New("--expect is for a bulk replay")
	case bulk && d.execute && *expect < 0:
		return errors.New("a bulk replay needs --expect N, the number the dry run reported")
	}

	pool, err := connect(ctx, d.pool())
	if err != nil {
		return err
	}
	defer pool.Close()
	if bulk {
		return replayMany(ctx, newOps(pool), filter, d, *expect, out)
	}
	return replayOne(ctx, newOps(pool), ids[0], *erpChecked, d, out)
}

func replayOne(ctx context.Context, ops usecase.Ops, orderID string, erpChecked bool, d decision, out io.Writer) error {
	plan, err := ops.PlanReplay(ctx, orderID, erpChecked)
	if errors.Is(err, domain.ErrOutcomeUnknown) {
		fmt.Fprint(out, lookInERP(orderID))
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
		fmt.Fprintf(out, "To do it, add: --execute --by NAME\n")
		return nil
	}
	if err := ops.Replay(ctx, plan, d.by); err != nil {
		return err
	}
	slog.Info("order replayed", "order_id", orderID, "tenant_id", plan.Job.TenantID, "by", d.by, "erp_checked", erpChecked,
		"trace_id", plan.Job.TraceID, "was", plan.Job.Status, "detail", plan.Job.ErrorDetail)
	fmt.Fprintf(out, "Order %s is queued again. Follow it with: opsctl inspect %s\n", orderID, orderID)
	return nil
}

func replayMany(ctx context.Context, ops usecase.Ops, f domain.ReplayFilter, d decision, expect int, out io.Writer) error {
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
	if !d.execute {
		for _, p := range bulk.Plans {
			fmt.Fprintf(out, "replay    %s  %s  %s\n", p.Job.OrderID, p.Job.Status, p.Job.LastError)
		}
		fmt.Fprintf(out, "Dry run, nothing was changed. %d jobs would be sent again (at most %d at a time).\n", len(bulk.Plans), usecase.BulkLimit)
		if len(bulk.Plans) > 0 {
			fmt.Fprintf(out, "To do it, add: --expect %d --execute --by NAME\n", len(bulk.Plans))
		}
		return nil
	}
	done, changed, err := ops.BulkReplay(ctx, bulk, d.by, expect)
	slog.Info("bulk replay", "by", d.by, "tenant", f.TenantID, "error_filter", f.Error, "replayed", done, "changed", changed)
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
	job, err := ops.PlanMarkSynced(ctx, ids[0])
	if err != nil {
		return err
	}
	if !d.execute {
		fmt.Fprintf(out, "Dry run, nothing was changed. Order %s would be closed as %s, and never be sent.\n", job.OrderID, *reference)
		fmt.Fprintln(out, "To do it, add: --execute --by NAME")
		return nil
	}
	if err := ops.MarkSynced(ctx, job, *reference, d.by); err != nil {
		return err
	}
	slog.Info("order marked as synced", "order_id", job.OrderID, "tenant_id", job.TenantID, "by", d.by, "erp_reference", *reference, "trace_id", job.TraceID)
	fmt.Fprintf(out, "Order %s is closed as %s.\n", job.OrderID, *reference)
	return nil
}
