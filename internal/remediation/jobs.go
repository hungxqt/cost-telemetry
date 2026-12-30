package remediation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Starter starts an ingest task for one playbook operation. The worker has
// no access to customer accounts, so it only starts the task that does:
// a Step Functions execution in an AWS cell, the ingest job in a cell on
// Azure or Google Cloud, the engine itself locally. name identifies the
// start: a name that was started before is not started again and counts as
// done.
type Starter interface {
	StartPlaybook(ctx context.Context, tenant tenancy.ID, name, op, id string) error
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ValidID reports whether id is a plan or execution ID.
func ValidID(id string) bool { return uuidPattern.MatchString(id) }

// JobHandler returns the handler of playbook.inspect, playbook.verify or
// playbook.execute: it starts the task for the job's plan or execution. The
// start is named after the job, so a job that is claimed again after its
// lease expired does not start a second task.
func JobHandler(s Starter, op string) jobs.Handler {
	field := "execution_id"
	if op == OpInspect {
		field = "plan_id"
	}
	return func(ctx context.Context, job jobs.Job) error {
		tenant, err := tenancy.FromContext(ctx)
		if err != nil {
			return jobs.Permanent(err)
		}
		var p map[string]string
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return jobs.Permanent(fmt.Errorf("decode payload: %w", err))
		}
		id := p[field]
		if !ValidID(id) {
			return jobs.Permanent(fmt.Errorf("the payload has no valid %s", field))
		}
		return s.StartPlaybook(ctx, tenant, "pb-"+op+"-"+job.ID, op, id)
	}
}

// LocalStarter runs the operation in the calling process: "ingest work"
// locally, where there is no Step Functions.
type LocalStarter struct{ Engine *Engine }

// StartPlaybook implements Starter.
func (l LocalStarter) StartPlaybook(ctx context.Context, tenant tenancy.ID, _, op, id string) error {
	return l.Engine.Run(ctx, tenant, op, id)
}

// Sweeper is the playbook.sweep job. It runs in the worker and reads only
// the database: it gives up plans whose inspection never finished, queues
// the engine for executions that are due or whose task stopped reporting,
// and ends executions the engine no longer advances.
type Sweeper struct {
	Pool   *pgxpool.Pool
	Logger *slog.Logger
	Now    func() time.Time
}

func (s *Sweeper) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Handle runs one sweep of the job's tenant.
func (s *Sweeper) Handle(ctx context.Context, _ jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	now := s.now()
	var failed, due, verify int
	var abandoned []dbgen.CtExecution
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		stale, err := q.FailStalePlans(ctx, now.Add(-playbook.InspectTimeout))
		if err != nil {
			return err
		}
		failed = len(stale)
		for _, p := range stale {
			if err := audit.Record(ctx, q, systemEvent("plans.inspected", "plan", p.PlanID, map[string]any{
				"action_id": p.ActionID, "status": "failed", "error": "the resource was not inspected in time"})); err != nil {
				return err
			}
		}
		staleBefore := now.Add(-playbook.HeartbeatTimeout)
		ids, err := q.ListDueExecutions(ctx, dbgen.ListDueExecutionsParams{Now: &now, StaleBefore: &staleBefore})
		if err != nil {
			return err
		}
		for _, id := range ids {
			ex, err := q.GetExecution(ctx, id)
			if err != nil {
				return err
			}
			if to, _ := giveUp(ex, now); to != "" {
				abandoned = append(abandoned, ex)
				continue
			}
			due++
			// The dedupe key keeps one pending job per execution.
			if _, _, err := jobs.Enqueue(ctx, q, ExecuteKind, map[string]string{"execution_id": id},
				jobs.Options{MaxAttempts: 5, DedupeKey: id}); err != nil {
				return err
			}
		}
		retry := now.Add(-playbook.VerifyRetry)
		pending, err := q.ListStaleVerifications(ctx, &retry)
		if err != nil {
			return err
		}
		for _, v := range pending {
			if int(v.VerifyAttempts) >= playbook.MaxVerifyAttempts {
				// Give up: the action stays as it is and people are told.
				n, err := q.SetExecutionVerification(ctx, dbgen.SetExecutionVerificationParams{ExecutionID: v.ExecutionID,
					Verification: playbook.VerifyUnavailable, Evidence: mustJSON(map[string]any{"verify_error": "the resource could not be read after several attempts"})})
				if err != nil {
					return err
				}
				if n > 0 {
					ex, err := q.GetExecution(ctx, v.ExecutionID)
					if err != nil {
						return err
					}
					if err := recordVerified(ctx, q, ex, playbook.VerifyUnavailable); err != nil {
						return err
					}
				}
				continue
			}
			verify++
			if _, _, err := jobs.Enqueue(ctx, q, VerifyKind, map[string]string{"execution_id": v.ExecutionID},
				jobs.Options{MaxAttempts: 5, DedupeKey: v.ExecutionID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Ending an execution writes its audit event, notification and alarm,
	// like every other end; the move applies only from the status read
	// above, so an engine that came back meanwhile wins.
	eng := &Engine{Pool: s.Pool, Logger: s.Logger, Now: s.Now}
	for _, ex := range abandoned {
		to, code := giveUp(ex, now)
		detail := "no task advanced the execution in time; nothing was sent to the provider"
		if to == playbook.ExecUnknown {
			detail = "the engine stopped reporting while the automation may be running; check the resource and resolve the execution"
		}
		if _, err := eng.finish(ctx, tenant, ex, to, code, detail, nil, nil); err != nil {
			return err
		}
	}
	if failed+due+verify+len(abandoned) > 0 && s.Logger != nil {
		s.Logger.InfoContext(ctx, "playbook sweep", slog.String("tenant_id", tenant.String()), slog.Int("plans_failed", failed),
			slog.Int("executions_due", due), slog.Int("executions_given_up", len(abandoned)), slog.Int("verifications_retried", verify))
	}
	return nil
}

// giveUp decides whether the sweep ends an execution that the engine no
// longer advances, for example because the cell cannot launch its task. An
// execution that never reached the provider fails: nothing was started, and
// its resource is free again. One that may have reached the provider ends as
// unknown, which only a person leaves. Without this an execution would hold
// its resource for ever.
func giveUp(ex dbgen.CtExecution, now time.Time) (to, code string) {
	last := ex.RequestedAt
	if ex.HeartbeatAt != nil {
		last = *ex.HeartbeatAt
	}
	switch ex.Status {
	case playbook.ExecPending, playbook.ExecPrechecking:
		if now.Sub(ex.RequestedAt) > playbook.StartDeadline && now.Sub(last) > playbook.HeartbeatTimeout {
			return playbook.ExecFailed, ReasonNotStarted
		}
	case playbook.ExecStarting, playbook.ExecRunning:
		if now.Sub(last) > playbook.EngineSilence {
			return playbook.ExecUnknown, ReasonEngineLost
		}
	}
	return "", ""
}
