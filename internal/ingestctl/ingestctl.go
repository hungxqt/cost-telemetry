// Package ingestctl lets the API list pipeline runs and request new ones
// without importing the pipeline, which links DuckDB. A request is an
// ingest.start job; the worker (Step Functions) or "ingest work" (local)
// turns it into a run.
package ingestctl

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// JobKind is the job that asks for a pipeline run.
const JobKind = "ingest.start"

// JobPayload is the payload of an ingest.start job.
type JobPayload struct {
	Trigger string `json:"trigger"` // "manual" or "schedule"
}

// RunSummary is an ingest run as shown to users.
type RunSummary struct {
	RunID      string     `json:"run_id"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	Step       string     `json:"step"`
	Error      *string    `json:"error,omitempty"`
	Periods    int        `json:"changed_periods"`
	Warnings   []string   `json:"warnings"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// runState is the part of pipeline.State that summaries need.
type runState struct {
	Sources []struct {
		Periods []json.RawMessage `json:"periods"`
	} `json:"sources"`
	Warnings []string `json:"warnings"`
}

// Control lists runs and requests new ones.
type Control struct {
	Pool *pgxpool.Pool
}

// ListRuns returns the latest runs of a tenant, newest first.
func (c Control) ListRuns(ctx context.Context, tenant tenancy.ID, limit int) ([]RunSummary, error) {
	out := []RunSummary{}
	err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListIngestRuns(ctx, int32(min(max(limit, 1), 100)))
		if err != nil {
			return err
		}
		for _, r := range rows {
			var st runState
			_ = json.Unmarshal(r.State, &st)
			periods := 0
			for _, s := range st.Sources {
				periods += len(s.Periods)
			}
			warnings := st.Warnings
			if warnings == nil {
				warnings = []string{}
			}
			out = append(out, RunSummary{
				RunID: r.RunID, Trigger: r.Trigger, Status: r.Status, Step: r.Step, Error: r.Error,
				Periods: periods, Warnings: warnings, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
			})
		}
		return nil
	})
	return out, err
}

// RequestRun enqueues an ingest.start job. At most one request is pending
// per tenant; a second request returns the pending job with created false.
func (c Control) RequestRun(ctx context.Context, tenant tenancy.ID, trigger string) (string, bool, error) {
	var (
		id      string
		created bool
	)
	err := db.InTenant(ctx, c.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		id, created, err = jobs.Enqueue(ctx, q, JobKind, JobPayload{Trigger: trigger},
			jobs.Options{MaxAttempts: 6, DedupeKey: "pipeline"})
		return err
	})
	return id, created, err
}
