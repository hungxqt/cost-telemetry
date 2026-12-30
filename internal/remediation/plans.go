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
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Plan is a plan as the API shows it.
type Plan struct {
	ID              string                 `json:"plan_id"`
	ActionID        string                 `json:"action_id"`
	Seq             int32                  `json:"seq"`
	PlaybookID      string                 `json:"playbook_id"`
	PlaybookVersion int32                  `json:"playbook_version"`
	PlaybookHash    string                 `json:"playbook_hash"`
	Origin          string                 `json:"origin"`
	Provider        string                 `json:"provider"`
	AccountID       string                 `json:"account_id"`
	Region          string                 `json:"region"`
	ResourceType    string                 `json:"resource_type"`
	ResourceID      string                 `json:"resource_id"`
	Risk            string                 `json:"risk"`
	Reversibility   string                 `json:"reversibility"`
	Managed         bool                   `json:"managed"` // the playbook has an automation
	Status          string                 `json:"status"`
	PlanHash        string                 `json:"plan_hash,omitempty"`
	Error           string                 `json:"error,omitempty"`
	InspectedAt     *time.Time             `json:"inspected_at,omitempty"`
	CreatedBy       string                 `json:"created_by"`
	CreatedAt       time.Time              `json:"created_at"`
	Parameters      map[string]string      `json:"parameters"`
	Attestations    []string               `json:"attestations"`
	Change          playbook.Change        `json:"change"`
	Checks          []playbook.CheckResult `json:"checks"`
	Rendered        playbook.Rendered      `json:"rendered"`
	Savings         playbook.Savings       `json:"savings"`
	// State of the resource when the plan was built.
	ResourceState string            `json:"resource_state,omitempty"`
	ResourceTags  map[string]string `json:"resource_tags,omitempty"`
	IaCManaged    string            `json:"iac_managed,omitempty"`
}

func decodePlan(r dbgen.CtActionPlan, cond playbook.Conditions) Plan {
	p := Plan{ID: r.PlanID, ActionID: r.ActionID, Seq: r.Seq, PlaybookID: r.PlaybookID, PlaybookVersion: r.PlaybookVersion,
		PlaybookHash: r.PlaybookHash, Origin: r.PlaybookOrigin, Provider: r.Provider, AccountID: r.AccountID, Region: r.Region,
		ResourceType: r.ResourceType, ResourceID: r.ResourceID, Risk: r.Risk, Reversibility: r.Reversibility, Status: r.Status,
		PlanHash: deref(r.PlanHash), Error: deref(r.Error), InspectedAt: r.InspectedAt, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		Parameters: map[string]string{}, Attestations: []string{}, Checks: []playbook.CheckResult{},
		Change: playbook.Change{Before: map[string]string{}, After: map[string]string{}}}
	_ = json.Unmarshal(r.Parameters, &p.Parameters)
	_ = json.Unmarshal(r.Attestations, &p.Attestations)
	_ = json.Unmarshal(r.Change, &p.Change)
	_ = json.Unmarshal(r.Checks, &p.Checks)
	_ = json.Unmarshal(r.Rendered, &p.Rendered)
	_ = json.Unmarshal(r.Savings, &p.Savings)
	p.Managed = p.Rendered.Automation != nil
	var f playbook.Facts
	if json.Unmarshal(r.Facts, &f) == nil && f.Exists {
		p.ResourceState, p.ResourceTags = f.State, f.Tags
		p.IaCManaged, _ = playbook.IaCManaged(cond.IaCTagKeys, f)
	}
	return p
}

// PlanSummary is an earlier plan of an action.
type PlanSummary struct {
	ID              string     `json:"plan_id"`
	Seq             int32      `json:"seq"`
	PlaybookID      string     `json:"playbook_id"`
	PlaybookVersion int32      `json:"playbook_version"`
	Status          string     `json:"status"`
	PlanHash        string     `json:"plan_hash,omitempty"`
	Error           string     `json:"error,omitempty"`
	InspectedAt     *time.Time `json:"inspected_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// PlaybookOption is a playbook a plan of the action can be made from.
type PlaybookOption struct {
	ID            string                 `json:"playbook_id"`
	Version       int                    `json:"version"`
	Origin        string                 `json:"origin"`
	Title         playbook.Text          `json:"title"`
	Summary       playbook.Text          `json:"summary"`
	Risk          string                 `json:"risk"`
	Reversibility string                 `json:"reversibility"`
	Managed       bool                   `json:"managed"`
	Default       bool                   `json:"default"`
	Parameters    []playbook.Parameter   `json:"parameters"`
	Attestations  []playbook.Attestation `json:"attestations"`
}

// Approval says what the action's approval covers.
type Approval struct {
	PlanHash string     `json:"plan_hash,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
	// Valid: the approval covers the current plan and has not expired.
	Valid bool `json:"valid"`
}

// Gate says whether a managed execution could be requested now, and why not.
type Gate struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// PlanView is what the plan panel of an action shows.
type PlanView struct {
	ActionID     string           `json:"action_id"`
	ActionStatus string           `json:"action_status"`
	Mode         string           `json:"mode"` // the tenant's effective mode
	Plan         *Plan            `json:"plan"`
	History      []PlanSummary    `json:"history"`
	Playbooks    []PlaybookOption `json:"playbooks"`
	Approval     Approval         `json:"approval"`
	// Whether an automation could run now. Set in managed mode only.
	Apply    *Gate `json:"apply,omitempty"`
	Rollback *Gate `json:"rollback,omitempty"`
}

func targetOf(c dbgen.GetActionContextRow, params map[string]string) playbook.Target {
	hints := map[string]string{}
	if c.RecommendedResourceType != "" {
		hints["recommended_type"] = c.RecommendedResourceType
	}
	for k, v := range params {
		hints[k] = v
	}
	return playbook.Target{Provider: c.Provider, AccountID: c.AccountID, Region: c.Region, ResourceType: c.ResourceType,
		ResourceID: c.ResourceID, ResourceARN: c.ResourceArn, Hints: hints}
}

func findingOf(c dbgen.GetActionContextRow) playbook.FindingInfo {
	f := playbook.FindingInfo{Active: c.FindingActive, Classification: c.Classification, Verification: c.Verification, EvidenceAt: c.EvidenceAt,
		ActionType: c.ActionType, RecommendedType: c.RecommendedResourceType, MonthlySavings: c.MonthlySavings, Currency: c.Currency}
	if c.LookbackDays != nil {
		f.LookbackDays = int(*c.LookbackDays)
	}
	return f
}

// PlanOf returns the plan panel of an action.
func (s *Service) PlanOf(ctx context.Context, tenant tenancy.ID, actionID string) (PlanView, error) {
	if err := s.enabled(); err != nil {
		return PlanView{}, err
	}
	out := PlanView{ActionID: actionID, History: []PlanSummary{}, Playbooks: []PlaybookOption{}}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		c, err := q.GetActionContext(ctx, actionID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		mode, policy, err := s.effective(ctx, q)
		if err != nil {
			return err
		}
		out.ActionStatus, out.Mode = c.ActionStatus, mode
		rows, err := q.ListPlans(ctx, actionID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out.History = append(out.History, PlanSummary{ID: r.PlanID, Seq: r.Seq, PlaybookID: r.PlaybookID, PlaybookVersion: r.PlaybookVersion,
				Status: r.Status, PlanHash: deref(r.PlanHash), Error: deref(r.Error), InspectedAt: r.InspectedAt, CreatedAt: r.CreatedAt})
		}
		defs, err := library(ctx, q)
		if err != nil {
			return err
		}
		chosen, _, err := choose(ctx, q, "", c.Provider, c.ResourceType, c.ActionType)
		if err != nil && !errors.Is(err, ErrInvalid) {
			return err
		}
		for _, d := range playbook.Applicable(defs, c.Provider, c.ResourceType, c.ActionType) {
			o := PlaybookOption{ID: d.ID, Version: d.Version, Origin: d.Origin(), Title: d.Title, Summary: d.Summary, Risk: d.Risk,
				Reversibility: d.Reversibility, Managed: d.Managed(), Default: d.ID == chosen.ID, Parameters: d.Parameters, Attestations: d.Attestations}
			if o.Parameters == nil {
				o.Parameters = []playbook.Parameter{}
			}
			if o.Attestations == nil {
				o.Attestations = []playbook.Attestation{}
			}
			out.Playbooks = append(out.Playbooks, o)
		}
		if c.PlanID == nil {
			return nil
		}
		row, err := q.GetPlan(ctx, *c.PlanID)
		if err != nil {
			return err
		}
		plan := decodePlan(row, policy.Conditions())
		out.Plan = &plan
		out.Approval = Approval{PlanHash: deref(c.ApprovedPlanHash), Until: c.ApprovedUntil}
		out.Approval.Valid = c.ApprovedPlanHash != nil && plan.PlanHash != "" && *c.ApprovedPlanHash == plan.PlanHash &&
			c.ApprovedUntil != nil && c.ApprovedUntil.After(s.now())
		if mode != playbook.ModeManaged || !plan.Managed {
			return nil
		}
		// What would happen if the automation were requested now. The change
		// ticket is given with the request, so its absence is not reported here.
		for kind, to := range map[string]**Gate{playbook.KindApply: &out.Apply, playbook.KindRollback: &out.Rollback} {
			if kind == playbook.KindRollback && plan.Rendered.Automation.Rollback == nil {
				continue
			}
			_, refused, err := authorize(ctx, q, s.Mode, gateInput{Action: c, Plan: row, Kind: kind, ChangeRef: "preview", Now: s.now()})
			if err != nil {
				return err
			}
			g := &Gate{Allowed: refused == nil}
			if refused != nil {
				g.Reason, g.Detail = refused.Reason, refused.Detail
			}
			*to = g
		}
		return nil
	})
	return out, err
}

// CreatePlanInput asks for a plan.
type CreatePlanInput struct {
	// PlaybookID may be empty: the tenant's mapping or the library's default applies.
	PlaybookID   string            `json:"playbook_id"`
	Parameters   map[string]string `json:"parameters"`
	Attestations []string          `json:"attestations"`
}

// CreatePlan starts a plan for an action: it records the playbook, the
// parameters and the proposer's confirmations, and asks for an inspection of
// the resource. The plan becomes ready or blocked when the inspection is
// done. A new plan replaces the action's earlier one; on an approved action
// it also withdraws the approval, which covered the earlier plan.
func (s *Service) CreatePlan(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, in CreatePlanInput) (Plan, error) {
	if err := s.enabled(); err != nil {
		return Plan{}, err
	}
	if len(in.Parameters) > 20 || len(in.Attestations) > 10 {
		return Plan{}, fmt.Errorf("%w: too many parameters or confirmations", ErrInvalid)
	}
	var out Plan
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		policy, err := s.requireAssisted(ctx, q)
		if err != nil {
			return err
		}
		a, err := q.GetActionForUpdate(ctx, actionID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		switch a.Status {
		case "proposed", "approved":
		case "pending_approval":
			return fmt.Errorf("%w: the action is waiting for approval; the request must be decided before the plan can change", ErrState)
		default:
			return fmt.Errorf("%w: the action is %s", ErrState, a.Status)
		}
		c, err := q.GetActionContext(ctx, actionID)
		if err != nil {
			return err
		}
		d, defaults, err := choose(ctx, q, in.PlaybookID, c.Provider, c.ResourceType, c.ActionType)
		if err != nil {
			return err
		}
		params := map[string]string{}
		for k, v := range defaults {
			params[k] = v
		}
		for k, v := range in.Parameters {
			params[k] = v
		}
		if err := playbook.CheckInputs(d, params, in.Attestations); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), playbook.ErrInvalid.Error()+": "))
		}
		// Stored sorted and without repeats: the plan hash covers this list.
		in.Attestations = slices.Compact(slices.Sorted(slices.Values(in.Attestations)))
		if in.Attestations == nil {
			in.Attestations = []string{}
		}
		target := targetOf(c, nil)
		if err := q.SupersedePlans(ctx, actionID); err != nil {
			return err
		}
		row, err := q.InsertPlan(ctx, dbgen.InsertPlanParams{ActionID: actionID, PlaybookID: d.ID, PlaybookVersion: int32(d.Version), //nolint:gosec // validated definitions
			PlaybookHash: d.ContentHash(), PlaybookOrigin: d.Origin(), Provider: c.Provider, AccountID: c.AccountID, Region: c.Region,
			ResourceType: c.ResourceType, ResourceID: c.ResourceID, ResourceKey: target.Key(), Parameters: mustJSON(params),
			Attestations: mustJSON(in.Attestations), Risk: d.Risk, Reversibility: d.Reversibility, CreatedBy: actor.UserID})
		if err != nil {
			return err
		}
		if err := q.SetActionPlan(ctx, dbgen.SetActionPlanParams{PlanID: &row.PlanID, ActionID: actionID}); err != nil {
			return err
		}
		if a.Status == "approved" {
			if err := q.ResetActionApproval(ctx, actionID); err != nil {
				return err
			}
			if err := audit.Record(ctx, q, userEvent(actor, "actions.approval_invalidated", "action", actionID, map[string]any{
				"plan_id": row.PlanID, "previous_plan_id": a.PlanID, "previous_plan_hash": a.ApprovedPlanHash,
				"reason": "a new plan replaced the approved one"})); err != nil {
				return err
			}
		}
		if _, _, err := jobs.Enqueue(ctx, q, InspectKind, map[string]string{"plan_id": row.PlanID},
			jobs.Options{MaxAttempts: 5, DedupeKey: row.PlanID}); err != nil {
			return err
		}
		out = decodePlan(row, policy.Conditions())
		return audit.Record(ctx, q, userEvent(actor, "plans.created", "plan", row.PlanID, map[string]any{
			"action_id": actionID, "playbook": d.Ref(), "playbook_hash": row.PlaybookHash, "provider": c.Provider, "account_id": c.AccountID,
			"region": c.Region, "resource_type": c.ResourceType, "resource_id": c.ResourceID, "parameters": params,
			"attestations": in.Attestations}))
	})
	return out, err
}

// ExportPlan returns the hand-off document of the action's current plan.
func (s *Service) ExportPlan(ctx context.Context, tenant tenancy.ID, actionID, lang string) (string, []byte, error) {
	if err := s.enabled(); err != nil {
		return "", nil, err
	}
	if lang != "vi" {
		lang = "en"
	}
	var (
		name string
		body []byte
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		policy, err := s.requireAssisted(ctx, q)
		if err != nil {
			return err
		}
		c, err := q.GetActionContext(ctx, actionID)
		if db.IsNotFound(err) || (err == nil && c.PlanID == nil) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		row, err := q.GetPlan(ctx, *c.PlanID)
		if err != nil {
			return err
		}
		if row.PlanHash == nil {
			return fmt.Errorf("%w: the plan is %s; there is nothing to hand off yet", ErrState, row.Status)
		}
		p := decodePlan(row, policy.Conditions())
		body = playbook.RenderHandoff(lang, playbook.Handoff{PlaybookID: p.PlaybookID, PlaybookVersion: int(p.PlaybookVersion),
			PlaybookHash: p.PlaybookHash, Origin: p.Origin, Risk: p.Risk, Reversibility: p.Reversibility,
			Target:  playbook.Target{Provider: p.Provider, AccountID: p.AccountID, Region: p.Region, ResourceType: p.ResourceType, ResourceID: p.ResourceID},
			PlanSeq: int(p.Seq), PlanStatus: p.Status, PlanHash: p.PlanHash, InspectedAt: p.InspectedAt, ActionID: actionID,
			ActionSummary: c.Summary, ActionStatus: c.ActionStatus, ApprovedHash: deref(c.ApprovedPlanHash), ApprovedUntil: c.ApprovedUntil,
			Change: p.Change, Checks: p.Checks, Rendered: p.Rendered, Savings: p.Savings, IaCManaged: p.IaCManaged, GeneratedAt: s.now()})
		name = fmt.Sprintf("playbook-%s-plan%d-%s.md", strings.ReplaceAll(p.PlaybookID, ".", "-"), p.Seq, p.PlanHash[:12])
		return nil
	})
	return name, body, err
}

// ---- the action's lifecycle (optimize.PlanGate) ------------------------------------

// BeforeSubmit implements optimize.PlanGate: an action with a plan can be
// submitted only when the plan is ready, and its approval request carries
// the plan's hash.
func (s *Service) BeforeSubmit(ctx context.Context, q *dbgen.Queries, a dbgen.CtAction) (*optimize.PlanBinding, error) {
	if a.PlanID == nil {
		return nil, nil
	}
	p, err := q.GetPlan(ctx, *a.PlanID)
	if err != nil {
		return nil, err
	}
	if p.Status != playbook.PlanReady || p.PlanHash == nil {
		return nil, fmt.Errorf("%w: the plan is %s; only a ready plan can be submitted for approval", optimize.ErrState, p.Status)
	}
	return &optimize.PlanBinding{PlanID: p.PlanID, PlanHash: *p.PlanHash, Playbook: fmt.Sprintf("%s@%d", p.PlaybookID, p.PlaybookVersion)}, nil
}

// OnApproval implements optimize.PlanGate: the approval covers the plan the
// request named, by its hash, for the time the policy allows. An approval of
// anything else is refused.
func (s *Service) OnApproval(ctx context.Context, q *dbgen.Queries, a dbgen.CtAction, bound *optimize.PlanBinding) (map[string]any, error) {
	switch {
	case a.PlanID == nil && bound == nil:
		return nil, nil // an action without a plan: the existing flow
	case a.PlanID == nil || bound == nil || *a.PlanID != bound.PlanID:
		return nil, fmt.Errorf("%w: the action's plan changed after it was submitted", identity.ErrNotPending)
	}
	p, err := q.GetPlan(ctx, *a.PlanID)
	if err != nil {
		return nil, err
	}
	if p.Status != playbook.PlanReady || p.PlanHash == nil || *p.PlanHash != bound.PlanHash {
		return nil, fmt.Errorf("%w: the action's plan changed after it was submitted", identity.ErrNotPending)
	}
	policy, _, err := loadPolicy(ctx, q)
	if err != nil {
		return nil, err
	}
	until := s.now().Add(time.Duration(policy.ApprovalTTLHours) * time.Hour)
	if err := q.SetActionApproval(ctx, dbgen.SetActionApprovalParams{ApprovedPlanHash: p.PlanHash, ApprovedUntil: &until, ActionID: a.ActionID}); err != nil {
		return nil, err
	}
	return map[string]any{"plan_id": p.PlanID, "plan_hash": *p.PlanHash, "playbook": bound.Playbook, "approved_until": until}, nil
}

// AfterOutcome implements optimize.PlanGate: what operations recorded for an
// action with a plan becomes a manual execution of that plan, and the
// resource is verified against the plan. Recording is never refused here: the
// change already happened in the customer's process. An approval that had
// expired by then is noted in the execution and the audit log.
func (s *Service) AfterOutcome(ctx context.Context, q *dbgen.Queries, actor identity.Actor, a dbgen.CtAction, o optimize.Outcome) error {
	if a.PlanID == nil || o.Status == "cancelled" {
		return nil
	}
	p, err := q.GetPlan(ctx, *a.PlanID)
	if err != nil {
		return err
	}
	if p.PlanHash == nil {
		return nil // the plan was never built; there is nothing to verify against
	}
	kind := playbook.KindApply
	var parent *string
	if o.Status == "rolled_back" {
		kind = playbook.KindRollback
		applied, err := q.LatestSucceededExecution(ctx, dbgen.LatestSucceededExecutionParams{PlanID: p.PlanID, Kind: playbook.KindApply})
		switch {
		case err == nil:
			parent = &applied.ExecutionID
		case !db.IsNotFound(err):
			return err
		}
	}
	now := s.now()
	expired := kind == playbook.KindApply && (a.ApprovedUntil == nil || !a.ApprovedUntil.After(now))
	ex, err := q.InsertExecution(ctx, dbgen.InsertExecutionParams{ActionID: a.ActionID, PlanID: p.PlanID, PlanHash: *p.PlanHash, Kind: kind,
		Mode: playbook.ExecManual, Status: playbook.ExecSucceeded, Verification: playbook.VerifyPending, ResourceKey: p.ResourceKey,
		ParentID: parent, ChangeRef: nullable(o.ChangeRef), RequestedBy: actor.UserID, FinishedAt: &now,
		Evidence: mustJSON(map[string]any{"note": o.Note, "approval_expired": expired})})
	if err != nil {
		return err
	}
	if _, _, err := jobs.Enqueue(ctx, q, VerifyKind, map[string]string{"execution_id": ex.ExecutionID},
		jobs.Options{MaxAttempts: 5, DedupeKey: ex.ExecutionID}); err != nil {
		return err
	}
	if err := timeline(ctx, q, a.ActionID, &actor.UserID, kind+" recorded by operations", map[string]any{
		"execution_id": ex.ExecutionID, "kind": kind, "mode": playbook.ExecManual, "status": ex.Status, "change_ref": o.ChangeRef}); err != nil {
		return err
	}
	return audit.Record(ctx, q, userEvent(actor, "executions.recorded", "execution", ex.ExecutionID, map[string]any{
		"action_id": a.ActionID, "plan_id": p.PlanID, "plan_hash": *p.PlanHash, "kind": kind, "mode": playbook.ExecManual,
		"change_ref": o.ChangeRef, "approval_expired": expired}))
}

// timeline adds an entry to the ticket of the action, when it has one.
func timeline(ctx context.Context, q *dbgen.Queries, actionID string, actor *string, body string, data map[string]any) error {
	t, err := q.GetTicketOfAction(ctx, &actionID)
	if db.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.InsertTicketEvent(ctx, dbgen.InsertTicketEventParams{TicketID: t.TicketID, Kind: "execution", ActorID: actor, Body: body, Data: mustJSON(data)})
}
