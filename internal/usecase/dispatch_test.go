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
}

func (r *recorder) Succeed(_ context.Context, _ domain.Claim, answer []byte) error {
	r.calls = append(r.calls, "succeed "+string(answer))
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
		want   string
	}{
		"success":           {erp: answer{body: "{}"}, want: "succeed {}"},
		"unstorable answer": {erp: answer{body: "{}"}, reject: true, want: "succeed {}|succeed "},
		"permanent":         {erp: answer{err: &domain.DispatchError{Permanent: true, Detail: cause}}, want: "fail"},
		"transient":         {erp: answer{err: &domain.DispatchError{Detail: cause}}, want: "retry"},
		"unknown error":     {erp: answer{err: cause}, want: "retry"},
	} {
		queue := &recorder{rejectAnswers: tc.reject}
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
