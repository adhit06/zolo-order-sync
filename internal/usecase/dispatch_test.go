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

// recorder notes which outcome the dispatcher wrote.
type recorder struct {
	usecase.Queue
	calls         []string
	delay         time.Duration
	rejectAnswers bool
	failures      int // writes that fail before one works
}

func (r *recorder) Succeed(_ context.Context, _ domain.Claim, answer []byte) error {
	r.calls = append(r.calls, "succeed "+string(answer))
	if r.failures > 0 {
		r.failures--
		return errors.New("broken connection")
	}
	if r.rejectAnswers && answer != nil {
		return errors.New("unsupported Unicode escape sequence")
	}
	return nil
}

func (r *recorder) Retry(_ context.Context, _ domain.Claim, d time.Duration, _, _ string) (domain.Status, error) {
	r.calls, r.delay = append(r.calls, "retry"), d
	return domain.StatusPending, nil
}

func (r *recorder) Fail(context.Context, domain.Claim, string, string) error {
	r.calls = append(r.calls, "fail")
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
		erp    answer
		reject bool
		fails  int
		want   string
	}{
		"success":           {erp: answer{body: "{}"}, want: "succeed {}"},
		"unstorable answer": {erp: answer{body: "{}"}, reject: true, want: "succeed {}|succeed {}|succeed "},
		"one failed write":  {erp: answer{body: "{}"}, fails: 1, want: "succeed {}|succeed {}"},
		"permanent":         {erp: answer{err: &domain.DispatchError{Permanent: true, Detail: cause}}, want: "fail"},
		"transient":         {erp: answer{err: &domain.DispatchError{Detail: cause}}, want: "retry"},
		"unknown error":     {erp: answer{err: cause}, want: "retry"},
	} {
		queue := &recorder{rejectAnswers: tc.reject, failures: tc.fails}
		d := usecase.Dispatcher{Queue: queue, ERP: tc.erp, BaseDelay: time.Second, MaxDelay: 4 * time.Second}
		d.Dispatch(context.Background(), domain.Claim{Attempts: 10})

		if got := strings.Join(queue.calls, "|"); got != tc.want {
			t.Errorf("%s: calls %q, want %q", name, got, tc.want)
		}
		if tc.want == "retry" && (queue.delay <= 0 || queue.delay > 4*time.Second+time.Millisecond) {
			t.Errorf("%s: delay %v outside the backoff cap", name, queue.delay)
		}
	}
}

// The wait must grow with the attempt number, not stay at the base delay.
func TestRetryDelayGrowsWithAttempts(t *testing.T) {
	d := usecase.Dispatcher{ERP: answer{err: errors.New("x")}, BaseDelay: time.Second, MaxDelay: time.Minute}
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
