package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"order-sync/internal/domain"
)

// order is what became of one order, by our account and by the ERP's.
type order struct {
	ID             string
	Status         domain.Status
	OutcomeUnknown bool
	Took           time.Duration // from submission to its last change
	Booked         int           // how often the ERP created it: more than once is a duplicate
	Repeated       int           // how often it was sent again and the ERP recognised it
}

type result struct {
	orders            []order
	accepted, refused int
	killed            []string // orders a killed worker was sending
	outage            time.Duration
}

func (s *stack) collect(ctx context.Context, killed []string) (result, error) {
	r := result{accepted: int(s.accepted.Load()), refused: int(s.refused.Load()), killed: killed, outage: *outage}
	rows, err := s.db.Query(ctx, `
		SELECT order_id, status, erp_outcome_unknown, extract(epoch FROM updated_at - created_at)::float8
		FROM sync_jobs WHERE starts_with(order_id, $1) ORDER BY id`, s.prefix)
	if err != nil {
		return r, err
	}
	r.orders, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (o order, err error) {
		var seconds float64
		err = row.Scan(&o.ID, &o.Status, &o.OutcomeUnknown, &seconds)
		o.Took = time.Duration(seconds * float64(time.Second))
		return o, err
	})
	if err != nil {
		return r, err
	}

	var received struct {
		Requests []struct {
			OrderID string `json:"order_id"`
			Outcome string `json:"outcome"`
		} `json:"requests"`
	}
	if err := call(ctx, http.MethodGet, s.erp+"/_control/received", "", &received); err != nil {
		return r, err
	}
	booked, repeated := map[string]int{}, map[string]int{}
	for _, q := range received.Requests {
		switch q.Outcome {
		case "accepted":
			booked[q.OrderID]++
		case "deduplicated":
			repeated[q.OrderID]++
		}
	}
	for i, o := range r.orders {
		r.orders[i].Booked, r.orders[i].Repeated = booked[o.ID], repeated[o.ID]
	}
	return r, nil
}

// Up to here every order has attempts left when the ERP returns. In a longer
// outage some may run out: they are dead, and wait for a replay.
const noneGivesUp = 5 * time.Minute

// problems is empty if every promise was kept.
func (r result) problems() (problems []error) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }
	if r.accepted == 0 {
		bad("no orders were submitted")
	}
	if r.refused > 0 {
		bad("%d orders were refused by the API, which nobody touched", r.refused)
	}
	if len(r.orders) != r.accepted {
		bad("the API accepted %d orders, but there are %d jobs", r.accepted, len(r.orders))
	}
	for _, o := range r.orders {
		switch {
		case o.Status == domain.StatusPending || o.Status == domain.StatusInFlight:
			bad("%s never finished: %s", o.ID, o.Status)
		case o.Status == domain.StatusSucceeded && o.Booked == 0:
			bad("%s is lost: we say succeeded, the ERP does not have it", o.ID)
		case o.Status != domain.StatusSucceeded && o.Booked > 0 && !o.OutcomeUnknown:
			bad("%s is %s without a warning that the ERP has it", o.ID, o.Status)
		}
		// The mock has no reason to reject these orders.
		if o.Status == domain.StatusFailed {
			bad("%s failed, but the ERP never rejects one", o.ID)
		}
		if o.Status == domain.StatusDead && r.outage < noneGivesUp {
			bad("%s: we gave up although the ERP was down for only %s", o.ID, r.outage)
		}
		if o.Booked > 1 {
			bad("%s was booked %d times", o.ID, o.Booked)
		}
		// Only kill -9 may cost a repeat. An outage that books nothing and an
		// orderly restart must not.
		if o.Repeated > 0 && !slices.Contains(r.killed, o.ID) {
			bad("%s was sent again although its worker was not killed", o.ID)
		}
	}
	return problems
}

func (r result) summary() string {
	count := map[domain.Status]int{}
	var took []time.Duration
	var late, repeated int
	for _, o := range r.orders {
		count[o.Status]++
		repeated += o.Repeated
		if o.Status == domain.StatusSucceeded {
			took = append(took, o.Took)
		}
		if o.Status != domain.StatusSucceeded || o.Took > domain.SyncTarget {
			late++
		}
	}
	slices.Sort(took)
	at := func(share float64) time.Duration {
		if len(took) == 0 {
			return 0
		}
		return took[int(share*float64(len(took)-1))].Round(100 * time.Millisecond)
	}
	return fmt.Sprintf(`
orders accepted    %d (refused %d)
succeeded          %d
dead               %d
failed             %d
later than %s  %d
submit to ERP      median %s, 95%% %s, slowest %s
sent again         %d, all recognised by the ERP; %d orders were cut off by kill -9
`, r.accepted, r.refused, count[domain.StatusSucceeded], count[domain.StatusDead], count[domain.StatusFailed],
		domain.SyncTarget, late, at(.5), at(.95), at(1), repeated, len(r.killed))
}
