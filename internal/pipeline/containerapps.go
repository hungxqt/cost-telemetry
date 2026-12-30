package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// ExecuteKind is the job that an ingest job execution of an Azure or GCP
// cell runs in its own process (ADR-0015, ADR-0016): one pipeline run or
// connection test.
const ExecuteKind = "pipeline.execute"

// ContainerAppsAPIVersion is the Container Apps ARM version of Jobs - Start.
const ContainerAppsAPIVersion = "2026-07-01"

// ExecutePayload is the payload of ExecuteKind.
type ExecutePayload struct {
	Mode     string `json:"mode"` // "run", "check" or "playbook"
	RunID    string `json:"run_id"`
	Trigger  string `json:"trigger,omitempty"`
	SourceID string `json:"source_id,omitempty"`
	// A playbook operation (ADR-0017): inspect, verify or execute, and the
	// plan or execution it works on.
	Op       string `json:"op,omitempty"`
	TargetID string `json:"id,omitempty"`
}

// PlaybookRunner performs one playbook operation in the ingest job
// (remediation.Engine).
type PlaybookRunner interface {
	Run(ctx context.Context, tenant tenancy.ID, op, id string) error
}

// Kicker starts one execution of the cell's ingest job with its saved
// configuration.
type Kicker interface {
	Kick(ctx context.Context) error
}

// QueueStarter queues the run as an ExecuteKind job and starts an execution
// of the ingest job, which drains the queue. The start request carries no
// override, so the worker's identity needs only the permission to start the
// job and cannot change what it runs. The run ID is the dedupe key of the
// queued job: queuing the same run twice keeps one job.
type QueueStarter struct {
	Pool   *pgxpool.Pool
	Kicker Kicker
	Logger *slog.Logger
}

// Start implements Starter.
func (s QueueStarter) Start(ctx context.Context, tenant tenancy.ID, runID, trigger string) error {
	return s.queue(ctx, tenant, ExecutePayload{Mode: "run", RunID: runID, Trigger: trigger})
}

// StartCheck implements CheckStarter.
func (s QueueStarter) StartCheck(ctx context.Context, tenant tenancy.ID, runID, sourceID string) error {
	return s.queue(ctx, tenant, ExecutePayload{Mode: "check", RunID: runID, Trigger: "manual", SourceID: sourceID})
}

// StartPlaybook queues one playbook operation for the ingest job. name is
// the dedupe key: queuing the same start twice keeps one job.
func (s QueueStarter) StartPlaybook(ctx context.Context, tenant tenancy.ID, name, op, id string) error {
	if err := validPlaybook(name, op, id); err != nil {
		return err
	}
	return s.queue(ctx, tenant, ExecutePayload{Mode: "playbook", RunID: name, Op: op, TargetID: id})
}

func (s QueueStarter) queue(ctx context.Context, tenant tenancy.ID, p ExecutePayload) error {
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
	if err := s.Kicker.Kick(ctx); err != nil && s.Logger != nil {
		s.Logger.WarnContext(ctx, "could not start the ingest job; the scheduled drain will run the queued run",
			slog.String("run_id", p.RunID), slog.Any("error", err))
	}
	return nil
}

// ContainerAppsJob starts an Azure Container Apps job (ADR-0015). Starting
// without a template override needs only Microsoft.App/jobs/start/action.
type ContainerAppsJob struct {
	// JobID is the ARM resource ID of the ingest job.
	JobID string
	// Token returns an Azure Resource Manager access token.
	Token func(context.Context) (string, error)
	HTTP  *http.Client
	// Endpoint is https://management.azure.com; overridden in tests only.
	Endpoint string
}

// Kick implements Kicker.
func (j ContainerAppsJob) Kick(ctx context.Context) error {
	if !strings.HasPrefix(j.JobID, "/subscriptions/") || strings.Contains(j.JobID, "..") || strings.ContainsAny(j.JobID, "?#") {
		return fmt.Errorf("pipeline: invalid job resource ID %q", j.JobID)
	}
	endpoint := j.Endpoint
	if endpoint == "" {
		endpoint = "https://management.azure.com"
	}
	// An empty object: an empty containers array would count as an override.
	return post(ctx, j.HTTP, j.Token, endpoint+j.JobID+"/start?api-version="+ContainerAppsAPIVersion, http.StatusOK, http.StatusAccepted)
}

var cloudRunJobPattern = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/locations/[a-z]+-[a-z]+[0-9]+/jobs/[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CloudRunJob starts a Cloud Run job (ADR-0016). Running without overrides
// needs only run.jobs.run; overrides would also need run.jobs.runWithOverrides.
type CloudRunJob struct {
	// Name is projects/<project>/locations/<region>/jobs/<job>.
	Name string
	// Token returns a Google access token.
	Token func(context.Context) (string, error)
	HTTP  *http.Client
	// Endpoint is https://run.googleapis.com; overridden in tests only.
	Endpoint string
}

// Kick implements Kicker.
func (j CloudRunJob) Kick(ctx context.Context) error {
	if !cloudRunJobPattern.MatchString(j.Name) {
		return fmt.Errorf("pipeline: invalid Cloud Run job name %q", j.Name)
	}
	endpoint := j.Endpoint
	if endpoint == "" {
		endpoint = "https://run.googleapis.com"
	}
	return post(ctx, j.HTTP, j.Token, endpoint+"/v2/"+j.Name+":run", http.StatusOK)
}

// post sends {} to rawURL and accepts the listed statuses.
func post(ctx context.Context, client *http.Client, token func(context.Context) (string, error), rawURL string, ok ...int) error {
	tok, err := token(ctx)
	if err != nil {
		return fmt.Errorf("access token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	for _, s := range ok {
		if resp.StatusCode == s {
			return nil
		}
	}
	var e struct {
		Error struct {
			Code   json.RawMessage `json:"code"`
			Status string          `json:"status"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	_ = json.Unmarshal(raw, &e)
	detail := e.Error.Status
	if detail == "" {
		detail = strings.Trim(string(e.Error.Code), `"`)
	}
	return fmt.Errorf("start job: %d %s", resp.StatusCode, detail)
}

// ExecuteHandler runs ExecuteKind jobs in the calling process, the ingest
// job execution of an Azure or GCP cell. playbooks may be nil: the cell then
// has no remediation mode and refuses playbook operations.
func ExecuteHandler(p *Pipeline, playbooks PlaybookRunner) jobs.Handler {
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
		case "playbook":
			if playbooks == nil {
				return jobs.Permanent(errors.New("this cell has no remediation mode"))
			}
			if err := validPlaybook(in.RunID, in.Op, in.TargetID); err != nil {
				return jobs.Permanent(err)
			}
			// The engine continues from the state in the database, so trying
			// again after a failure is safe.
			return playbooks.Run(ctx, tenant, in.Op, in.TargetID)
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
