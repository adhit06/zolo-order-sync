package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
	// Blockers returns the database sessions that have been in a transaction for
	// at least openFor, wait for a lock, or make another one wait. Oldest first.
	Blockers(ctx context.Context, openFor time.Duration) ([]domain.Session, error)
	// FindReplayable returns dead and failed jobs the ERP does not have, those
	// that come after the given one or, with nil, from the start. The ones that
	// changed last come last: jobs that fail again cannot block the others.
	FindReplayable(ctx context.Context, f domain.ReplayFilter, after *domain.JobDetail, limit int) ([]domain.JobDetail, LeftOut, error)
	// Replay queues the job again with a fresh retry budget.
	Replay(ctx context.Context, job domain.JobDetail, payload json.RawMessage, by string) error
	MarkSynced(ctx context.Context, job domain.JobDetail, erpReference, by string) error
}

// LeftOut counts jobs that match a filter but are not in the plan.
type LeftOut struct {
	Unknown   int // each needs a look in the ERP
	OverLimit int // for a next round
}

// Decision is an operator's approval. Seen is the domain.SeenCode of what they
// looked at. The plan is made again when it is carried out, so without the code
// they could approve a job that somebody else replayed in between.
type Decision struct {
	By   string
	Seen string
}

func (d Decision) check(jobs ...domain.JobDetail) error {
	switch {
	case d.By == "":
		return errors.New("say who decided this")
	case d.Seen == "":
		return errNoCode
	case d.Seen != domain.SeenCode(jobs...):
		return domain.ErrJobChanged
	}
	return nil
}

var errNoCode = errors.New("give the code of what you looked at, from inspect or a dry run")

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

// PlanReplay checks that the order may be sent again. checked is empty, or the
// code of the job as it was when the operator did not find the order in the
// ERP. An attempt since then makes that look worthless.
func (o Ops) PlanReplay(ctx context.Context, orderID, checked string) (ReplayPlan, error) {
	job, err := o.Jobs.Inspect(ctx, orderID)
	if err != nil {
		return ReplayPlan{}, err
	}
	if err := job.CheckReplay(checked != ""); err != nil {
		return ReplayPlan{}, err
	}
	if checked != "" && checked != domain.SeenCode(job) {
		return ReplayPlan{}, domain.ErrJobChanged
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

// Replay carries out a plan.
func (o Ops) Replay(ctx context.Context, p ReplayPlan, d Decision) error {
	if err := d.check(p.Job); err != nil {
		return err
	}
	return o.Jobs.Replay(ctx, p.Job, p.Payload, d.By)
}

// BulkPlan is what a bulk replay would do.
type BulkPlan struct {
	Plans   []ReplayPlan
	Invalid map[string]error // order id to why it cannot be sent
	LeftOut
}

// Seen is the code that approves exactly this plan.
func (b BulkPlan) Seen() string { return domain.SeenCode(b.jobs()...) }

func (b BulkPlan) jobs() []domain.JobDetail {
	jobs := make([]domain.JobDetail, len(b.Plans))
	for i, p := range b.Plans {
		jobs[i] = p.Job
	}
	return jobs
}

// PlanBulkReplay never includes a job with an unknown outcome: nobody can vouch
// for a hundred orders at once.
func (o Ops) PlanBulkReplay(ctx context.Context, f domain.ReplayFilter) (BulkPlan, error) {
	if f == (domain.ReplayFilter{}) {
		return BulkPlan{}, errors.New("a bulk replay needs a tenant or an error to select by")
	}
	bulk := BulkPlan{Invalid: map[string]error{}}
	var last *domain.JobDetail
	// Invalid orders stay where they are in the line, so go on past them.
	for len(bulk.Plans) < BulkLimit {
		limit := BulkLimit - len(bulk.Plans)
		jobs, leftOut, err := o.Jobs.FindReplayable(ctx, f, last, limit)
		if err != nil {
			return BulkPlan{}, err
		}
		bulk.LeftOut = leftOut
		for _, job := range jobs {
			if err := o.addTo(ctx, &bulk, job); err != nil {
				return BulkPlan{}, fmt.Errorf("%s: %w", job.OrderID, err)
			}
		}
		if len(jobs) < limit {
			break
		}
		last = &jobs[len(jobs)-1]
	}
	return bulk, nil
}

func (o Ops) addTo(ctx context.Context, bulk *BulkPlan, job domain.JobDetail) error {
	if err := job.CheckReplay(false); err != nil {
		return err
	}
	p, err := o.plan(ctx, job)
	var invalid *domain.ValidationError
	switch {
	case errors.As(err, &invalid), errors.Is(err, domain.ErrOrderNotConfirmed):
		bulk.Invalid[job.OrderID] = err
	case err != nil:
		return err
	default:
		bulk.Plans = append(bulk.Plans, p)
	}
	return nil
}

// BulkReplay carries out a plan, or nothing if it is not the one the operator
// saw. It returns how many jobs were replayed, and the orders that changed while
// it ran.
func (o Ops) BulkReplay(ctx context.Context, b BulkPlan, d Decision) (done int, changed []string, err error) {
	if err := d.check(b.jobs()...); err != nil {
		return 0, nil, err
	}
	for _, p := range b.Plans {
		err := o.Jobs.Replay(ctx, p.Job, p.Payload, d.By)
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

// PlanMarkSynced checks that the job may be closed without sending it. seen is
// empty, or the code of the job as it was when the operator found the order in
// the ERP.
func (o Ops) PlanMarkSynced(ctx context.Context, orderID, seen string) (domain.JobDetail, error) {
	job, err := o.Jobs.Inspect(ctx, orderID)
	if err != nil {
		return domain.JobDetail{}, err
	}
	if err := job.CheckSettled(); err != nil {
		return domain.JobDetail{}, err
	}
	if seen != "" && seen != domain.SeenCode(job) {
		return domain.JobDetail{}, domain.ErrJobChanged
	}
	return job, nil
}

// MarkSynced closes a job whose order turned out to be in the ERP.
func (o Ops) MarkSynced(ctx context.Context, job domain.JobDetail, erpReference string, d Decision) error {
	if err := d.check(job); err != nil {
		return err
	}
	if erpReference == "" {
		return errors.New("give the reference the order has in the ERP, as proof that it is there")
	}
	return o.Jobs.MarkSynced(ctx, job, erpReference, d.By)
}
