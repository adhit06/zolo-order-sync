package main

import (
	"errors"
	"strings"
	"testing"

	"order-sync/internal/domain"
)

func TestVerdict(t *testing.T) {
	good := order{ID: "a", Status: domain.StatusSucceeded, Booked: 1}
	with := func(change func(*order)) result {
		o := good
		change(&o)
		return result{orders: []order{o}, accepted: 1}
	}
	for name, tc := range map[string]struct {
		result
		want string // part of the problem, or empty
	}{
		"fine":                      {with(func(*order) {}), ""},
		"nothing submitted":         {result{}, "no orders"},
		"refused":                   {result{orders: []order{good}, accepted: 1, refused: 1}, "refused"},
		"no job":                    {result{accepted: 1}, "0 jobs"},
		"stuck":                     {with(func(o *order) { o.Status, o.Booked = domain.StatusPending, 0 }), "never finished"},
		"lost":                      {with(func(o *order) { o.Booked = 0 }), "lost"},
		"twice":                     {with(func(o *order) { o.Booked = 2 }), "booked 2 times"},
		"sent again":                {with(func(o *order) { o.Repeated = 1 }), "sent again"},
		"sent again after the kill": {result{orders: []order{{ID: "a", Status: domain.StatusSucceeded, Booked: 1, Repeated: 1}}, accepted: 1, killed: []string{"a"}}, ""},
		"dead, not in the ERP":      {with(func(o *order) { o.Status, o.Booked = domain.StatusDead, 0 }), ""},
		"dead, but in the ERP":      {with(func(o *order) { o.Status = domain.StatusDead }), "without a warning"},
		"dead, with a warning":      {with(func(o *order) { o.Status, o.OutcomeUnknown = domain.StatusDead, true }), ""},
	} {
		err := errors.Join(tc.problems()...)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
