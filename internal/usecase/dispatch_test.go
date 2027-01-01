package usecase_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

var errBroken = errors.New("broken connection")

// recorder notes which outcome the dispatcher wrote.
type recorder struct {
	usecase.Queue
	calls    []string
	delay    time.Duration
	failures int // writes that fail before one works
}

// failing reports whether this write is one that should fail.
func (r *recorder) failing() bool {
	r.failures--
	return r.failures >= 0
}

func (r *recorder) Succeed(_ context.Context, _ domain.Claim, answer []byte) error {
	r.calls = append(r.calls, "succeed "+string(answer))
	if r.failing() {
		return errBroken
	}
	return nil
}

func (r *recorder) Retry(_ context.Context, _ domain.Claim, d time.Duration, _ *domain.DispatchError) (domain.Status, error) {
	r.calls, r.delay = append(r.calls, "retry"), d
	if r.failing() {
		return "", errBroken
	}
	return domain.StatusPending, nil
}

func (r *recorder) Fail(context.Context, domain.Claim, *domain.DispatchError) error {
	r.calls = append(r.calls, "fail")
	if r.failing() {
		return errBroken
	}
	return nil
}

type answer struct {
	body string
	err  error
}

func (a answer) Send(context.Context, domain.Claim) ([]byte, error) {
	return []byte(a.body), a.err
}

func TestDispatchOutcomes(t *testing.T) {
	cause := errors.New("x")
	for name, tc := range map[string]struct {
		erp   answer
		fails int
		want  string
	}{
		"success": {erp: answer{body: "{}"}, want: "succeed {}"},
		// The database is away for a moment. Giving up would send the order again.
		"success, database away":   {erp: answer{body: "{}"}, fails: 4, want: "succeed {}|succeed {}|succeed {}|succeed {}|succeed {}"},
		"permanent, database away": {erp: answer{err: &domain.DispatchError{Permanent: true, Detail: cause}}, fails: 2, want: "fail|fail|fail"},
		"transient, database away": {erp: answer{err: &domain.DispatchError{Detail: cause}}, fails: 2, want: "retry|retry|retry"},
		"permanent":                {erp: answer{err: &domain.DispatchError{Permanent: true, Detail: cause}}, want: "fail"},
		"transient":                {erp: answer{err: &domain.DispatchError{Detail: cause}}, want: "retry"},
		"unknown error":            {erp: answer{err: cause}, want: "retry"},
	} {
		queue := &recorder{failures: tc.fails}
		d := usecase.Dispatcher{Queue: queue, ERP: tc.erp, Lease: time.Minute, BaseDelay: time.Second, MaxDelay: 4 * time.Second}
		d.Dispatch(context.Background(), domain.Claim{Attempts: 10})

		if got := strings.Join(queue.calls, "|"); got != tc.want {
			t.Errorf("%s: calls %q, want %q", name, got, tc.want)
		}
		if strings.HasPrefix(tc.want, "retry") && (queue.delay <= 0 || queue.delay > 4*time.Second+time.Millisecond) {
			t.Errorf("%s: delay %v outside the backoff cap", name, queue.delay)
		}
	}
}

// The wait must grow with the attempt number, not stay at the base delay.
func TestRetryDelayGrowsWithAttempts(t *testing.T) {
	d := usecase.Dispatcher{ERP: answer{err: errors.New("x")}, Lease: time.Minute, BaseDelay: time.Second, MaxDelay: time.Minute}
	longest := func(attempt int) (max time.Duration) {
		for range 200 {
			queue := &recorder{}
			d.Queue = queue
			d.Dispatch(context.Background(), domain.Claim{Attempts: attempt})
			if queue.delay > max {
				max = queue.delay
			}
		}
		return max
	}
	if got := longest(1); got > time.Second+time.Millisecond {
		t.Errorf("attempt 1 waited %v, want at most 1s", got)
	}
	if got := longest(5); got <= 8*time.Second || got > 16*time.Second+time.Millisecond {
		t.Errorf("attempt 5 waited at most %v, want between 8s and 16s", got)
	}
}
