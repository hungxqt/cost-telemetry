package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Execution is an execution as the API shows it.
type Execution struct {
	ID               string          `json:"execution_id"`
	ActionID         string          `json:"action_id"`
	PlanID           string          `json:"plan_id"`
	PlanHash         string          `json:"plan_hash"`
	Kind             string          `json:"kind"`
	Mode             string          `json:"mode"`
	Attempt          int32           `json:"attempt"`
	Status           string          `json:"status"`
	Verification     string          `json:"verification"`
	Mechanism        string          `json:"mechanism,omitempty"`
	ExternalID       string          `json:"external_id,omitempty"`
	ParentID         *string         `json:"parent_id,omitempty"`
	ChangeRef        string          `json:"change_ref,omitempty"`
	RequestedBy      string          `json:"requested_by"`
	RequestedByEmail string          `json:"requested_by_email,omitempty"`
	RequestedAt      time.Time       `json:"requested_at"`
	StartedAt        *time.Time      `json:"started_at,omitempty"`
	FinishedAt       *time.Time      `json:"finished_at,omitempty"`
	NextCheckAt      *time.Time      `json:"next_check_at,omitempty"`
	CancelRequested  bool            `json:"cancel_requested"`
	ReasonCode       string          `json:"reason_code,omitempty"`
	StatusReason     string          `json:"status_reason,omitempty"`
	Evidence         json.RawMessage `json:"evidence,omitempty"` // in detail views only
}

func toExecution(r dbgen.CtExecution, detail bool) Execution {
	e := Execution{ID: r.ExecutionID, ActionID: r.ActionID, PlanID: r.PlanID, PlanHash: r.PlanHash, Kind: r.Kind, Mode: r.Mode,
		Attempt: r.Attempt, Status: r.Status, Verification: r.Verification, Mechanism: r.Mechanism, ExternalID: deref(r.ExternalID),
		ParentID: r.ParentID, ChangeRef: deref(r.ChangeRef), RequestedBy: r.RequestedBy, RequestedAt: r.RequestedAt, StartedAt: r.StartedAt,
		FinishedAt: r.FinishedAt, NextCheckAt: r.NextCheckAt, CancelRequested: r.CancelRequested, ReasonCode: deref(r.ReasonCode),
		StatusReason: deref(r.StatusReason)}
	if detail {
		e.Evidence = r.Evidence
	}
	return e
}

// Executions lists the executions of an action, newest first.
func (s *Service) Executions(ctx context.Context, tenant tenancy.ID, actionID string) ([]Execution, error) {
	if err := s.enabled(); err != nil {
		return nil, err
	}
	out := []Execution{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListExecutions(ctx, actionID)
		for _, r := range rows {
			e := toExecution(dbgen.CtExecution{ExecutionID: r.ExecutionID, ActionID: r.ActionID, PlanID: r.PlanID, PlanHash: r.PlanHash,
				Kind: r.Kind, Mode: r.Mode, Attempt: r.Attempt, Status: r.Status, Verification: r.Verification, Mechanism: r.Mechanism,
				ExternalID: r.ExternalID, ParentID: r.ParentID, ChangeRef: r.ChangeRef, RequestedBy: r.RequestedBy, RequestedAt: r.RequestedAt,
				StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, NextCheckAt: r.NextCheckAt, CancelRequested: r.CancelRequested,
				ReasonCode: r.ReasonCode, StatusReason: r.StatusReason}, false)
			e.RequestedByEmail = r.RequestedByEmail
			out = append(out, e)
		}
		return err
	})
	return out, err
}

// Execution returns one execution with its evidence.
func (s *Service) Execution(ctx context.Context, tenant tenancy.ID, id string) (Execution, error) {
	if err := s.enabled(); err != nil {
		return Execution{}, err
	}
	var out Execution
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		r, err := q.GetExecution(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		out = toExecution(r, true)
		return err
	})
	return out, err
}

// gateInput is what a gate decides on.
type gateInput struct {
	Action    dbgen.GetActionContextRow
	Plan      dbgen.CtActionPlan
	Kind      string
	ChangeRef string
	// ExcludeID is the execution being evaluated, which the limits do not count.
	ExcludeID *string
	// Facts is the resource's state as just inspected; nil uses the state
	// the plan was built from (the API cannot inspect).
	Facts *playbook.Facts
	Now   time.Time
}

// gateResult is what a passed gate knows.
type gateResult struct {
	Definition playbook.Definition
	Policy     playbook.Policy
	Connection dbgen.CtRemediationConnection
	Target     playbook.Target
	Parameters map[string]string
	Change     playbook.Change
	Rendered   playbook.Rendered
	Facts      playbook.Facts
	Parent     *string
	Warnings   []string
}

// authorize is the gate of a managed execution. The API runs it when the
// execution is requested and the engine runs it again right before the
// automation starts: nothing it checks is taken from the earlier run. It
// returns a refusal with a stable reason, or an error when the gate itself
// could not be evaluated.
func authorize(ctx context.Context, q *dbgen.Queries, deploymentMode string, in gateInput) (gateResult, *DeniedError, error) {
	var res gateResult
	a, p := in.Action, in.Plan
	if deploymentMode != playbook.ModeManaged {
		return res, denied(playbook.DenyDeployment, "managed remediation is not enabled in this deployment"), nil
	}
	if in.Kind != playbook.KindApply && in.Kind != playbook.KindRollback {
		return res, nil, fmt.Errorf("%w: kind must be apply or rollback", ErrInvalid)
	}
	switch {
	case a.PlanID == nil || *a.PlanID != p.PlanID:
		return res, denied(ReasonPlanChanged, "the action has another plan now"), nil
	case p.Status != playbook.PlanReady || p.PlanHash == nil:
		return res, denied(ReasonPlanNotReady, "the plan is %s", p.Status), nil
	}
	if in.Kind == playbook.KindApply {
		switch {
		case a.ActionStatus != "approved":
			return res, denied(ReasonActionState, "the action is %s; an automation needs an approved action", a.ActionStatus), nil
		case a.ApprovedPlanHash == nil || a.ApprovedUntil == nil:
			return res, denied(ReasonNotApproved, "the approval does not cover a plan"), nil
		case *a.ApprovedPlanHash != *p.PlanHash:
			return res, denied(ReasonPlanChanged, "the approval covers another plan"), nil
		case !a.ApprovedUntil.After(in.Now):
			return res, denied(ReasonApprovalExpired, "the approval expired at %s; create a new plan and have it approved",
				a.ApprovedUntil.UTC().Format(time.RFC3339)), nil
		}
	} else {
		if a.ActionStatus != "implemented" {
			return res, denied(ReasonActionState, "the action is %s; only an implemented action can be rolled back", a.ActionStatus), nil
		}
		applied, err := q.LatestSucceededExecution(ctx, dbgen.LatestSucceededExecutionParams{PlanID: p.PlanID, Kind: playbook.KindApply})
		if db.IsNotFound(err) {
			return res, denied(ReasonNothingToUndo, "no execution of this plan succeeded"), nil
		}
		if err != nil {
			return res, nil, err
		}
		res.Parent = &applied.ExecutionID
	}

	d, status, err := resolve(ctx, q, p.PlaybookID, p.PlaybookVersion)
	switch {
	case errors.Is(err, ErrNotFound):
		return res, denied(ReasonPlaybookChanged, "version %d of playbook %s is no longer in the library", p.PlaybookVersion, p.PlaybookID), nil
	case err != nil:
		return res, nil, err
	case d.ContentHash() != p.PlaybookHash:
		return res, denied(ReasonPlaybookChanged, "playbook %s changed after the plan was built", d.Ref()), nil
	case status != "active":
		return res, denied(ReasonPlaybookRetired, "playbook %s is retired", d.Ref()), nil
	}
	res.Definition = d

	if err := json.Unmarshal(p.Parameters, &res.Parameters); err != nil {
		return res, nil, err
	}
	if err := json.Unmarshal(p.Change, &res.Change); err != nil {
		return res, nil, err
	}
	if err := json.Unmarshal(p.Rendered, &res.Rendered); err != nil {
		return res, nil, err
	}
	// The plan's hash is recomputed from what is stored: a plan row that was
	// changed after its approval no longer matches the approved hash.
	res.Target = targetOf(a, res.Parameters)
	var attestations []string
	if err := json.Unmarshal(p.Attestations, &attestations); err != nil {
		return res, nil, err
	}
	if got := playbook.Hash(d, playbook.Target{Provider: p.Provider, AccountID: p.AccountID, Region: p.Region, ResourceType: p.ResourceType,
		ResourceID: p.ResourceID}, res.Parameters, attestations, res.Change, res.Rendered.Automation); got != *p.PlanHash {
		return res, denied(ReasonPlanChanged, "the stored plan does not match its hash"), nil
	}

	if in.Facts != nil {
		res.Facts = *in.Facts
	} else if err := json.Unmarshal(p.Facts, &res.Facts); err != nil {
		return res, nil, err
	}
	policy, _, err := loadPolicy(ctx, q)
	if err != nil {
		return res, nil, err
	}
	res.Policy = policy
	kill, err := loadKillSwitch(ctx, q)
	if err != nil {
		return res, nil, err
	}
	usage, err := q.ExecutionUsage(ctx, dbgen.ExecutionUsageParams{Since: in.Now.Add(-24 * time.Hour), AccountID: p.AccountID, ExcludeID: in.ExcludeID})
	if err != nil {
		return res, nil, err
	}
	decision := playbook.Evaluate(playbook.EvalInput{DeploymentMode: deploymentMode, Policy: policy, KillSwitch: kill.On, Definition: d,
		Kind: in.Kind, Target: res.Target, Facts: res.Facts, ChangeRef: in.ChangeRef, Now: in.Now,
		Usage: playbook.Usage{Concurrent: int(usage.Concurrent), LastDay: int(usage.LastDay), AccountLastDay: int(usage.AccountLastDay)}})
	if !decision.Allowed {
		return res, &DeniedError{Reason: decision.Reason, Detail: decision.Detail}, nil
	}
	res.Warnings = decision.Warnings

	conn, err := q.GetRemediationConnectionForAccount(ctx, dbgen.GetRemediationConnectionForAccountParams{Provider: p.Provider, AccountID: p.AccountID})
	switch {
	case db.IsNotFound(err):
		return res, denied(ReasonNoConnection, "no remediation connection for %s account %s", p.Provider, p.AccountID), nil
	case err != nil:
		return res, nil, err
	case !conn.Enabled:
		return res, denied(ReasonConnectionOff, "the remediation connection of account %s is disabled", p.AccountID), nil
	case conn.Mechanism != d.Automation.Mechanism:
		return res, denied(ReasonNoConnection, "the connection of account %s is for %s; the playbook needs %s", p.AccountID, conn.Mechanism,
			d.Automation.Mechanism), nil
	case len(conn.Regions) > 0 && !slices.Contains(conn.Regions, p.Region):
		return res, denied(ReasonRegionNotAllowed, "the connection of account %s does not cover Region %s", p.AccountID, p.Region), nil
	}
	res.Connection = conn
	return res, nil, nil
}

// ExecutionInput asks for a managed execution.
type ExecutionInput struct {
	Kind      string `json:"kind"` // apply or rollback
	ChangeRef string `json:"change_ref"`
}

// RequestExecution asks for an automation of the action's plan. It passes
// the gate, takes the resource lock and queues the execution; the engine
// passes the gate again, with the resource's state as it is then, before it
// starts anything. A refusal is audited.
func (s *Service) RequestExecution(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, in ExecutionInput) (Execution, error) {
	if err := s.enabled(); err != nil {
		return Execution{}, err
	}
	in.ChangeRef = strings.TrimSpace(in.ChangeRef)
	if len(in.ChangeRef) > 200 {
		return Execution{}, fmt.Errorf("%w: change_ref is too long", ErrInvalid)
	}
	if in.Kind != playbook.KindApply && in.Kind != playbook.KindRollback {
		return Execution{}, fmt.Errorf("%w: kind must be apply or rollback", ErrInvalid)
	}
	var (
		out     Execution
		planID  string
		refused *DeniedError
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetActionForUpdate(ctx, actionID); err != nil {
			if db.IsNotFound(err) {
				return ErrNotFound
			}
			return err
		}
		a, err := q.GetActionContext(ctx, actionID)
		if err != nil {
			return err
		}
		if a.PlanID == nil {
			refused = denied(ReasonNoPlan, "the action has no plan")
			return refused
		}
		planID = *a.PlanID
		p, err := q.GetPlan(ctx, planID)
		if err != nil {
			return err
		}
		res, no, err := authorize(ctx, q, s.Mode, gateInput{Action: a, Plan: p, Kind: in.Kind, ChangeRef: in.ChangeRef, Now: s.now()})
		if err != nil {
			return err
		}
		if no != nil {
			refused = no
			return no
		}
		ex, err := q.InsertExecution(ctx, dbgen.InsertExecutionParams{ActionID: actionID, PlanID: p.PlanID, PlanHash: *p.PlanHash, Kind: in.Kind,
			Mode: playbook.ExecManaged, Status: playbook.ExecPending, Verification: playbook.VerifyNone, ResourceKey: p.ResourceKey,
			ConnectionID: &res.Connection.ConnectionID, Mechanism: res.Connection.Mechanism, ParentID: res.Parent,
			ChangeRef: nullable(in.ChangeRef), RequestedBy: actor.UserID, Evidence: mustJSON(map[string]any{"warnings": res.Warnings})})
		if db.IsUniqueViolation(err) {
			// The partial unique index on the resource key is the lock.
			refused = denied(ReasonResourceBusy, "another execution is in flight on this resource, or its outcome is unknown and must be resolved first")
			return refused
		}
		if err != nil {
			return err
		}
		if _, _, err := jobs.Enqueue(ctx, q, ExecuteKind, map[string]string{"execution_id": ex.ExecutionID},
			jobs.Options{MaxAttempts: 5, DedupeKey: ex.ExecutionID}); err != nil {
			return err
		}
		details := map[string]any{"action_id": actionID, "plan_id": p.PlanID, "plan_hash": *p.PlanHash, "kind": in.Kind,
			"playbook": res.Definition.Ref(), "account_id": p.AccountID, "region": p.Region, "resource_id": p.ResourceID,
			"connection_id": res.Connection.ConnectionID, "change_ref": in.ChangeRef}
		if err := audit.Record(ctx, q, userEvent(actor, "executions.requested", "execution", ex.ExecutionID, details)); err != nil {
			return err
		}
		if err := timeline(ctx, q, actionID, &actor.UserID, in.Kind+" requested through "+res.Connection.Mechanism, map[string]any{
			"execution_id": ex.ExecutionID, "kind": in.Kind, "mode": playbook.ExecManaged, "status": ex.Status}); err != nil {
			return err
		}
		details["execution_id"] = ex.ExecutionID
		if _, err := events.Emit(ctx, q, events.Event{Type: EventExecutionRequested, SubjectType: "execution", SubjectID: ex.ExecutionID,
			Payload: details}); err != nil {
			return err
		}
		out = toExecution(ex, false)
		return nil
	})
	if refused != nil {
		// The transaction rolled back; the refusal still belongs in the audit log.
		if aerr := audit.RecordAlone(ctx, s.Pool, tenant, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID,
			Action: "executions.denied", TargetType: "action", TargetID: actionID, Outcome: audit.Denied, RequestID: actor.RequestID,
			Details: map[string]any{"kind": in.Kind, "plan_id": planID, "reason": refused.Reason, "detail": refused.Detail}}); aerr != nil && s.Logger != nil {
			s.Logger.ErrorContext(ctx, "could not audit a denied execution", "error", aerr)
		}
	}
	return out, err
}

// Cancel stops an execution. One that has not started is cancelled at once;
// for one in flight the engine asks the provider to stop the automation,
// and the execution is cancelled when the provider confirms.
func (s *Service) Cancel(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id, reason string) (Execution, error) {
	if err := s.enabled(); err != nil {
		return Execution{}, err
	}
	if len(reason) > 500 {
		return Execution{}, fmt.Errorf("%w: reason is too long", ErrInvalid)
	}
	var out Execution
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		ex, err := q.GetExecutionForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if ex.Mode != playbook.ExecManaged || !playbook.ExecActive(ex.Status) {
			return fmt.Errorf("%w: the execution is %s", ErrState, ex.Status)
		}
		if ex.Status == playbook.ExecPending {
			code, text := ReasonCancelled, "cancelled before it started: "+reason
			if _, err := q.MoveExecution(ctx, dbgen.MoveExecutionParams{ExecutionID: id, FromStatus: playbook.ExecPending,
				ToStatus: playbook.ExecCancelled, ReasonCode: &code, StatusReason: &text, Evidence: []byte("{}")}); err != nil {
				return err
			}
		} else {
			if _, err := q.RequestExecutionCancel(ctx, id); err != nil {
				return err
			}
			if _, _, err := jobs.Enqueue(ctx, q, ExecuteKind, map[string]string{"execution_id": id},
				jobs.Options{MaxAttempts: 5, DedupeKey: id}); err != nil {
				return err
			}
		}
		if err := timeline(ctx, q, ex.ActionID, &actor.UserID, "cancellation requested", map[string]any{"execution_id": id, "reason": reason}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, userEvent(actor, "executions.cancel_requested", "execution", id, map[string]any{
			"action_id": ex.ActionID, "status": ex.Status, "reason": reason})); err != nil {
			return err
		}
		ex, err = q.GetExecution(ctx, id)
		out = toExecution(ex, false)
		return err
	})
	return out, err
}

// Resolution is what a person found for an execution whose outcome the
// engine could not determine.
type Resolution struct {
	Status string `json:"status"` // succeeded or failed
	Note   string `json:"note"`
}

// Resolve ends an execution in the unknown status with what a person found
// in the customer's account. Only this path leaves unknown: the engine never
// guesses.
func (s *Service) Resolve(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string, r Resolution) (Execution, error) {
	if err := s.enabled(); err != nil {
		return Execution{}, err
	}
	r.Note = strings.TrimSpace(r.Note)
	if (r.Status != playbook.ExecSucceeded && r.Status != playbook.ExecFailed) || len(r.Note) < 5 || len(r.Note) > 1000 {
		return Execution{}, fmt.Errorf("%w: status must be succeeded or failed, with a note of 5-1000 characters", ErrInvalid)
	}
	var out Execution
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		ex, err := q.GetExecutionForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if ex.Status != playbook.ExecUnknown {
			return fmt.Errorf("%w: the execution is %s; only an unknown outcome can be resolved", ErrState, ex.Status)
		}
		code := ReasonResolved
		move := dbgen.MoveExecutionParams{ExecutionID: id, FromStatus: playbook.ExecUnknown, ToStatus: r.Status, ReasonCode: &code,
			StatusReason: &r.Note, ResolvedBy: &actor.UserID, Evidence: mustJSON(map[string]any{"resolution": map[string]any{
				"status": r.Status, "note": r.Note, "by": actor.UserID, "at": s.now()}})}
		if r.Status == playbook.ExecSucceeded {
			pending := playbook.VerifyPending
			move.Verification = &pending
		}
		if n, err := q.MoveExecution(ctx, move); err != nil || n == 0 {
			if err == nil {
				err = ErrState
			}
			return err
		}
		synced := ""
		if r.Status == playbook.ExecSucceeded {
			if synced, err = syncAction(ctx, q, ex, deref(ex.ChangeRef), "resolved by an operator: "+r.Note); err != nil {
				return err
			}
			// The resource is compared with the plan like after any other execution.
			if _, _, err := jobs.Enqueue(ctx, q, VerifyKind, map[string]string{"execution_id": id},
				jobs.Options{MaxAttempts: 5, DedupeKey: id}); err != nil {
				return err
			}
		}
		if err := timeline(ctx, q, ex.ActionID, &actor.UserID, "unknown outcome resolved as "+r.Status, map[string]any{
			"execution_id": id, "kind": ex.Kind, "status": r.Status, "note": r.Note}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, userEvent(actor, "executions.resolved", "execution", id, map[string]any{
			"action_id": ex.ActionID, "status": r.Status, "note": r.Note, "external_id": ex.ExternalID, "action": synced})); err != nil {
			return err
		}
		ex, err = q.GetExecution(ctx, id)
		out = toExecution(ex, false)
		return err
	})
	return out, err
}
