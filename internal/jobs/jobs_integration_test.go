//go:build integration

package jobs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func enqueue(t *testing.T, e dbtest.Env, tenant tenancy.ID, kind string, opt jobs.Options) string {
	t.Helper()
	var id string
	err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		var err error
		id, _, err = jobs.Enqueue(context.Background(), q, kind, map[string]string{"k": "v"}, opt)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func job(t *testing.T, e dbtest.Env, tenant tenancy.ID, id string) dbgen.CtJob {
	t.Helper()
	var j dbgen.CtJob
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		var err error
		j, err = q.GetJob(context.Background(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return j
}

func runner(e dbtest.Env, owner string, h map[string]jobs.Handler) *jobs.Runner {
	return &jobs.Runner{
		Pool: e.App, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Handlers: h, Owner: owner,
		LeaseDuration: 3 * time.Second, JobTimeout: 10 * time.Second,
	}
}

func TestQueueLifecycle(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	a := e.Tenant(t, "tenant-a")
	b := e.Tenant(t, "tenant-b")

	okID := enqueue(t, e, a, "test.ok", jobs.Options{})
	failID := enqueue(t, e, a, "test.fail", jobs.Options{MaxAttempts: 2})
	permID := enqueue(t, e, b, "test.permanent", jobs.Options{MaxAttempts: 5})

	// A dedupe key returns the pending job instead of creating a second one.
	d1 := enqueue(t, e, a, "test.ok", jobs.Options{DedupeKey: "same"})
	d2 := enqueue(t, e, a, "test.ok", jobs.Options{DedupeKey: "same"})
	if d1 != d2 {
		t.Errorf("dedupe created two jobs: %s, %s", d1, d2)
	}

	var seenTenants atomic.Int32
	r := runner(e, "worker-1", map[string]jobs.Handler{
		"test.ok": func(ctx context.Context, _ jobs.Job) error {
			if _, err := tenancy.FromContext(ctx); err == nil {
				seenTenants.Add(1)
			}
			return nil
		},
		"test.fail":      func(context.Context, jobs.Job) error { return errors.New("transient") },
		"test.permanent": func(context.Context, jobs.Job) error { return jobs.Permanent(errors.New("bad input")) },
	})
	if err := r.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	if got := job(t, e, a, okID).Status; got != "succeeded" {
		t.Errorf("ok job status = %s", got)
	}
	if seenTenants.Load() != 2 {
		t.Errorf("handlers saw a tenant context %d times, want 2", seenTenants.Load())
	}
	f := job(t, e, a, failID)
	if f.Status != "queued" || f.Attempts != 1 || f.LastError == nil || !f.RunAfter.After(time.Now()) {
		t.Errorf("failed job should be requeued with backoff: %+v", f)
	}
	if got := job(t, e, b, permID).Status; got != "dead" {
		t.Errorf("permanent failure status = %s, want dead", got)
	}

	// Make the retry due and run it again: the second failure exhausts it.
	dbtest.ExecInTenant(t, e.App, a, `UPDATE ct.jobs SET run_after = now() - interval '1 second' WHERE status = 'queued'`)
	if err := r.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if f := job(t, e, a, failID); f.Status != "dead" || f.Attempts != 2 {
		t.Errorf("exhausted job: status %s attempts %d, want dead after 2", f.Status, f.Attempts)
	}

	// Tenant B cannot see tenant A's jobs.
	err := db.InTenant(ctx, e.App, b, func(q *dbgen.Queries) error {
		_, err := q.GetJob(ctx, okID)
		return err
	})
	if !db.IsNotFound(err) {
		t.Errorf("tenant B read tenant A's job: err = %v", err)
	}
}

func TestExpiredLeaseIsReclaimed(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	a := e.Tenant(t, "tenant-a")
	id := enqueue(t, e, a, "test.slow", jobs.Options{MaxAttempts: 3})

	// Simulate a worker that claimed the job and died.
	err := db.InTenant(ctx, e.App, a, func(q *dbgen.Queries) error {
		rows, err := q.ClaimJobs(ctx, dbgen.ClaimJobsParams{Kinds: []string{"test.slow"}, MaxJobs: 1, Owner: "dead-worker", LeaseSeconds: 1})
		if err == nil && len(rows) != 1 {
			t.Fatalf("claimed %d jobs, want 1", len(rows))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	dbtest.ExecInTenant(t, e.App, a, `UPDATE ct.jobs SET lease_until = now() - interval '1 second'`)

	var ran atomic.Int32
	r := runner(e, "worker-2", map[string]jobs.Handler{
		"test.slow": func(context.Context, jobs.Job) error { ran.Add(1); return nil },
	})
	if err := r.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != 1 {
		t.Fatalf("reclaimed job ran %d times", ran.Load())
	}
	j := job(t, e, a, id)
	if j.Status != "succeeded" || j.Attempts != 2 {
		t.Errorf("reclaimed job: status %s attempts %d, want succeeded after 2", j.Status, j.Attempts)
	}

	// The dead worker can no longer record an outcome for the job.
	err = db.InTenant(ctx, e.App, a, func(q *dbgen.Queries) error {
		n, err := q.CompleteJob(ctx, dbgen.CompleteJobParams{JobID: id, Owner: "dead-worker"})
		if err == nil && n != 0 {
			t.Error("stale lease owner completed the job")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLeaseIsExclusivePerTenant(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	a := e.Tenant(t, "tenant-a")
	acquire := func(holder string) bool {
		var ok bool
		err := db.InTenant(ctx, e.App, a, func(q *dbgen.Queries) error {
			_, err := q.AcquireLease(ctx, dbgen.AcquireLeaseParams{Name: "pipeline", Holder: holder, LeaseSeconds: 60})
			if db.IsNotFound(err) {
				return nil
			}
			ok = err == nil
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !acquire("run-1") {
		t.Fatal("a free lease must be acquirable")
	}
	if !acquire("run-1") {
		t.Fatal("the holder must be able to renew its lease")
	}
	if acquire("run-2") {
		t.Fatal("a second holder acquired a held lease")
	}
	dbtest.ExecInTenant(t, e.App, a, `UPDATE ct.tenant_leases SET lease_until = now() - interval '1 second'`)
	if !acquire("run-2") {
		t.Fatal("an expired lease must be acquirable")
	}
}

func TestDrainRunsUntilTheQueueIsEmpty(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	a := e.Tenant(t, "tenant-a")
	b := e.Tenant(t, "tenant-b")
	for i := 0; i < 3; i++ {
		enqueue(t, e, a, "test.drain", jobs.Options{})
	}
	enqueue(t, e, b, "test.drain", jobs.Options{})
	var ran atomic.Int32
	var chained atomic.Bool
	r := runner(e, "drain", map[string]jobs.Handler{"test.drain": func(ctx context.Context, _ jobs.Job) error {
		ran.Add(1)
		// A job enqueued while draining is also run before Drain returns.
		if chained.CompareAndSwap(false, true) {
			tenant, err := tenancy.FromContext(ctx)
			if err != nil {
				return err
			}
			return db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
				_, _, err := jobs.Enqueue(ctx, q, "test.drain", map[string]string{}, jobs.Options{})
				return err
			})
		}
		return nil
	}})
	r.Concurrency = 2
	n, err := r.Drain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 || ran.Load() != 5 {
		t.Fatalf("drain ran %d jobs (handler %d), want 5", n, ran.Load())
	}
	if n, err := r.Drain(ctx); err != nil || n != 0 {
		t.Fatalf("second drain = %d, %v; want 0", n, err)
	}
}
