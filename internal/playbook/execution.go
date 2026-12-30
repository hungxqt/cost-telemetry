package playbook

import (
	"slices"
	"time"
)

// Statuses of an execution.
const (
	ExecPending     = "pending"
	ExecPrechecking = "prechecking"
	ExecStarting    = "starting"
	ExecRunning     = "running"
	ExecSucceeded   = "succeeded"
	ExecFailed      = "failed"
	ExecBlocked     = "blocked"
	ExecTimedOut    = "timed_out"
	ExecCancelled   = "cancelled"
	ExecUnknown     = "unknown"
)

// Modes of an execution.
const (
	ExecManual  = "manual"
	ExecManaged = "managed"
)

// transitions is the state machine of an execution. An execution is not an
// action: the action keeps its own seven statuses and only learns the result
// (implemented, rolled back).
//
// starting is written before the provider is called. An execution found in
// starting was either never sent or sent without its answer being recorded,
// so the engine looks the automation up before it calls the provider again
// with the same client token. unknown is a stop state that only a person
// leaves, after looking at the customer's account.
//
// failed before starting is the sweep giving up an execution that no task
// picked up: nothing was sent to the provider, and the resource is free.
var transitions = map[string][]string{
	ExecPending:     {ExecPrechecking, ExecCancelled, ExecFailed},
	ExecPrechecking: {ExecStarting, ExecBlocked, ExecCancelled, ExecFailed},
	ExecStarting:    {ExecRunning, ExecFailed, ExecUnknown},
	ExecRunning:     {ExecSucceeded, ExecFailed, ExecTimedOut, ExecCancelled, ExecUnknown},
	ExecUnknown:     {ExecSucceeded, ExecFailed},
}

// CanTransition reports whether an execution may move from one status to another.
func CanTransition(from, to string) bool { return slices.Contains(transitions[from], to) }

// ExecActive reports whether the engine still advances an execution. No
// other managed execution may start on its resource meanwhile; neither may
// one start while an execution on the resource is unknown and unresolved
// (the resource lock in the database covers both).
func ExecActive(status string) bool {
	return slices.Contains([]string{ExecPending, ExecPrechecking, ExecStarting, ExecRunning}, status)
}

// ExecFinal reports whether the status is a stop state. unknown is one, but
// a person can still resolve it.
func ExecFinal(status string) bool { return !ExecActive(status) }

// States of an automation as a provider reports it, reduced to what the
// engine acts on.
const (
	RunRunning   = "running"
	RunWaiting   = "waiting" // paused for a person in the customer's account (aws:approve)
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunTimedOut  = "timed_out"
	RunCancelled = "cancelled"
)

// Engine timing. One task run watches an automation for at most PollBudget;
// after that the sweep job calls the engine again when NextCheck is due.
const (
	PollInterval     = 15 * time.Second
	PollBudget       = 10 * time.Minute
	MaxStartAttempts = 6
	// WaitingTimeout bounds an automation that waits for an approval in the
	// customer's account, the default of aws:approve.
	WaitingTimeout = 7 * 24 * time.Hour
	// HeartbeatTimeout is when the sweep takes an execution whose task died.
	HeartbeatTimeout = 10 * time.Minute
	// StartDeadline is when the sweep gives up an execution that no task
	// picked up, for example because the cell cannot launch the task. Nothing
	// reached the provider, so the execution fails and frees its resource.
	StartDeadline = time.Hour
	// EngineSilence is when an execution past its start, whose engine has
	// not reported for this long, ends as unknown: the automation may be
	// running, and only a person can tell.
	EngineSilence = 6 * time.Hour
	// InspectTimeout is when a plan still being inspected is given up.
	InspectTimeout = 30 * time.Minute
	// VerifyRetry is when a pending verification is tried again, at most
	// MaxVerifyAttempts times.
	VerifyRetry       = 30 * time.Minute
	MaxVerifyAttempts = 3
)

// NextCheck returns how long to wait before the engine looks at an
// execution again after checks earlier looks: 2, 4, 8, 16 and then 30 minutes.
func NextCheck(checks int) time.Duration {
	d := 2 * time.Minute
	for i := 0; i < checks && d < 30*time.Minute; i++ {
		d *= 2
	}
	return min(d, 30*time.Minute)
}
