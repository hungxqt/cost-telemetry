package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Inspector reads the state of one resource with the read-only access of
// the tenant's data source. It never changes anything. A resource that does
// not exist is Facts{Exists: false} without an error; an error means the
// state could not be read.
type Inspector interface {
	Inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error)
}

// ConnectionInfo is what an Executor needs to reach the customer's automation.
type ConnectionInfo struct {
	Tenant     tenancy.ID
	ID         string
	Provider   string
	AccountID  string
	Mechanism  string
	ExternalID string
	Config     map[string]string
	Source     provider.Source
}

// StartInput describes the automation to start.
type StartInput struct {
	// ExecutionID is also the idempotency token: starting twice with the same
	// ID must not start two automations.
	ExecutionID string
	PlanHash    string
	Region      string
	Automation  string
	Parameters  map[string]string
}

// Run names a started automation.
type Run struct {
	Region     string
	Automation string
	ExternalID string
}

// RunStatus is the state of an automation, reduced to playbook.Run* states.
type RunStatus struct {
	State   string
	Detail  string
	Outputs map[string]string
}

// Errors an Executor returns for outcomes the engine must tell apart. Any
// other error from Start means the outcome is not known: the automation may
// or may not have started.
var (
	// ErrRejected: the provider refused the request; nothing was started.
	ErrRejected = errors.New("remediation: the provider refused to start the automation")
	// ErrLost: the provider does not know the automation.
	ErrLost = errors.New("remediation: the provider does not know this automation")
)

// Executor starts and watches an automation that the customer owns, through
// the identity the customer granted for that. It has no way to change a
// resource itself: it can only start what the customer deployed.
type Executor interface {
	Mechanism() string
	Start(ctx context.Context, c ConnectionInfo, in StartInput) (externalID string, err error)
	// Lookup finds the automation an earlier Start created, when its answer
	// was lost.
	Lookup(ctx context.Context, c ConnectionInfo, in StartInput) (externalID string, found bool, err error)
	Status(ctx context.Context, c ConnectionInfo, r Run) (RunStatus, error)
	Stop(ctx context.Context, c ConnectionInfo, r Run) error
}

// SourcePolicy is the tenant's data policy (governance.Enforcer): a source
// it blocks is not read.
type SourcePolicy interface {
	Allow(ctx context.Context, src provider.Source) error
}

// Engine does the work that needs the customer's account. It runs in
// cmd/ingest. Every method is idempotent: it reads the state in the database
// and continues from there, so running it again after a crash is safe.
type Engine struct {
	Pool   *pgxpool.Pool
	Mode   string // the deployment's remediation mode
	Logger *slog.Logger
	// Inspectors by provider, Executors by mechanism. A cell lists only what
	// its hosting can reach.
	Inspectors map[string]Inspector
	Executors  map[string]Executor
	Policy     SourcePolicy
	Now        func() time.Time
	// Sleep waits between looks at a running automation; tests replace it.
	Sleep        func(ctx context.Context, d time.Duration) error
	PollInterval time.Duration
	PollBudget   time.Duration
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (e *Engine) log(ctx context.Context, level slog.Level, msg string, attrs ...any) {
	if e.Logger != nil {
		e.Logger.Log(ctx, level, msg, attrs...)
	}
}

// Operations of the "ingest playbook" command.
const (
	OpInspect = "inspect"
	OpVerify  = "verify"
	OpExecute = "execute"
)

// Run performs one operation: inspect a plan's resource, verify an
// execution, or advance a managed execution.
func (e *Engine) Run(ctx context.Context, tenant tenancy.ID, op, id string) error {
	switch op {
	case OpInspect:
		return e.Inspect(ctx, tenant, id)
	case OpVerify:
		return e.Verify(ctx, tenant, id)
	case OpExecute:
		return e.Advance(ctx, tenant, id)
	}
	return fmt.Errorf("remediation: unknown operation %q", op)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// reason describes an inspection failure without the provider's raw error,
// which belongs in the log.
func reason(err error) string {
	status, code := provider.StatusOf(err)
	var pe *provider.Error
	if errors.As(err, &pe) {
		return fmt.Sprintf("%s (%s): %s", status, code, pe.Msg)
	}
	return string(status)
}

// inspect reads the resource through the provider's inspector.
func (e *Engine) inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error) {
	insp := e.Inspectors[t.Provider]
	if insp == nil {
		return playbook.Facts{}, provider.Errorf(provider.StatusNotConfigured, "no_inspector", "this cell cannot inspect %s resources", t.Provider)
	}
	if e.Policy != nil {
		if err := e.Policy.Allow(ctx, src); err != nil {
			return playbook.Facts{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	f, err := insp.Inspect(ctx, src, t)
	if err != nil {
		return playbook.Facts{}, err
	}
	f.Provider, f.AccountID, f.Region, f.ResourceType, f.ResourceID = t.Provider, t.AccountID, t.Region, t.ResourceType, t.ResourceID
	if f.Tags == nil {
		f.Tags = map[string]string{}
	}
	if f.Attrs == nil {
		f.Attrs = map[string]string{}
	}
	if f.Relations == nil {
		f.Relations = []playbook.Relation{}
	}
	if f.Unknown == nil {
		f.Unknown = []string{}
	}
	if f.ObservedAt.IsZero() {
		f.ObservedAt = e.now()
	}
	return f, nil
}

// Inspect builds a plan: it reads the resource, evaluates the playbook's
// checks, fixes the parameters and the change, and stores the plan with its
// hash as ready or blocked. A plan that cannot be built is failed with the
// reason.
func (e *Engine) Inspect(ctx context.Context, tenant tenancy.ID, planID string) error {
	var (
		plan   dbgen.CtActionPlan
		a      dbgen.GetActionContextRow
		src    provider.Source
		policy playbook.Policy
		def    playbook.Definition
		gone   string // why the playbook cannot be used
	)
	err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if plan, err = q.GetPlan(ctx, planID); err != nil {
			return err
		}
		if a, err = q.GetActionContext(ctx, plan.ActionID); err != nil {
			return err
		}
		if src, err = provider.LoadSource(ctx, q, tenant, a.SourceID); err != nil {
			return err
		}
		if policy, _, err = loadPolicy(ctx, q); err != nil {
			return err
		}
		var status string
		def, status, err = resolve(ctx, q, plan.PlaybookID, plan.PlaybookVersion)
		switch {
		case errors.Is(err, ErrNotFound):
			gone, err = "the playbook version is no longer in the library", nil
		case err == nil && def.ContentHash() != plan.PlaybookHash:
			gone = "the playbook changed after the plan was created"
		case err == nil && status != "active":
			gone = "the playbook is retired"
		}
		return err
	})
	if db.IsNotFound(err) {
		return nil // the plan or its action is gone: nothing to do
	}
	if err != nil {
		return err
	}
	if plan.Status != "inspecting" {
		return nil
	}
	fail := func(msg string) error {
		e.log(ctx, slog.LevelWarn, "plan failed", "tenant_id", tenant.String(), "plan_id", planID, "action_id", plan.ActionID, "reason", msg)
		return db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			msg := clip(msg, 1000)
			n, err := q.SetPlanInspected(ctx, dbgen.SetPlanInspectedParams{PlanID: planID, Status: "failed", Parameters: plan.Parameters,
				Change: plan.Change, Facts: plan.Facts, Checks: plan.Checks, Rendered: plan.Rendered, Savings: plan.Savings, Error: &msg})
			if err != nil || n == 0 {
				return err
			}
			return audit.Record(ctx, q, systemEvent("plans.inspected", "plan", planID, map[string]any{
				"action_id": plan.ActionID, "status": "failed", "error": msg}))
		})
	}
	if gone != "" {
		return fail(gone)
	}
	var params map[string]string
	var attestations []string
	if err := json.Unmarshal(plan.Parameters, &params); err != nil {
		return fail("the plan's parameters are unreadable")
	}
	if err := json.Unmarshal(plan.Attestations, &attestations); err != nil {
		return fail("the plan's confirmations are unreadable")
	}
	target := targetOf(a, params)
	facts, err := e.inspect(ctx, src, target)
	if err != nil {
		e.log(ctx, slog.LevelWarn, "resource inspection failed", "tenant_id", tenant.String(), "plan_id", planID, "error", err)
		return fail("the resource could not be inspected: " + reason(err))
	}
	built, err := playbook.Build(playbook.BuildInput{Definition: def, Target: target, Facts: facts, Finding: findingOf(a),
		Cond: policy.Conditions(), Parameters: params, Attestations: attestations, Now: e.now()})
	if err != nil {
		return fail(strings.TrimPrefix(strings.TrimPrefix(err.Error(), playbook.ErrInvalid.Error()+": "), playbook.ErrUnresolved.Error()+": "))
	}
	return db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.SetPlanInspected(ctx, dbgen.SetPlanInspectedParams{PlanID: planID, Status: built.Status, Parameters: mustJSON(built.Parameters),
			Change: mustJSON(built.Change), Facts: mustJSON(facts), Checks: mustJSON(built.Checks), Rendered: mustJSON(built.Rendered),
			Savings: mustJSON(built.Savings), PlanHash: &built.Hash})
		if err != nil || n == 0 {
			return err // n == 0: a newer plan replaced this one meanwhile
		}
		blocking := []string{}
		for _, c := range playbook.Blocking(built.Checks, false) {
			blocking = append(blocking, c.ID)
		}
		if err := audit.Record(ctx, q, systemEvent("plans.inspected", "plan", planID, map[string]any{
			"action_id": plan.ActionID, "status": built.Status, "plan_hash": built.Hash, "playbook": def.Ref(),
			"resource_id": plan.ResourceID, "blocking_checks": blocking})); err != nil {
			return err
		}
		if built.Status != playbook.PlanReady {
			return nil
		}
		// The change and the IaC hints let the customer's own pipeline open
		// a pull request without the product reaching into a repository.
		_, err = events.Emit(ctx, q, events.Event{Type: EventPlanReady, SubjectType: "plan", SubjectID: planID, Payload: map[string]any{
			"action_id": plan.ActionID, "plan_id": planID, "plan_hash": built.Hash, "playbook": def.Ref(), "provider": plan.Provider,
			"account_id": plan.AccountID, "region": plan.Region, "resource_type": plan.ResourceType, "resource_id": plan.ResourceID,
			"risk": def.Risk, "reversibility": def.Reversibility, "managed": def.Managed(), "parameters": built.Parameters,
			"change": built.Change, "iac": built.Rendered.IaC}})
		return err
	})
}

// Verify compares the resource with the plan after an execution and records
// the result. It never changes the action: a failed verification is a
// finding for people, not a trigger for a rollback.
func (e *Engine) Verify(ctx context.Context, tenant tenancy.ID, executionID string) error {
	var (
		ex   dbgen.CtExecution
		plan dbgen.CtActionPlan
		a    dbgen.GetActionContextRow
		src  provider.Source
	)
	err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if ex, err = q.GetExecution(ctx, executionID); err != nil {
			return err
		}
		if plan, err = q.GetPlan(ctx, ex.PlanID); err != nil {
			return err
		}
		if a, err = q.GetActionContext(ctx, ex.ActionID); err != nil {
			return err
		}
		src, err = provider.LoadSource(ctx, q, tenant, a.SourceID)
		return err
	})
	if db.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if ex.Status != playbook.ExecSucceeded || ex.Verification != playbook.VerifyPending {
		return nil
	}
	var (
		params   map[string]string
		change   playbook.Change
		rendered playbook.Rendered
	)
	_ = json.Unmarshal(plan.Parameters, &params)
	_ = json.Unmarshal(plan.Change, &change)
	_ = json.Unmarshal(plan.Rendered, &rendered)
	since := ex.RequestedAt
	switch {
	case ex.StartedAt != nil:
		since = *ex.StartedAt
	case plan.InspectedAt != nil:
		// A manual change has no recorded start; it came after the plan.
		since = *plan.InspectedAt
	}
	status, evidence := playbook.VerifyUnavailable, map[string]any{}
	facts, ierr := e.inspect(ctx, src, targetOf(a, params))
	if ierr != nil {
		e.log(ctx, slog.LevelWarn, "verification could not read the resource", "tenant_id", tenant.String(), "execution_id", executionID, "error", ierr)
		evidence["verify_error"] = reason(ierr)
		// Try again later, a bounded number of times.
		if int(ex.VerifyAttempts)+1 < playbook.MaxVerifyAttempts && provider.Retryable(ierr) {
			status = playbook.VerifyPending
		}
	} else {
		res := playbook.VerifyOutcome(ex.Kind, change, rendered.Verification, facts, since)
		status = res.Status
		evidence["after"], evidence["verification"] = facts, res
	}
	return db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.SetExecutionVerification(ctx, dbgen.SetExecutionVerificationParams{ExecutionID: executionID, Verification: status,
			Evidence: mustJSON(evidence)})
		if err != nil || n == 0 || status == playbook.VerifyPending {
			return err
		}
		return recordVerified(ctx, q, ex, status)
	})
}

func recordVerified(ctx context.Context, q *dbgen.Queries, ex dbgen.CtExecution, status string) error {
	if err := audit.Record(ctx, q, systemEvent("executions.verified", "execution", ex.ExecutionID, map[string]any{
		"action_id": ex.ActionID, "plan_id": ex.PlanID, "kind": ex.Kind, "mode": ex.Mode, "verification": status})); err != nil {
		return err
	}
	if err := timeline(ctx, q, ex.ActionID, nil, "verification "+status, map[string]any{
		"execution_id": ex.ExecutionID, "kind": ex.Kind, "mode": ex.Mode, "verification": status}); err != nil {
		return err
	}
	severity := events.Info
	if status == playbook.VerifyFailed {
		severity = events.Warning
	}
	_, err := events.Emit(ctx, q, events.Event{Type: EventExecutionVerified, Severity: severity, SubjectType: "execution", SubjectID: ex.ExecutionID,
		Payload: map[string]any{"execution_id": ex.ExecutionID, "action_id": ex.ActionID, "kind": ex.Kind, "mode": ex.Mode, "verification": status}})
	return err
}

// syncAction tells the action the result of an execution: an apply that
// succeeded makes it implemented, a rollback makes it rolled back. These are
// the only two points where an execution touches the action's lifecycle. An
// action that moved on meanwhile is left alone; what happened is returned.
func syncAction(ctx context.Context, q *dbgen.Queries, ex dbgen.CtExecution, changeRef, note string) (string, error) {
	status := "implemented"
	if ex.Kind == playbook.KindRollback {
		status = "rolled_back"
	}
	if changeRef == "" {
		changeRef = clip("automation:"+deref(ex.ExternalID), 200)
	}
	_, err := optimize.ApplyOutcome(ctx, q, systemEvent("", "", "", nil), ex.RequestedBy, ex.ActionID,
		optimize.Outcome{Status: status, ChangeRef: changeRef, Note: clip(note, 1000)},
		map[string]any{"execution_id": ex.ExecutionID, "mode": ex.Mode, "requested_by": ex.RequestedBy})
	switch {
	case errors.Is(err, optimize.ErrState), errors.Is(err, optimize.ErrNotFound):
		return "unchanged: the action was no longer in the state this execution expects", nil
	case err != nil:
		return "", err
	}
	if ex.Kind != playbook.KindRollback {
		return status, nil
	}
	// Like a rollback recorded on the ticket: the ticket ends as rolled back
	// and its follow-ups stop.
	t, err := q.GetTicketOfAction(ctx, &ex.ActionID)
	if db.IsNotFound(err) {
		return status, nil
	}
	if err != nil {
		return "", err
	}
	if t.Status != "in_progress" && t.Status != "resolved" && t.Status != "closed" {
		return status, nil
	}
	if err := q.SetTicketStatus(ctx, dbgen.SetTicketStatusParams{Status: "rolled_back", TicketID: t.TicketID}); err != nil {
		return "", err
	}
	if err := q.CancelFollowups(ctx, t.TicketID); err != nil {
		return "", err
	}
	return status, q.InsertTicketEvent(ctx, dbgen.InsertTicketEventParams{TicketID: t.TicketID, Kind: "status", Body: "rolled back by automation",
		Data: mustJSON(map[string]any{"from": t.Status, "to": "rolled_back", "execution_id": ex.ExecutionID})})
}

// finish moves an execution to a stop state and writes what belongs to it:
// the audit event, the notification and the ticket's timeline, in one
// transaction. It reports whether this process made the move.
func (e *Engine) finish(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution, to, code, detail string, evidence map[string]any,
	also func(q *dbgen.Queries) (map[string]any, error)) (bool, error) {
	moved := false
	detail = clip(detail, 1000)
	if evidence == nil {
		evidence = map[string]any{}
	}
	err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		move := dbgen.MoveExecutionParams{ExecutionID: ex.ExecutionID, FromStatus: ex.Status, ToStatus: to, ReasonCode: nullable(code),
			StatusReason: nullable(detail), Evidence: mustJSON(evidence)}
		if v, ok := evidence["verification_status"].(string); ok {
			move.Verification = &v
		}
		n, err := q.MoveExecution(ctx, move)
		if err != nil || n == 0 {
			return err
		}
		moved = true
		details := map[string]any{"action_id": ex.ActionID, "plan_id": ex.PlanID, "plan_hash": ex.PlanHash, "kind": ex.Kind, "status": to,
			"reason": code, "detail": detail, "external_id": ex.ExternalID}
		if also != nil {
			extra, err := also(q)
			if err != nil {
				return err
			}
			for k, v := range extra {
				details[k] = v
			}
		}
		action := "executions.finished"
		if to == playbook.ExecBlocked {
			action = "executions.blocked"
		}
		outcome := audit.Success
		if to != playbook.ExecSucceeded {
			outcome = audit.Failure
		}
		ev := systemEvent(action, "execution", ex.ExecutionID, details)
		ev.Outcome = outcome
		if err := audit.Record(ctx, q, ev); err != nil {
			return err
		}
		if err := timeline(ctx, q, ex.ActionID, nil, ex.Kind+" "+to, map[string]any{"execution_id": ex.ExecutionID, "kind": ex.Kind,
			"mode": ex.Mode, "status": to, "reason": code, "detail": detail}); err != nil {
			return err
		}
		severity := events.Info
		switch to {
		case playbook.ExecSucceeded:
		case playbook.ExecUnknown:
			severity = events.Critical
		default:
			severity = events.Warning
		}
		details["execution_id"] = ex.ExecutionID
		_, err = events.Emit(ctx, q, events.Event{Type: EventExecutionFinished, Severity: severity, SubjectType: "execution",
			SubjectID: ex.ExecutionID, Payload: details})
		return err
	})
	if err != nil || !moved {
		return moved, err
	}
	attrs := []any{"tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "plan_id", ex.PlanID, "action_id", ex.ActionID,
		"kind", ex.Kind, "status", to, "reason", code}
	switch to {
	case playbook.ExecSucceeded, playbook.ExecBlocked, playbook.ExecCancelled:
		e.log(ctx, slog.LevelInfo, "execution finished", attrs...)
	case playbook.ExecUnknown:
		// An automation whose outcome is not known needs a person now.
		e.log(ctx, slog.LevelError, "execution outcome unknown", append(attrs, "alarm", "remediation_unknown")...)
	default:
		e.log(ctx, slog.LevelError, "execution failed", append(attrs, "alarm", "remediation_failed")...)
	}
	return true, nil
}

// Advance moves a managed execution forward from wherever it is: through
// the gate, to the start of the automation, and along while it runs. Calling
// it again, after a crash or from the sweep, continues; it never starts a
// second automation for one execution.
func (e *Engine) Advance(ctx context.Context, tenant tenancy.ID, executionID string) error {
	for range 6 {
		var ex dbgen.CtExecution
		err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			ex, err = q.GetExecution(ctx, executionID)
			return err
		})
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ex.Mode != playbook.ExecManaged {
			return nil
		}
		done := true
		switch ex.Status {
		case playbook.ExecPending:
			var n int64
			err = db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
				var err error
				n, err = q.MoveExecution(ctx, dbgen.MoveExecutionParams{ExecutionID: executionID, FromStatus: playbook.ExecPending,
					ToStatus: playbook.ExecPrechecking, Evidence: []byte("{}")})
				return err
			})
			done = n == 0 // another process took it
		case playbook.ExecPrechecking:
			done, err = e.precheck(ctx, tenant, ex)
		case playbook.ExecStarting:
			done, err = e.start(ctx, tenant, ex)
		case playbook.ExecRunning:
			return e.watch(ctx, tenant, ex)
		}
		if err != nil || done {
			return err
		}
	}
	return nil
}

// precheck is the gate right before the automation: every condition of the
// request is checked again, the resource is inspected again and compared
// with the state the approved plan recorded. Only then is the intent to
// start written down.
func (e *Engine) precheck(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution) (bool, error) {
	if ex.CancelRequested {
		_, err := e.finish(ctx, tenant, ex, playbook.ExecCancelled, ReasonCancelled, "cancelled before the automation started", nil, nil)
		return true, err
	}
	var (
		a       dbgen.GetActionContextRow
		plan    dbgen.CtActionPlan
		src     provider.Source
		res     gateResult
		refused *DeniedError
	)
	gate := func(facts *playbook.Facts) error {
		return db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			if a, err = q.GetActionContext(ctx, ex.ActionID); err != nil {
				return err
			}
			if plan, err = q.GetPlan(ctx, ex.PlanID); err != nil {
				return err
			}
			if src, err = provider.LoadSource(ctx, q, tenant, a.SourceID); err != nil {
				return err
			}
			if plan.PlanHash == nil || *plan.PlanHash != ex.PlanHash {
				refused = denied(ReasonPlanChanged, "the plan changed after the execution was requested")
				return nil
			}
			res, refused, err = authorize(ctx, q, e.Mode, gateInput{Action: a, Plan: plan, Kind: ex.Kind, ChangeRef: deref(ex.ChangeRef),
				ExcludeID: &ex.ExecutionID, Facts: facts, Now: e.now()})
			return err
		})
	}
	block := func(code, detail string, evidence map[string]any) (bool, error) {
		_, err := e.finish(ctx, tenant, ex, playbook.ExecBlocked, code, detail, evidence, nil)
		return true, err
	}
	// First with the state the plan recorded: a refusal that does not depend
	// on the resource (kill switch, expired approval, window) needs no read.
	if err := gate(nil); err != nil {
		return true, err
	}
	if refused != nil {
		return block(refused.Reason, refused.Detail, nil)
	}
	facts, err := e.inspect(ctx, src, res.Target)
	if err != nil {
		e.log(ctx, slog.LevelWarn, "inspection before the automation failed", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "error", err)
		return block(ReasonInspectFailed, "the resource could not be inspected: "+reason(err), nil)
	}
	// Then with the resource as it is now: its tags decide the policy's
	// exclusions, its environment and whether code manages it.
	if err := gate(&facts); err != nil {
		return true, err
	}
	if refused != nil {
		return block(refused.Reason, refused.Detail, map[string]any{"before": facts})
	}
	check := playbook.Recheck(playbook.RecheckInput{Definition: res.Definition, Kind: ex.Kind, Target: res.Target, Parameters: res.Parameters,
		Change: res.Change, Facts: facts, Finding: findingOf(a), Cond: res.Policy.Conditions(), Now: e.now()})
	if !check.OK {
		return block(check.Reason, check.Detail, map[string]any{"before": facts, "gate": check})
	}
	ref := res.Rendered.Automation.Apply
	if ex.Kind == playbook.KindRollback {
		ref = *res.Rendered.Automation.Rollback
	}
	now := e.now()
	moved := false
	err = db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.MoveExecution(ctx, dbgen.MoveExecutionParams{ExecutionID: ex.ExecutionID, FromStatus: playbook.ExecPrechecking,
			ToStatus: playbook.ExecStarting, StartedAt: &now, Evidence: mustJSON(map[string]any{"before": facts, "gate": check,
				"warnings": res.Warnings, "automation": map[string]any{"name": ref.Name, "parameters": startParameters(ref, ex.ExecutionID),
					"timeout_minutes": res.Policy.ExecutionTimeoutMinutes}})})
		moved = n > 0
		return err
	})
	return !moved, err
}

// startParameters fills the execution ID into the automation's parameters.
// Every other placeholder was resolved when the plan was built and is
// covered by the plan's hash.
func startParameters(ref playbook.AutomationRef, executionID string) map[string]string {
	out := make(map[string]string, len(ref.Parameters))
	for k, v := range ref.Parameters {
		out[k] = strings.ReplaceAll(v, "{{"+playbook.ExecutionIDField+"}}", executionID)
	}
	return out
}

// flight is what the engine knows about an execution past the gate.
type flight struct {
	plan     dbgen.CtActionPlan
	a        dbgen.GetActionContextRow
	conn     ConnectionInfo
	exec     Executor
	rendered playbook.Rendered
	change   playbook.Change
	params   map[string]string
	ref      playbook.AutomationRef
	timeout  time.Duration
}

func (e *Engine) flight(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution) (flight, error) {
	var f flight
	err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		if f.plan, err = q.GetPlan(ctx, ex.PlanID); err != nil {
			return err
		}
		if f.a, err = q.GetActionContext(ctx, ex.ActionID); err != nil {
			return err
		}
		if ex.ConnectionID == nil {
			return errors.New("remediation: a managed execution without a connection")
		}
		row, err := q.GetRemediationConnection(ctx, *ex.ConnectionID)
		if err != nil {
			return err
		}
		src, err := provider.LoadSource(ctx, q, tenant, row.SourceID)
		if err != nil {
			return err
		}
		f.conn = ConnectionInfo{Tenant: tenant, ID: row.ConnectionID, Provider: row.Provider, AccountID: row.AccountID, Mechanism: row.Mechanism,
			ExternalID: deref(row.ExternalID), Config: map[string]string{}, Source: src}
		if err := json.Unmarshal(row.Config, &f.conn.Config); err != nil {
			return err
		}
		policy, _, err := loadPolicy(ctx, q)
		f.timeout = time.Duration(policy.ExecutionTimeoutMinutes) * time.Minute
		return err
	})
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(f.plan.Rendered, &f.rendered); err != nil {
		return f, err
	}
	_ = json.Unmarshal(f.plan.Change, &f.change)
	_ = json.Unmarshal(f.plan.Parameters, &f.params)
	if f.rendered.Automation == nil || (ex.Kind == playbook.KindRollback && f.rendered.Automation.Rollback == nil) {
		return f, errors.New("remediation: the plan has no automation for this execution")
	}
	f.ref = f.rendered.Automation.Apply
	if ex.Kind == playbook.KindRollback {
		f.ref = *f.rendered.Automation.Rollback
	}
	f.exec = e.Executors[ex.Mechanism]
	return f, nil
}

// start starts the automation. The execution is already in starting, which
// was written before any call to the provider: an execution found here was
// either never sent or sent without its answer being recorded. So the engine
// first looks the automation up and only then calls the provider, with the
// execution's ID as the idempotency token.
func (e *Engine) start(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution) (bool, error) {
	f, err := e.flight(ctx, tenant, ex)
	if err != nil {
		return true, err
	}
	if f.exec == nil {
		_, err := e.finish(ctx, tenant, ex, playbook.ExecFailed, ReasonNoExecutor, "this cell has no executor for "+ex.Mechanism, nil, nil)
		return true, err
	}
	in := StartInput{ExecutionID: ex.ExecutionID, PlanHash: ex.PlanHash, Region: f.plan.Region, Automation: f.ref.Name,
		Parameters: startParameters(f.ref, ex.ExecutionID)}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	id, found, err := f.exec.Lookup(callCtx, f.conn, in)
	if err == nil && !found {
		id, err = f.exec.Start(callCtx, f.conn, in)
	}
	switch {
	case err == nil:
		moved := false
		err = db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			n, err := q.MoveExecution(ctx, dbgen.MoveExecutionParams{ExecutionID: ex.ExecutionID, FromStatus: playbook.ExecStarting,
				ToStatus: playbook.ExecRunning, ExternalID: &id, Evidence: []byte("{}")})
			if err != nil || n == 0 {
				return err
			}
			moved = true
			if err := timeline(ctx, q, ex.ActionID, nil, ex.Kind+" started", map[string]any{"execution_id": ex.ExecutionID, "kind": ex.Kind,
				"status": playbook.ExecRunning, "external_id": id}); err != nil {
				return err
			}
			return audit.Record(ctx, q, systemEvent("executions.started", "execution", ex.ExecutionID, map[string]any{
				"action_id": ex.ActionID, "plan_id": ex.PlanID, "plan_hash": ex.PlanHash, "kind": ex.Kind, "mechanism": ex.Mechanism,
				"automation": f.ref.Name, "external_id": id, "account_id": f.conn.AccountID, "region": f.plan.Region, "recovered": found}))
		})
		if err == nil && moved {
			e.log(ctx, slog.LevelInfo, "automation started", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "plan_id", ex.PlanID,
				"action_id", ex.ActionID, "external_id", id)
		}
		return !moved, err
	case errors.Is(err, ErrRejected):
		_, ferr := e.finish(ctx, tenant, ex, playbook.ExecFailed, ReasonStartRejected, err.Error(), nil, nil)
		return true, ferr
	}
	// The outcome of the call is not known. Try again later; after a bounded
	// number of attempts a person must look.
	e.log(ctx, slog.LevelWarn, "start of the automation is unclear", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID,
		"attempt", ex.Checks+1, "error", err)
	if int(ex.Checks)+1 >= playbook.MaxStartAttempts {
		_, ferr := e.finish(ctx, tenant, ex, playbook.ExecUnknown, ReasonStartUnclear,
			"the provider gave no clear answer after "+fmt.Sprint(playbook.MaxStartAttempts)+" attempts; check the account before anything else is done", nil, nil)
		return true, ferr
	}
	next := e.now().Add(time.Minute)
	msg := clip("start unclear: "+err.Error(), 1000)
	return true, db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		_, err := q.TouchExecution(ctx, dbgen.TouchExecutionParams{ExecutionID: ex.ExecutionID, Status: playbook.ExecStarting, Looks: 1,
			NextCheckAt: &next, StatusReason: &msg, Evidence: []byte("{}")})
		return err
	})
}

// watch follows a running automation for at most the poll budget. An
// automation that is not finished by then is looked at again later.
func (e *Engine) watch(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution) error {
	f, err := e.flight(ctx, tenant, ex)
	if err != nil {
		return err
	}
	if f.exec == nil {
		_, err := e.finish(ctx, tenant, ex, playbook.ExecUnknown, ReasonNoExecutor, "this cell has no executor for "+ex.Mechanism+"; the automation may still be running", nil, nil)
		return err
	}
	interval, budget := e.PollInterval, e.PollBudget
	if interval <= 0 {
		interval = playbook.PollInterval
	}
	if budget <= 0 {
		budget = playbook.PollBudget
	}
	run := Run{Region: f.plan.Region, Automation: f.ref.Name, ExternalID: deref(ex.ExternalID)}
	started := ex.RequestedAt
	if ex.StartedAt != nil {
		started = *ex.StartedAt
	}
	var evidence struct {
		StopRequestedAt *time.Time `json:"stop_requested_at"`
	}
	_ = json.Unmarshal(ex.Evidence, &evidence)
	stopSent := evidence.StopRequestedAt != nil
	end := e.now().Add(budget)
	for {
		callCtx, cancel := context.WithTimeout(ctx, time.Minute)
		st, err := f.exec.Status(callCtx, f.conn, run)
		cancel()
		switch {
		case errors.Is(err, ErrLost):
			_, err := e.finish(ctx, tenant, ex, playbook.ExecUnknown, ReasonLost, "the provider no longer knows automation "+run.ExternalID, nil, nil)
			return err
		case err != nil:
			e.log(ctx, slog.LevelWarn, "automation status unavailable", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "error", err)
			st = RunStatus{State: playbook.RunRunning}
		}
		outputs := map[string]any{"outputs": st.Outputs, "provider_detail": clip(st.Detail, 2000)}
		switch st.State {
		case playbook.RunSucceeded:
			return e.succeed(ctx, tenant, ex, f, st)
		case playbook.RunFailed:
			_, err := e.finish(ctx, tenant, ex, playbook.ExecFailed, ReasonAutomationFailed, st.Detail, outputs, nil)
			return err
		case playbook.RunTimedOut:
			_, err := e.finish(ctx, tenant, ex, playbook.ExecTimedOut, ReasonTimeout, "the automation timed out: "+st.Detail, outputs, nil)
			return err
		case playbook.RunCancelled:
			_, err := e.finish(ctx, tenant, ex, playbook.ExecCancelled, ReasonCancelled, st.Detail, outputs, nil)
			return err
		}

		// Still running. Has a cancellation been asked for, or the time run out?
		var cur dbgen.CtExecution
		if err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			var err error
			cur, err = q.GetExecution(ctx, ex.ExecutionID)
			return err
		}); err != nil {
			return err
		}
		if cur.Status != playbook.ExecRunning {
			return nil // another process finished it
		}
		now := e.now()
		limit := f.timeout
		if st.State == playbook.RunWaiting {
			// Paused for an approval in the customer's account.
			limit = max(limit, playbook.WaitingTimeout)
		}
		overdue := now.After(started.Add(limit))
		if !stopSent && (cur.CancelRequested || overdue) {
			callCtx, cancel := context.WithTimeout(ctx, time.Minute)
			serr := f.exec.Stop(callCtx, f.conn, run)
			cancel()
			if serr != nil {
				e.log(ctx, slog.LevelWarn, "stop of the automation failed", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "error", serr)
			} else {
				stopSent = true
			}
			if overdue && !cur.CancelRequested {
				detail := fmt.Sprintf("no result after %s; a stop was sent. Check the resource: the automation may have changed it", limit)
				if serr != nil {
					detail = fmt.Sprintf("no result after %s; the stop request failed. Check the automation and the resource", limit)
				}
				_, err := e.finish(ctx, tenant, ex, playbook.ExecTimedOut, ReasonTimeout, detail, map[string]any{"stop_requested_at": now}, nil)
				return err
			}
		}
		touch := dbgen.TouchExecutionParams{ExecutionID: ex.ExecutionID, Status: playbook.ExecRunning, Evidence: []byte("{}")}
		if stopSent && evidence.StopRequestedAt == nil {
			evidence.StopRequestedAt = &now
			touch.Evidence = mustJSON(map[string]any{"stop_requested_at": now})
		}
		last := !now.Before(end)
		if last {
			next := now.Add(playbook.NextCheck(int(cur.Checks)))
			touch.Looks, touch.NextCheckAt = 1, &next
		}
		if err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
			_, err := q.TouchExecution(ctx, touch)
			return err
		}); err != nil {
			return err
		}
		if last {
			return nil
		}
		if err := e.sleep(ctx, interval); err != nil {
			return err
		}
	}
}

// succeed records a finished automation: the resource is inspected again
// and compared with the plan, and in one transaction the execution is
// succeeded with its verification and the action learns the result.
func (e *Engine) succeed(ctx context.Context, tenant tenancy.ID, ex dbgen.CtExecution, f flight, st RunStatus) error {
	var src provider.Source
	if err := db.InTenant(ctx, e.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		src, err = provider.LoadSource(ctx, q, tenant, f.a.SourceID)
		return err
	}); err != nil {
		return err
	}
	since := ex.RequestedAt
	if ex.StartedAt != nil {
		since = *ex.StartedAt
	}
	verification := playbook.VerifyUnavailable
	evidence := map[string]any{"outputs": st.Outputs, "provider_detail": clip(st.Detail, 2000)}
	facts, ierr := e.inspect(ctx, src, targetOf(f.a, f.params))
	if ierr != nil {
		e.log(ctx, slog.LevelWarn, "verification could not read the resource", "tenant_id", tenant.String(), "execution_id", ex.ExecutionID, "error", ierr)
		evidence["verify_error"] = reason(ierr)
		if provider.Retryable(ierr) {
			verification = playbook.VerifyPending // the sweep asks for it again
		}
	} else {
		res := playbook.VerifyOutcome(ex.Kind, f.change, f.rendered.Verification, facts, since)
		verification = res.Status
		evidence["after"], evidence["verification"] = facts, res
	}
	evidence["verification_status"] = verification
	moved, err := e.finish(ctx, tenant, ex, playbook.ExecSucceeded, "", "", evidence, func(q *dbgen.Queries) (map[string]any, error) {
		synced, err := syncAction(ctx, q, ex, deref(ex.ChangeRef), "automation "+f.ref.Name+" "+deref(ex.ExternalID))
		if err != nil {
			return nil, err
		}
		details := map[string]any{"verification": verification, "action": synced}
		if verification == playbook.VerifyPending {
			return details, nil
		}
		return details, recordVerified(ctx, q, ex, verification)
	})
	if err == nil && moved && verification == playbook.VerifyFailed {
		e.log(ctx, slog.LevelWarn, "the resource does not match the plan after the automation", "tenant_id", tenant.String(),
			"execution_id", ex.ExecutionID, "plan_id", ex.PlanID, "action_id", ex.ActionID)
	}
	return err
}
