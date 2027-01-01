package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"order-sync/internal/domain"
)

// BulkLimit bounds one bulk replay, so that a mistake stays small and a
// recovering ERP is not flooded.
const BulkLimit = 100

// OpsRepo is the operator's view of the jobs. Both writes apply only to the job
// as it was read, and return domain.ErrJobChanged otherwise.
type OpsRepo interface {
	// Inspect returns domain.ErrJobNotFound if the order was never submitted.
	Inspect(ctx context.Context, orderID string) (domain.JobDetail, error)
	Overview(ctx context.Context) (domain.QueueOverview, error)
	// FindReplayable returns dead and failed jobs the ERP does not have, oldest
	// first, and how many more match but have an unknown outcome.
	FindReplayable(ctx context.Context, f domain.ReplayFilter, limit int) (jobs []domain.JobDetail, unknown int, err error)
	// Replay queues the job again with a fresh retry budget.
	Replay(ctx context.Context, job domain.JobDetail, payload json.RawMessage, by string) error
	MarkSynced(ctx context.Context, job domain.JobDetail, erpReference, by string) error
}

// Ops holds the operator's tasks. Plan methods only read.
type Ops struct {
	Orders OrderRepo
	Jobs   OpsRepo
}

// ReplayPlan is what a replay would do.
type ReplayPlan struct {
	Job domain.JobDetail
	// Payload is the order as it is now. A job that failed on bad data would
	// fail again on its old snapshot.
	Payload        json.RawMessage
	PayloadChanged bool
}

// PlanReplay checks that the order may be sent again.
func (o Ops) PlanReplay(ctx context.Context, orderID string, erpChecked bool) (ReplayPlan, error) {
	job, err := o.Jobs.Inspect(ctx, orderID)
	if err != nil {
		return ReplayPlan{}, err
	}
	if err := job.CheckReplay(erpChecked); err != nil {
		return ReplayPlan{}, err
	}
	return o.plan(ctx, job)
}

func (o Ops) plan(ctx context.Context, job domain.JobDetail) (ReplayPlan, error) {
	order, err := o.Orders.Get(ctx, job.OrderID)
	if err != nil {
		return ReplayPlan{}, err
	}
	if err := order.CheckSyncable(); err != nil {
		return ReplayPlan{}, fmt.Errorf("the order itself is not valid: %w", err)
	}
	// Both come out of a jsonb column, which has one spelling per value.
	return ReplayPlan{Job: job, Payload: order.Payload, PayloadChanged: !bytes.Equal(order.Payload, job.Payload)}, nil
}

// Replay carries out a plan. by names the person who decided.
func (o Ops) Replay(ctx context.Context, p ReplayPlan, by string) error {
	if by == "" {
		return errNoOperator
	}
	return o.Jobs.Replay(ctx, p.Job, p.Payload, by)
}

var errNoOperator = errors.New("say who decided this")

// BulkPlan is what a bulk replay would do.
type BulkPlan struct {
	Plans   []ReplayPlan
	Invalid map[string]error // order id to why it cannot be sent
	Unknown int              // left out: each needs a look in the ERP
}

// PlanBulkReplay never includes a job with an unknown outcome: nobody can vouch
// for a hundred orders at once.
func (o Ops) PlanBulkReplay(ctx context.Context, f domain.ReplayFilter) (BulkPlan, error) {
	if f == (domain.ReplayFilter{}) {
		return BulkPlan{}, errors.New("a bulk replay needs a tenant or an error to select by")
	}
	jobs, unknown, err := o.Jobs.FindReplayable(ctx, f, BulkLimit)
	if err != nil {
		return BulkPlan{}, err
	}
	bulk := BulkPlan{Invalid: map[string]error{}, Unknown: unknown}
	for _, job := range jobs {
		if err := job.CheckReplay(false); err != nil {
			return BulkPlan{}, fmt.Errorf("%s: %w", job.OrderID, err)
		}
		p, err := o.plan(ctx, job)
		var invalid *domain.ValidationError
		switch {
		case errors.As(err, &invalid), errors.Is(err, domain.ErrOrderNotConfirmed):
			bulk.Invalid[job.OrderID] = err
		case err != nil:
			return BulkPlan{}, err
		default:
			bulk.Plans = append(bulk.Plans, p)
		}
	}
	return bulk, nil
}

// BulkReplay carries out a plan. expect is the number the operator saw in the
// dry run: if it no longer fits, nothing is replayed. It returns how many were,
// and the orders that changed in the meantime.
func (o Ops) BulkReplay(ctx context.Context, b BulkPlan, by string, expect int) (done int, changed []string, err error) {
	if len(b.Plans) != expect {
		return 0, nil, fmt.Errorf("%d jobs match now, not %d: do the dry run again", len(b.Plans), expect)
	}
	for _, p := range b.Plans {
		err := o.Replay(ctx, p, by)
		if errors.Is(err, domain.ErrJobChanged) {
			changed = append(changed, p.Job.OrderID)
			continue
		}
		if err != nil {
			return done, changed, fmt.Errorf("%s: %w", p.Job.OrderID, err)
		}
		done++
	}
	return done, changed, nil
}

// PlanMarkSynced checks that the job may be closed without sending it.
func (o Ops) PlanMarkSynced(ctx context.Context, orderID string) (domain.JobDetail, error) {
	job, err := o.Jobs.Inspect(ctx, orderID)
	if err != nil {
		return domain.JobDetail{}, err
	}
	return job, job.CheckSettled()
}

// MarkSynced closes a job whose order turned out to be in the ERP.
func (o Ops) MarkSynced(ctx context.Context, job domain.JobDetail, erpReference, by string) error {
	if by == "" {
		return errNoOperator
	}
	if erpReference == "" {
		return errors.New("give the reference the order has in the ERP, as proof that it is there")
	}
	return o.Jobs.MarkSynced(ctx, job, erpReference, by)
}
