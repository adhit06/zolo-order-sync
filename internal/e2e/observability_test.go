package e2e_test

import (
	"regexp"
	"strings"
	"testing"
)

// The API request and every worker attempt must share one trace.
func TestOneTraceFollowsTheOrder(t *testing.T) {
	s := newSystem(t)
	s.control("mode", `{"mode":"error_500"}`)
	w := s.startWorker()
	s.order("traced")
	s.eventually("a retry", func() bool { return len(s.requests("traced")) >= 2 })
	s.control("mode", `{"mode":"ok"}`)
	s.waitStatus("traced", "succeeded")

	var stored string
	if err := s.pool.QueryRow(t.Context(), `SELECT trace_context FROM sync_jobs`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(stored, "-") // 00-<trace id>-<span id>-<flags>
	if len(parts) != 4 {
		t.Fatalf("trace_context = %q", stored)
	}
	traceID := `"trace_id":"` + parts[1] + `"`

	// The line is written just after the commit that waitStatus saw.
	s.eventually("the success in the log", func() bool { return strings.Contains(w.logs.String(), `"msg":"order synced"`) })
	lines := regexp.MustCompile(`.*"order_id":"traced".*`).FindAllString(w.logs.String(), -1)
	if len(lines) < 3 {
		t.Fatalf("expected failed attempts and a success in the log, got %d lines", len(lines))
	}
	for _, line := range lines {
		if !strings.Contains(line, traceID) {
			t.Errorf("log line outside the order's trace: %s", line)
		}
	}
}

func TestMetricsReportWhatHappened(t *testing.T) {
	s := newSystem(t)
	w := s.startWorker()
	s.order("fine")
	s.waitStatus("fine", "succeeded")

	s.control("mode", `{"mode":"error_500"}`)
	s.order("poison")
	if _, err := s.pool.Exec(t.Context(), `UPDATE sync_jobs SET max_attempts = 2 WHERE order_id = 'poison'`); err != nil {
		t.Fatal(err)
	}
	s.waitStatus("poison", "dead")
	// Waiting on an ERP that never answers well: depth and age must show it.
	s.order("stuck")

	want := []string{
		`order_sync_jobs_succeeded_total{tenant="tenant_alpha"} 1`,
		// Present at zero before anything happened, or rate() misses the first one.
		`order_sync_jobs_failed_total{tenant="tenant_beta"} 0`,
		`order_sync_jobs_dead_lettered_total{tenant="tenant_alpha"} 1`,
		`order_sync_duration_seconds_count{tenant="tenant_alpha"} 1`,
		`order_sync_queue_jobs{status="dead"} 1`,
	}
	// Counters are incremented just after the commit that waitStatus saw.
	s.eventually("the outcome counters", func() bool {
		got := w.metrics(s)
		return strings.Contains(got, want[0]) && strings.Contains(got, want[2])
	})
	got := w.metrics(s)
	for _, line := range want {
		if !strings.Contains(got, line) {
			t.Errorf("metrics lack %s", line)
		}
	}
	// The series exist from the start at zero, so look for a count above it.
	for _, name := range []string{"order_sync_jobs_dispatched_total", "order_sync_job_retries_total"} {
		if !regexp.MustCompile(`(?m)^` + name + `\{tenant="tenant_alpha"\} [1-9]`).MatchString(got) {
			t.Errorf("metrics never counted %s", name)
		}
	}
	// Enqueueing is counted by the API.
	if want := `order_sync_jobs_enqueued_total{tenant="tenant_alpha"} 3`; !strings.Contains(s.apiMetrics(), want) {
		t.Errorf("API metrics lack %s", want)
	}
	age := regexp.MustCompile(`(?m)^order_sync_oldest_pending_job_age_seconds (\S+)$`).FindStringSubmatch(got)
	if age == nil || age[1] == "0" {
		t.Errorf("oldest pending job age = %v, want above zero", age)
	}
}
