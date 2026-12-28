// Package pipeline runs the ingest pipeline of a tenant (ADR-0003, ADR-0004):
//
//	collect   -> copy new deliveries of every source into the bronze lake
//	             and record them as snapshots
//	transform -> DuckDB normalises them to gold FOCUS and mart files, with
//	             data quality checks; publish the manifest
//	mart      -> replace the changed billing periods in the PostgreSQL mart,
//	             one billing scope cell per source (no double counting)
//	reconcile -> compare each source with its provider's reference
//	analyze   -> anomalies and budget thresholds; emit events; finish the run
//
// Sources are isolated from each other: a source that fails (permissions,
// outage, unsupported schema, data quality) is recorded in its health and
// the run continues with the other sources and ends as "partial". The
// published data of a failed period stays as it was.
//
// Every step can run as its own ECS task started by Step Functions: the run
// record in ct.ingest_runs carries the state from one step to the next, and a
// step that already completed is skipped, so retries are safe. Locally, Run
// executes all steps in one process. A per-tenant lease ensures that only one
// run writes a tenant's lake and mart at a time.
package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

// Steps in order.
const (
	StepCollect   = "collect"
	StepTransform = "transform"
	StepMart      = "mart"
	StepReconcile = "reconcile"
	StepAnalyze   = "analyze"
	StepDone      = "done"
)

var stepOrder = map[string]int{StepCollect: 0, StepTransform: 1, StepMart: 2, StepReconcile: 3, StepAnalyze: 4, StepDone: 5}

// Analyzer runs after the mart is built, for example anomaly detection or
// budget tracking. Warnings are recorded on the run; an error fails the step.
type Analyzer interface {
	Name() string
	Analyze(ctx context.Context, tenant tenancy.ID, runID string, sources []dbgen.CtDataSource) ([]string, error)
}

// Retainer removes data that the tenant's retention no longer keeps
// (internal/governance). A failure is a warning of the run.
type Retainer interface {
	Retain(ctx context.Context, tenant tenancy.ID, runID string) error
}

// ErrBusy is returned when another run holds the tenant's pipeline lease.
var ErrBusy = errors.New("pipeline: another run of this tenant is in progress")

// TagKeysSetting is the tenant setting with the allocation tag keys copied
// into the mart, a JSON array such as ["user_project", "user_team"].
const TagKeysSetting = "cost.allocation_tag_keys"

// Transformer builds gold files; *transform.Engine implements it.
type Transformer interface {
	BuildPeriod(ctx context.Context, in transform.Input) (transform.Result, error)
}

// Pipeline holds the dependencies of every step.
type Pipeline struct {
	Pool *pgxpool.Pool
	Lake blob.Store // cell lake root; tenants live under tenants/<id>/
	// Adapters read the sources of each kind; a kind without an adapter is
	// reported as unsupported in the source's health.
	Adapters    map[provider.Kind]Adapter
	Policy      Policy      // data residency and transfer policy; nil allows every source
	Retention   Retainer    // tenant data retention, run by the analyze step; nil keeps everything
	Transformer Transformer // needed by the transform step only
	Analyzers   []Analyzer  // run by the analyze step, in order
	WorkDir     string
	Logger      *slog.Logger
	// LookbackMonths limits collection to the most recent billing periods.
	LookbackMonths int           // default 13
	LeaseDuration  time.Duration // default 2h
	// MaxDeliveryBytes rejects a delivery larger than this before it is
	// copied (resource exhaustion); default 50 GiB.
	MaxDeliveryBytes int64
	Now              func() time.Time
}

// State is what a run hands from one step to the next.
type State struct {
	Sources      []SourceState `json:"sources"`
	PublishedRun string        `json:"published_run,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
}

// SourceState lists the changed billing periods of one source.
type SourceState struct {
	SourceID string        `json:"source_id"`
	Provider string        `json:"provider,omitempty"`
	Kind     string        `json:"kind,omitempty"`
	Periods  []PeriodState `json:"periods"`
	// Deliveries is the number of billing periods with a complete delivery.
	Deliveries int      `json:"deliveries"`
	Failure    *failure `json:"failure,omitempty"` // the source could not be read
}

// PeriodState tracks one changed billing period through the steps.
type PeriodState struct {
	Period      string   `json:"billing_period"` // YYYY-MM
	ExecutionID string   `json:"execution_id"`
	SourceRows  int64    `json:"source_rows"`
	Bronze      []string `json:"bronze"`
	FocusKey    string   `json:"focus_key,omitempty"`
	FocusSHA    string   `json:"focus_sha256,omitempty"`
	FocusRows   int64    `json:"focus_rows,omitempty"`
	MartKey     string   `json:"mart_key,omitempty"`
	MartSHA     string   `json:"mart_sha256,omitempty"`
	MartRows    int64    `json:"mart_rows,omitempty"`
	Loaded      bool     `json:"loaded,omitempty"`
	// Snapshot of the delivery and how it was read.
	SnapshotID    string   `json:"snapshot_id,omitempty"`
	SchemaVersion string   `json:"schema_version,omitempty"`
	Format        string   `json:"format,omitempty"`
	Reported      *int64   `json:"reported_rows,omitempty"` // rows reported by the provider
	Conflicts     int      `json:"conflicts,omitempty"`
	Shadowed      int      `json:"shadowed,omitempty"`
	Failure       *failure `json:"failure,omitempty"`
}

// failed reports whether any source or period of the run failed.
func (s *State) failed() bool {
	for _, src := range s.Sources {
		if src.Failure != nil {
			return true
		}
		for _, p := range src.Periods {
			if p.Failure != nil {
				return true
			}
		}
	}
	return false
}

func (s *State) changedPeriods() int {
	n := 0
	for _, src := range s.Sources {
		n += len(src.Periods)
	}
	return n
}

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

// NewRunID returns a sortable, unique run identifier.
func NewRunID(now time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return "run-" + now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *Pipeline) lease() time.Duration {
	if p.LeaseDuration <= 0 {
		return 2 * time.Hour
	}
	return p.LeaseDuration
}

func (p *Pipeline) log(tenant tenancy.ID, runID string) *slog.Logger {
	return p.Logger.With(slog.String("tenant_id", tenant.String()), slog.String("run_id", runID))
}

// Start records a run and takes the tenant's pipeline lease. Starting a run
// that already exists is a no-op, so a retried first step is safe.
func (p *Pipeline) Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("pipeline: invalid run id %q", runID)
	}
	return db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		if err := p.acquire(ctx, q, runID); err != nil {
			return err
		}
		if _, err := q.CreateIngestRun(ctx, dbgen.CreateIngestRunParams{RunID: runID, Trigger: trigger}); err != nil && !db.IsNotFound(err) {
			return fmt.Errorf("pipeline: create run: %w", err)
		}
		return nil
	})
}

func (p *Pipeline) acquire(ctx context.Context, q *dbgen.Queries, runID string) error {
	_, err := q.AcquireLease(ctx, dbgen.AcquireLeaseParams{
		Name: "pipeline", Holder: runID, LeaseSeconds: int32(p.lease() / time.Second), //nolint:gosec // hours
	})
	if db.IsNotFound(err) {
		return ErrBusy
	}
	return err
}

// step loads the run, renews the lease and runs fn when the run is at or
// before this step. fn returns the new state; the run then moves to next.
func (p *Pipeline) step(ctx context.Context, tenant tenancy.ID, runID, name string,
	fn func(ctx context.Context, st *State) error) error {
	var (
		run dbgen.CtIngestRun
		st  State
	)
	err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if run, err = q.GetIngestRun(ctx, runID); err != nil {
			return fmt.Errorf("pipeline: load run %s: %w", runID, err)
		}
		if run.Status != "running" {
			return fmt.Errorf("pipeline: run %s is %s", runID, run.Status)
		}
		return p.acquire(ctx, q, runID)
	})
	if err != nil {
		return err
	}
	if stepOrder[run.Step] > stepOrder[name] {
		p.log(tenant, runID).InfoContext(ctx, "step already completed", slog.String("step", name))
		return nil
	}
	if err := json.Unmarshal(run.State, &st); err != nil {
		return fmt.Errorf("pipeline: decode run state: %w", err)
	}
	start := time.Now()
	if err := fn(ctx, &st); err != nil {
		return fmt.Errorf("pipeline: %s: %w", name, err)
	}
	next := map[string]string{StepCollect: StepTransform, StepTransform: StepMart, StepMart: StepReconcile,
		StepReconcile: StepAnalyze, StepAnalyze: StepAnalyze}[name]
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		return q.UpdateIngestRunStep(ctx, dbgen.UpdateIngestRunStepParams{RunID: runID, Step: next, State: raw})
	}); err != nil {
		return err
	}
	p.log(tenant, runID).InfoContext(ctx, "step completed", slog.String("step", name),
		slog.Int("changed_periods", st.changedPeriods()), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return nil
}

// Finish marks the run succeeded or failed and releases the lease.
func (p *Pipeline) Finish(ctx context.Context, tenant tenancy.ID, runID string, runErr error) error {
	return p.finish(ctx, tenant, runID, runErr, false)
}

func (p *Pipeline) finish(ctx context.Context, tenant tenancy.ID, runID string, runErr error, partial bool) error {
	status := "succeeded"
	if partial {
		status = "partial"
	}
	var msg *string
	if runErr != nil {
		status = "failed"
		m := runErr.Error()
		if len(m) > 4000 {
			m = m[:4000]
		}
		msg = &m
	}
	ctx = context.WithoutCancel(ctx)
	return db.InTenant(ctx, p.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.FinishIngestRun(ctx, dbgen.FinishIngestRunParams{RunID: runID, Status: status, Error: msg}); err != nil {
			return err
		}
		if msg != nil {
			short := *msg
			if len(short) > 300 {
				short = short[:300]
			}
			if _, err := events.Emit(ctx, q, events.Event{Type: events.IngestRunFailed, Severity: events.Warning,
				SubjectType: "ingest_run", SubjectID: runID, Payload: map[string]any{"run_id": runID, "error": short}}); err != nil {
				return err
			}
		}
		return q.ReleaseLease(ctx, dbgen.ReleaseLeaseParams{Name: "pipeline", Holder: runID})
	})
}

// Run executes every step in this process and finishes the run.
func (p *Pipeline) Run(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	if err := p.Start(ctx, tenant, runID, trigger); err != nil {
		return err
	}
	for _, step := range []func(context.Context, tenancy.ID, string) error{p.Collect, p.Transform, p.Mart, p.Reconcile, p.Analyze} {
		if err := step(ctx, tenant, runID); err != nil {
			if ferr := p.Finish(ctx, tenant, runID, err); ferr != nil {
				p.log(tenant, runID).ErrorContext(ctx, "record run failure failed", slog.Any("error", ferr))
			}
			return err
		}
	}
	return nil
}

// runDir is the work directory of one run; it is removed by the last step.
func (p *Pipeline) runDir(tenant tenancy.ID, runID string) string {
	return filepath.Join(p.WorkDir, tenant.String(), runID)
}

func (p *Pipeline) cleanup(tenant tenancy.ID, runID string) {
	_ = os.RemoveAll(p.runDir(tenant, runID))
}

func localName(key string) string {
	return strings.ReplaceAll(key, "/", "__")
}
