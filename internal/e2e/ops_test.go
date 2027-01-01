package e2e_test

import (
	"testing"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

func (s *system) ops() usecase.Ops {
	return usecase.Ops{Orders: postgres.Orders{Pool: s.pool}, Jobs: postgres.Ops{Pool: s.pool}}
}

func (s *system) attempts(n int) {
	s.t.Helper()
	if _, err := s.pool.Exec(s.t.Context(), `UPDATE sync_jobs SET max_attempts = $1`, n); err != nil {
		s.t.Fatal(err)
	}
}

// The ERP clearly failed, so the order can simply be sent again.
func TestReplayBooksADeadOrderOnce(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"error_500"}`)
	s.order("revived")
	s.attempts(1)
	s.startWorker()
	s.waitStatus("revived", "dead")
	s.control("mode", `{"mode":"ok"}`)

	plan, err := s.ops().PlanReplay(t.Context(), "revived", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ops().Replay(t.Context(), plan, usecase.Decision{By: "ana", Seen: domain.SeenCode(plan.Job)}); err != nil {
		t.Fatal(err)
	}
	s.waitStatus("revived", "succeeded")
	got := s.requests("revived")
	if len(got) != 2 || got[0].Outcome != "error_500" || got[1].Outcome != "accepted" {
		t.Errorf("ERP saw %v", got)
	}
}

// The ERP booked the order but answered too late. The job is dead although the
// original succeeded: a replay must not go through without a look in the ERP.
func TestReplayOfABookedOrderIsRefused(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"slow","delay_ms":4000}`) // the worker waits 2s
	s.order("late")
	s.attempts(1)
	s.startWorker()
	s.waitStatus("late", "dead")

	if _, err := s.ops().PlanReplay(t.Context(), "late", ""); err != domain.ErrOutcomeUnknown {
		t.Fatalf("replay: %v, want it refused", err)
	}
	job, err := s.ops().PlanMarkSynced(t.Context(), "late", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ops().MarkSynced(t.Context(), job, "ERP-1", usecase.Decision{By: "ana", Seen: domain.SeenCode(job)}); err != nil {
		t.Fatal(err)
	}
	if got := s.requests("late"); s.status("late") != "succeeded" || len(got) != 1 || got[0].Outcome != "accepted" {
		t.Errorf("status %s, ERP saw %v", s.status("late"), got)
	}
}
