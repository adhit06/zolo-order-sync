package domain

import "time"

type Status string

const (
	StatusPending   Status = "pending"
	StatusInFlight  Status = "in_flight"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed" // bad data, retrying cannot help
	StatusDead      Status = "dead"   // retry budget used up
)

// Job is the sync state of one order.
type Job struct {
	OrderID     string
	TenantID    string
	Status      Status
	Attempts    int
	MaxAttempts int
	// LastError is shown to order takers. Whoever writes it must keep
	// internals out; details go to error_detail and the logs.
	LastError string
	UpdatedAt time.Time
}

// QueueStats describes the unfinished jobs.
type QueueStats struct {
	Jobs      map[Status]int
	OldestAge time.Duration // of pending and in-flight jobs
	// Orders whose SyncTarget ran out during the last SyncWindow, and how many
	// of them were not in the ERP by then.
	Due, Late int
}

// The promise to customers, see RUNBOOK.md: 99% of orders reach the ERP within
// SyncTarget of being submitted. The alerts in ops/prometheus measure it, and
// count on SyncWindow.
const (
	SyncTarget = 5 * time.Minute
	SyncWindow = 5 * time.Minute
)
