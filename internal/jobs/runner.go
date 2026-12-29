package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/logging"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Runner claims and runs jobs for every active tenant of the cell.
//
// Claiming happens per tenant inside db.InTenant, so the runner never reads
// jobs without a tenant context. A cell serves few tenants (ADR-0001), so one
// claim query per tenant and poll is cheap; revisit for pooled cells.
type Runner struct {
	Pool     *pgxpool.Pool
	Logger   *slog.Logger
	Handlers map[string]Handler
	// Owner identifies this process in lease_owner, for example the ECS task ID.
	Owner string

	Concurrency   int           // jobs running at once; default 4
	PollInterval  time.Duration // default 2s
	LeaseDuration time.Duration // default 60s; extended every third of it
	JobTimeout    time.Duration // default 15m
	// ShutdownGrace is how long running jobs may continue after ctx is
	// cancelled before their contexts are cancelled too. Default 20s.
	ShutdownGrace time.Duration
}

func (r *Runner) defaults() error {
	if r.Pool == nil || r.Logger == nil {
		return errors.New("jobs: runner needs Pool and Logger")
	}
	if len(r.Handlers) == 0 {
		return errors.New("jobs: runner has no handlers")
	}
	for kind := range r.Handlers {
		if !kindPattern.MatchString(kind) {
			return fmt.Errorf("jobs: invalid handler kind %q", kind)
		}
	}
	if r.Owner == "" {
		return errors.New("jobs: runner needs an Owner")
	}
	if r.Concurrency <= 0 {
		r.Concurrency = 4
	}
	if r.PollInterval <= 0 {
		r.PollInterval = 2 * time.Second
	}
	if r.LeaseDuration < 3*time.Second {
		r.LeaseDuration = 60 * time.Second
	}
	if r.JobTimeout <= 0 {
		r.JobTimeout = 15 * time.Minute
	}
	if r.ShutdownGrace <= 0 {
		r.ShutdownGrace = 20 * time.Second
	}
	return nil
}

// Run polls until ctx is cancelled, then stops claiming and waits for running
// jobs for at most ShutdownGrace.
func (r *Runner) Run(ctx context.Context) error {
	if err := r.defaults(); err != nil {
		return err
	}
	kinds := make([]string, 0, len(r.Handlers))
	for k := range r.Handlers {
		kinds = append(kinds, k)
	}

	// Job contexts outlive ctx by ShutdownGrace so that SIGTERM lets them finish.
	jobsCtx, cancelJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelJobs()

	slots := make(chan struct{}, r.Concurrency)
	var wg sync.WaitGroup
	ticker := time.NewTicker(r.PollInterval)
	defer ticker.Stop()

	r.Logger.InfoContext(ctx, "job runner started", slog.Any("kinds", kinds), slog.Int("concurrency", r.Concurrency))
	for {
		if _, err := r.poll(ctx, jobsCtx, kinds, slots, &wg); err != nil && ctx.Err() == nil {
			r.Logger.WarnContext(ctx, "job poll failed", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			r.Logger.InfoContext(ctx, "job runner stopping; waiting for running jobs", slog.Duration("grace", r.ShutdownGrace))
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(r.ShutdownGrace):
				cancelJobs()
				<-done
			}
			return nil
		case <-ticker.C:
		}
	}
}

// RunOnce claims and runs at most one batch for every tenant and waits for it.
// Tests and one-shot commands use it.
func (r *Runner) RunOnce(ctx context.Context) error {
	if err := r.defaults(); err != nil {
		return err
	}
	kinds := make([]string, 0, len(r.Handlers))
	for k := range r.Handlers {
		kinds = append(kinds, k)
	}
	slots := make(chan struct{}, r.Concurrency)
	var wg sync.WaitGroup
	_, err := r.poll(ctx, ctx, kinds, slots, &wg)
	wg.Wait()
	return err
}

// Drain claims and runs jobs until a poll finds none, then returns the
// number of jobs it ran. A Container Apps job execution uses it to empty
// the queue and exit (ADR-0015). A failed poll stops the drain.
func (r *Runner) Drain(ctx context.Context) (int, error) {
	if err := r.defaults(); err != nil {
		return 0, err
	}
	kinds := make([]string, 0, len(r.Handlers))
	for k := range r.Handlers {
		kinds = append(kinds, k)
	}
	slots := make(chan struct{}, r.Concurrency)
	total := 0
	for ctx.Err() == nil {
		var wg sync.WaitGroup
		n, err := r.poll(ctx, ctx, kinds, slots, &wg)
		wg.Wait()
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
	}
	return total, ctx.Err()
}

// poll claims jobs for every tenant while slots are free and returns how many
// it started.
func (r *Runner) poll(ctx, jobsCtx context.Context, kinds []string, slots chan struct{}, wg *sync.WaitGroup) (int, error) {
	tenants, err := dbgen.New(r.Pool).ListActiveTenantIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list tenants: %w", err)
	}
	var errs []error
	started := 0
	for _, t := range tenants {
		free := cap(slots) - len(slots)
		if free == 0 {
			return started, nil
		}
		tenant := tenancy.ID(t)
		var claimed []dbgen.ClaimJobsRow
		err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
			if n, err := q.KillExhaustedJobs(ctx); err != nil {
				return err
			} else if n > 0 {
				r.Logger.WarnContext(ctx, "jobs marked dead after their lease expired", slog.String("tenant_id", t), slog.Int64("jobs", n))
			}
			claimed, err = q.ClaimJobs(ctx, dbgen.ClaimJobsParams{
				Kinds:        kinds,
				MaxJobs:      int32(free), //nolint:gosec // bounded by Concurrency
				Owner:        r.Owner,
				LeaseSeconds: seconds(r.LeaseDuration),
			})
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("tenant %s: %w", t, err))
			continue
		}
		for _, c := range claimed {
			started++
			slots <- struct{}{}
			wg.Add(1)
			job := Job{ID: c.JobID, Kind: c.Kind, Payload: c.Payload, Attempt: int(c.Attempts), MaxAttempts: int(c.MaxAttempts)}
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				r.execute(jobsCtx, tenant, job)
			}()
		}
	}
	return started, errors.Join(errs...)
}

func (r *Runner) execute(parent context.Context, tenant tenancy.ID, job Job) {
	ctx := tenancy.WithID(parent, tenant)
	ctx = logging.WithAttrs(ctx, slog.String("tenant_id", tenant.String()), slog.String("job_id", job.ID),
		slog.String("job_kind", job.Kind), slog.Int("attempt", job.Attempt))
	ctx, cancel := context.WithTimeout(ctx, r.JobTimeout)
	defer cancel()

	stopHeartbeat := r.heartbeat(ctx, tenant, job.ID)
	start := time.Now()
	err := r.safeRun(ctx, job)
	stopHeartbeat()

	// Record the outcome even when the job context has expired.
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelRecord()
	if err == nil {
		r.complete(recordCtx, tenant, job, time.Since(start))
		return
	}
	r.fail(recordCtx, tenant, job, err)
}

func (r *Runner) safeRun(ctx context.Context, job Job) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("handler panic: %v", rec)
		}
	}()
	h, ok := r.Handlers[job.Kind]
	if !ok {
		return Permanent(fmt.Errorf("no handler for kind %q", job.Kind))
	}
	return h(ctx, job)
}

// heartbeat extends the lease every third of LeaseDuration until stopped.
func (r *Runner) heartbeat(ctx context.Context, tenant tenancy.ID, jobID string) func() {
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(r.LeaseDuration / 3)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				var n int64
				err := db.InTenant(hbCtx, r.Pool, tenant, func(q *dbgen.Queries) error {
					var err error
					n, err = q.ExtendJobLease(hbCtx, dbgen.ExtendJobLeaseParams{
						JobID: jobID, Owner: r.Owner, LeaseSeconds: seconds(r.LeaseDuration),
					})
					return err
				})
				if err != nil && hbCtx.Err() == nil {
					r.Logger.WarnContext(hbCtx, "extend job lease failed", slog.Any("error", err))
				} else if err == nil && n == 0 {
					r.Logger.WarnContext(hbCtx, "job lease lost; another worker may run the job again")
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *Runner) complete(ctx context.Context, tenant tenancy.ID, job Job, took time.Duration) {
	var n int64
	err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		n, err = q.CompleteJob(ctx, dbgen.CompleteJobParams{JobID: job.ID, Owner: r.Owner})
		return err
	})
	switch {
	case err != nil:
		r.Logger.ErrorContext(ctx, "record job completion failed", slog.Any("error", err))
	case n == 0:
		r.Logger.WarnContext(ctx, "job finished after its lease was lost")
	default:
		r.Logger.InfoContext(ctx, "job succeeded", slog.Int64("duration_ms", took.Milliseconds()))
	}
}

func (r *Runner) fail(ctx context.Context, tenant tenancy.ID, job Job, jobErr error) {
	msg := jobErr.Error()
	if len(msg) > 4000 {
		msg = msg[:4000]
	}
	var status string
	err := db.InTenant(ctx, r.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		status, err = q.FailJob(ctx, dbgen.FailJobParams{
			JobID:             job.ID,
			Owner:             r.Owner,
			Error:             msg,
			Permanent:         IsPermanent(jobErr),
			RetryAfterSeconds: seconds(Backoff(job.Attempt)),
		})
		return err
	})
	switch {
	case db.IsNotFound(err):
		r.Logger.WarnContext(ctx, "job failed after its lease was lost", slog.Any("error", jobErr))
	case err != nil:
		r.Logger.ErrorContext(ctx, "record job failure failed", slog.Any("error", err), slog.Any("job_error", jobErr))
	case status == "dead":
		r.Logger.ErrorContext(ctx, "job is dead", slog.Any("error", jobErr), slog.String("alarm", "job_dead"))
	default:
		r.Logger.WarnContext(ctx, "job failed; will retry", slog.Any("error", jobErr), slog.Duration("retry_after", Backoff(job.Attempt)))
	}
}
