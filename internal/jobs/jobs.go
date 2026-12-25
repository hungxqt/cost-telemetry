// Package jobs is the PostgreSQL job queue (ADR-0003).
//
// Jobs live in ct.jobs, which is tenant-scoped with row level security. A job
// is enqueued in the same transaction as the business change that needs it,
// so a rolled-back change never leaves a job behind. Workers claim jobs with
// SELECT ... FOR UPDATE SKIP LOCKED inside the tenant's context and hold a
// lease that they extend while the handler runs. A job whose lease expires is
// claimed again, so every handler must be idempotent.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
)

// Job is a claimed job handed to a Handler.
type Job struct {
	ID          string
	Kind        string
	Payload     json.RawMessage
	Attempt     int // 1 for the first attempt
	MaxAttempts int
}

// Handler runs one job. It receives a context bound to the job's tenant and
// to the job timeout. Returning nil completes the job; an error retries it
// with backoff, unless the error is wrapped with Permanent.
type Handler func(ctx context.Context, job Job) error

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent marks err as not worth retrying: the job is marked dead at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// Options controls how a job is enqueued.
type Options struct {
	MaxAttempts int           // default 5, at most 50
	Delay       time.Duration // run no earlier than now + Delay
	// DedupeKey, when set, keeps at most one queued or running job per
	// (kind, DedupeKey). Enqueue then returns the existing job.
	DedupeKey string
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// Enqueue adds a job in the transaction of q, which must come from
// db.InTenant. It returns the job ID and whether a new job was created; with
// a DedupeKey that matches a pending job, the existing ID is returned.
func Enqueue(ctx context.Context, q *dbgen.Queries, kind string, payload any, opt Options) (string, bool, error) {
	if !kindPattern.MatchString(kind) {
		return "", false, fmt.Errorf("jobs: invalid kind %q", kind)
	}
	if opt.MaxAttempts == 0 {
		opt.MaxAttempts = 5
	}
	if opt.MaxAttempts < 1 || opt.MaxAttempts > 50 {
		return "", false, fmt.Errorf("jobs: max attempts %d outside [1, 50]", opt.MaxAttempts)
	}
	if opt.Delay < 0 {
		return "", false, errors.New("jobs: negative delay")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", false, fmt.Errorf("jobs: encode payload: %w", err)
	}
	var dedupe *string
	if opt.DedupeKey != "" {
		dedupe = &opt.DedupeKey
	}
	id, err := q.EnqueueJob(ctx, dbgen.EnqueueJobParams{
		Kind:         kind,
		Payload:      raw,
		MaxAttempts:  int32(opt.MaxAttempts),
		DelaySeconds: seconds(opt.Delay),
		DedupeKey:    dedupe,
	})
	switch {
	case err == nil:
		return id, true, nil
	case db.IsNotFound(err) && dedupe != nil:
		// ON CONFLICT DO NOTHING returned no row: a pending job exists.
		existing, ferr := q.FindPendingJob(ctx, dbgen.FindPendingJobParams{Kind: kind, DedupeKey: dedupe})
		if ferr != nil {
			return "", false, fmt.Errorf("jobs: find pending %s job: %w", kind, ferr)
		}
		return existing, false, nil
	default:
		return "", false, fmt.Errorf("jobs: enqueue %s: %w", kind, err)
	}
}

// seconds rounds d up to whole seconds and caps it at about 68 years.
func seconds(d time.Duration) int32 {
	if d <= 0 {
		return 0
	}
	s := (d + time.Second - 1) / time.Second
	if s > 1<<31-1 {
		return 1<<31 - 1
	}
	return int32(s)
}

// Backoff returns the delay before attempt n+1 after attempt n failed:
// 10s, 20s, 40s, ... capped at one hour.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := 10 * time.Second
	for i := 1; i < attempt && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}
