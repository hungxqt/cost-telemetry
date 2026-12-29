package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// ExecuteKind is the job that an ingest job execution of an Azure cell
// runs in its own process (ADR-0015): one pipeline run or connection test.
const ExecuteKind = "pipeline.execute"

// ContainerAppsAPIVersion is the Container Apps ARM version of Jobs - Start.
const ContainerAppsAPIVersion = "2026-07-01"

// ExecutePayload is the payload of ExecuteKind.
type ExecutePayload struct {
	Mode     string `json:"mode"` // "run" or "check"
	RunID    string `json:"run_id"`
	Trigger  string `json:"trigger,omitempty"`
	SourceID string `json:"source_id,omitempty"`
}

// ContainerAppsStarter queues the run as an ExecuteKind job and starts an
// execution of the cell's ingest Container Apps job, which drains the queue.
// The start request carries no template override, so the worker's identity
// needs only Microsoft.App/jobs/start/action and cannot change what the job
// runs. The run ID is the dedupe key of the queued job: queuing the same run
// twice keeps one job.
type ContainerAppsStarter struct {
	Pool *pgxpool.Pool
	// JobID is the ARM resource ID of the ingest job.
	JobID string
	// Token returns an Azure Resource Manager access token.
	Token  func(context.Context) (string, error)
	HTTP   *http.Client
	Logger *slog.Logger
	// Endpoint is https://management.azure.com; overridden in tests only.
	Endpoint string
}

// Start implements Starter.
func (s ContainerAppsStarter) Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	return s.queue(ctx, tenant, ExecutePayload{Mode: "run", RunID: runID, Trigger: trigger})
}

// StartCheck implements CheckStarter.
func (s ContainerAppsStarter) StartCheck(ctx context.Context, tenant tenancy.ID, runID, sourceID string) error {
	return s.queue(ctx, tenant, ExecutePayload{Mode: "check", RunID: runID, Trigger: "manual", SourceID: sourceID})
}

func (s ContainerAppsStarter) queue(ctx context.Context, tenant tenancy.ID, p ExecutePayload) error {
	if !runIDPattern.MatchString(p.RunID) {
		return fmt.Errorf("pipeline: invalid run id %q", p.RunID)
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		// Attempts only wait for another run of the tenant to finish (ErrBusy);
		// a failed run is recorded as failed and is not retried.
		_, _, err := jobs.Enqueue(ctx, q, ExecuteKind, p, jobs.Options{MaxAttempts: 10, DedupeKey: p.RunID})
		return err
	})
	if err != nil {
		return fmt.Errorf("pipeline: queue %s: %w", p.RunID, err)
	}
	// The run is queued. If the start request fails, the scheduled drain
	// execution picks it up; returning an error here would retry this job
	// with a new run ID and run the pipeline twice.
	if err := s.kick(ctx); err != nil && s.Logger != nil {
		s.Logger.WarnContext(ctx, "could not start the ingest job; the scheduled drain will run the queued run",
			slog.String("run_id", p.RunID), slog.Any("error", err))
	}
	return nil
}

// kick starts one execution of the ingest job with its saved template.
func (s ContainerAppsStarter) kick(ctx context.Context) error {
	if !strings.HasPrefix(s.JobID, "/subscriptions/") || strings.Contains(s.JobID, "..") || strings.ContainsAny(s.JobID, "?#") {
		return fmt.Errorf("pipeline: invalid job resource ID %q", s.JobID)
	}
	tok, err := s.Token(ctx)
	if err != nil {
		return fmt.Errorf("management token: %w", err)
	}
	endpoint := s.Endpoint
	if endpoint == "" {
		endpoint = "https://management.azure.com"
	}
	// An empty object: an empty containers array would count as an override.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		endpoint+s.JobID+"/start?api-version="+ContainerAppsAPIVersion, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
		return nil
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	_ = json.Unmarshal(raw, &e)
	return fmt.Errorf("start job: %d %s", resp.StatusCode, e.Error.Code)
}

// ExecuteHandler runs ExecuteKind jobs in the calling process, the ingest
// job execution of an Azure cell.
func ExecuteHandler(p *Pipeline) jobs.Handler {
	return func(ctx context.Context, job jobs.Job) error {
		tenant, err := tenancy.FromContext(ctx)
		if err != nil {
			return jobs.Permanent(err)
		}
		var in ExecutePayload
		if err := json.Unmarshal(job.Payload, &in); err != nil {
			return jobs.Permanent(fmt.Errorf("decode payload: %w", err))
		}
		if !runIDPattern.MatchString(in.RunID) {
			return jobs.Permanent(fmt.Errorf("invalid run id %q", in.RunID))
		}
		switch in.Mode {
		case "run":
			if in.Trigger != "manual" && in.Trigger != "schedule" {
				return jobs.Permanent(fmt.Errorf("invalid trigger %q", in.Trigger))
			}
			err = p.Run(ctx, tenant, in.RunID, in.Trigger)
		case "check":
			if in.SourceID == "" {
				return jobs.Permanent(errors.New("the payload has no source_id"))
			}
			_, err = p.CheckAndRecord(ctx, tenant, in.RunID, in.SourceID)
		default:
			return jobs.Permanent(fmt.Errorf("invalid mode %q", in.Mode))
		}
		switch {
		case err == nil:
			return nil
		case errors.Is(err, ErrBusy):
			// Another run of the tenant is in progress: try again later.
			return fmt.Errorf("%w; retrying later", err)
		default:
			// The run recorded its failure; like one Step Functions execution,
			// it is not run again.
			return jobs.Permanent(err)
		}
	}
}
