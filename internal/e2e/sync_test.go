package e2e_test

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/testsupport"
)

func TestTwoWorkersSendEachOrderExactlyOnce(t *testing.T) {
	s := newSystem(t)
	a, b := s.startWorker(), s.startWorker()
	// Slow enough that neither worker can take everything alone.
	s.control("mode", `{"mode":"slow","delay_ms":200}`)

	var ids []string
	for i := range 40 {
		ids = append(ids, fmt.Sprintf("two_%d", i))
	}
	s.order(ids...)
	for _, id := range ids {
		s.waitStatus(id, "succeeded")
	}
	for _, id := range ids {
		if n := len(s.requests(id)); n != 1 {
			t.Errorf("%s: ERP received %d requests", id, n)
		}
	}
	for name, w := range map[string]*worker{"a": a, "b": b} {
		if !strings.Contains(w.logs.String(), "order synced") {
			t.Errorf("worker %s did nothing, so this proved nothing about two workers", name)
		}
	}
}

func TestSIGTERMMidDispatchLosesAndDuplicatesNothing(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"slow","delay_ms":1500}`)
	first := s.startWorker("CONCURRENCY=2")

	ids := []string{"term_1", "term_2", "term_3", "term_4", "term_5", "term_6"}
	s.order(ids...)
	s.eventually("a call in flight", func() bool { return len(s.requests("term_1")) == 1 })
	first.stop(t)

	// It finished what it had started and took nothing more.
	if got := s.status("term_1"); got != "succeeded" {
		t.Errorf("in-flight order is %s after the drain", got)
	}
	if got := s.status("term_6"); got != "pending" {
		t.Errorf("unstarted order is %s after the drain", got)
	}

	s.startWorker() // the replacement task
	for _, id := range ids {
		s.waitStatus(id, "succeeded")
		if n := len(s.requests(id)); n != 1 {
			t.Errorf("%s: ERP received %d requests", id, n)
		}
	}
}

func TestDoubleSubmitMakesOneERPCall(t *testing.T) {
	s := newSystem(t)
	// No job exists yet, so the requests race to create it.
	testsupport.AddOrder(t, s.pool, "double")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 10 {
		wg.Go(func() {
			<-start
			s.submit("double")
		})
	}
	close(start)
	wg.Wait()

	s.startWorker()
	s.waitStatus("double", "succeeded")
	s.submit("double") // and once more after it is done
	time.Sleep(time.Second)

	if n := len(s.requests("double")); n != 1 {
		t.Fatalf("ERP received %d requests", n)
	}
}

func TestTransientFailuresRetryAndPermanentOnesDoNot(t *testing.T) {
	s := newSystem(t)
	s.startWorker()

	s.control("mode", `{"mode":"error_500"}`)
	s.order("transient")
	s.eventually("two failed attempts", func() bool { return len(s.requests("transient")) >= 2 })
	s.control("mode", `{"mode":"ok"}`)
	s.waitStatus("transient", "succeeded")
	got := s.requests("transient")
	if len(got) < 3 || got[0].Outcome != "error_500" || got[len(got)-1].Outcome != "accepted" {
		t.Errorf("want failures then success, got %d requests", len(got))
	}

	s.control("mode", `{"mode":"validation_400"}`)
	s.order("permanent")
	s.waitStatus("permanent", "failed")
	time.Sleep(2 * time.Second) // longer than the first backoff
	if n := len(s.requests("permanent")); n != 1 {
		t.Errorf("a 400 was sent %d times", n)
	}
}

func TestPoisonJobIsDeadLettered(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"error_500"}`)
	s.order("poison")
	if _, err := s.pool.Exec(t.Context(), `UPDATE sync_jobs SET max_attempts = 3`); err != nil {
		t.Fatal(err)
	}
	s.startWorker()

	s.waitStatus("poison", "dead")
	time.Sleep(5 * time.Second) // longer than a fourth backoff
	if n := len(s.requests("poison")); n != 3 {
		t.Errorf("ERP received %d requests, want 3", n)
	}
}

func TestERPReceivesExactCents(t *testing.T) {
	s := newSystem(t)
	if err := (postgres.Orders{Pool: s.pool}).Seed(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.submit("ord_998123") // the example order from the exercise
	s.startWorker()
	s.waitStatus("ord_998123", "succeeded")

	body := string(s.requests("ord_998123")[0].Body)
	// 18.50 x 0.90 x 10 and 12.00 x 5
	for _, want := range []string{`"line_total_cents":16650`, `"line_total_cents":6000`, `"total_cents":22650`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
}

// kill -9 gives the worker no chance to clean up. The lease brings the job
// back. The ERP already had the order, so only its deduplication (MOCK_DEDUP=on)
// prevents a second booking: we send the same order id again.
func TestKilledWorkersJobIsPickedUp(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"slow","delay_ms":3000}`)
	first := s.startWorker()
	s.order("killed")
	s.eventually("the call in flight", func() bool { return len(s.requests("killed")) == 1 })
	first.kill(t)
	s.control("mode", `{"mode":"ok"}`) // only the first call was to be slow

	second := s.startWorker()
	s.waitStatus("killed", "succeeded")

	// The dead worker exported nothing: the reaper's line and span are what is
	// left of that attempt, and they belong to the order's trace.
	var traceContext string
	if err := s.pool.QueryRow(t.Context(), `SELECT trace_context FROM sync_jobs`).Scan(&traceContext); err != nil {
		t.Fatal(err)
	}
	// The reaper counts before it logs, so this wait covers both.
	s.eventually("the reclaim in the log", func() bool {
		return strings.Contains(second.logs.String(), `"msg":"reclaimed expired lease"`)
	})
	reclaimed := regexp.MustCompile(`.*"msg":"reclaimed expired lease".*`).FindString(second.logs.String())
	if parts := strings.Split(traceContext, "-"); len(parts) != 4 || !strings.Contains(reclaimed, parts[1]) {
		t.Errorf("reclaim not on the order's trace %q: %s", traceContext, reclaimed)
	}
	if want := `order_sync_job_retries_total{tenant="tenant_alpha"} 1`; !strings.Contains(second.metrics(s), want) {
		t.Errorf("metrics lack %s", want)
	}

	got := s.requests("killed")
	if len(got) != 2 || got[0].Outcome != "accepted" || got[1].Outcome != "deduplicated" {
		var outcomes []string
		for _, r := range got {
			outcomes = append(outcomes, r.Outcome)
		}
		t.Errorf("ERP saw %v, want [accepted deduplicated] (is MOCK_DEDUP=on?)", outcomes)
	}
}
