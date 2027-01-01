package domain

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"time"
)

// Claim is a job that a worker holds under a lease.
type Claim struct {
	JobID       int64
	OrderID     string
	TenantID    string
	Payload     json.RawMessage
	Attempts    int // including this one
	MaxAttempts int
	// LeaseToken changes on every claim. A worker that lost its lease holds an
	// old token and can no longer write to the job.
	LeaseToken string
	// TraceContext is the W3C traceparent saved at enqueue.
	TraceContext string
	QueuedAt     time.Time // when it was submitted, or last replayed
}

// Reaped is a job taken back from a worker whose lease expired.
type Reaped struct {
	OrderID      string
	TenantID     string
	Status       Status // pending, or dead if no attempts are left
	Attempts     int
	TraceContext string
}

var ErrLeaseLost = errors.New("lease lost: another claim owns this job")

// DispatchError says why an order did not reach the ERP.
type DispatchError struct {
	Permanent bool
	// OutcomeUnknown: the ERP may have booked the order all the same.
	OutcomeUnknown bool
	Public         string // shown to order takers
	Detail         error  // for operators
}

func (e *DispatchError) Error() string { return e.Public + ": " + e.Detail.Error() }
func (e *DispatchError) Unwrap() error { return e.Detail }

// The retry budget. It has to outlast an ERP outage of ten minutes: with these
// numbers a job gives up after about 18 minutes, and almost never before 10.
const (
	MaxAttempts = 25
	RetryBase   = time.Second
	RetryMax    = 2 * time.Minute
)

// Backoff returns how long to wait after the given attempt (1-based), using
// "full jitter": a random delay up to an exponentially growing ceiling. Without
// the randomness, every job that failed during an outage would come back at the
// same moment and hit the recovering ERP together.
func Backoff(attempt int, base, max time.Duration) time.Duration {
	ceiling := base
	for i := 1; i < attempt && ceiling < max; i++ {
		ceiling *= 2
	}
	return rand.N(min(ceiling, max)) + time.Millisecond
}
