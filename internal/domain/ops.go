package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// JobDetail is everything an operator may want to know about a job.
type JobDetail struct {
	Job
	ErrorDetail  string
	TraceID      string
	ERPReference string
	// OutcomeUnknown: at least one attempt ended without telling us whether the
	// ERP booked the order.
	OutcomeUnknown bool
	Payload        json.RawMessage
	CreatedAt      time.Time
	RunAfter       time.Time
	LeaseOwner     string
	LeaseUntil     *time.Time
	ReplayedAt     *time.Time
	ReplayedBy     string
}

// ReplayFilter selects unsuccessful jobs. Empty fields match everything.
type ReplayFilter struct {
	TenantID string
	Error    string // part of the public or the operator's message
}

// FailureGroup counts unsuccessful jobs that failed the same way.
type FailureGroup struct {
	TenantID string
	Status   Status
	Reason   string
	Jobs     int
	Unknown  int // of these, how many the ERP may have booked
}

// QueueOverview is the whole queue at a glance.
type QueueOverview struct {
	QueueStats
	ExpiredLeases int // should be zero: a worker takes these back within seconds
	Failures      []FailureGroup
}

// Session is a database connection that is in a transaction.
type Session struct {
	PID      int
	OpenFor  time.Duration
	WaitsFor []int // the sessions that hold a lock it needs
	State    string
	Query    string // the current or the last one
}

var (
	// ErrJobChanged means somebody or something else got there first.
	ErrJobChanged     = errors.New("the job changed in the meantime, look at it again")
	ErrOutcomeUnknown = errors.New("the ERP may already have this order: look for it there first")
)

// CheckSettled reports whether an operator may decide what happens to the job.
// Everything else is either done or still being worked on.
func (j JobDetail) CheckSettled() error {
	if j.Status != StatusDead && j.Status != StatusFailed {
		return fmt.Errorf("the job is %s, only dead and failed jobs can be changed", j.Status)
	}
	return nil
}

// CheckReplay reports whether the order may be sent again. erpChecked is the
// operator's word that the ERP does not have it. Automatic retries do not ask:
// they follow within minutes and rely on the ERP recognising the order id. A
// replay can come days later, when an ERP may have forgotten it.
func (j JobDetail) CheckReplay(erpChecked bool) error {
	if err := j.CheckSettled(); err != nil {
		return err
	}
	if j.OutcomeUnknown && !erpChecked {
		return ErrOutcomeUnknown
	}
	return nil
}

// SeenCode identifies jobs as they were when an operator looked at them: it
// changes with the jobs, and with any change to one of them.
func SeenCode(jobs ...JobDetail) string {
	h := sha256.New()
	for _, j := range jobs {
		fmt.Fprintf(h, "%q %d\n", j.OrderID, j.UpdatedAt.UnixMicro())
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}

// TraceIDOf takes the trace id out of a W3C traceparent.
func TraceIDOf(traceparent string) string {
	if parts := strings.Split(traceparent, "-"); len(parts) == 4 {
		return parts[1]
	}
	return ""
}
