// Package remediation implements Optimization Playbooks (ADR-0017): plans
// of playbooks for optimization actions, their manual hand-off and
// verification, the tenant's execution policy and kill switch, remediation
// connections, the tenant's own playbooks, and executions through automation
// the customer owns.
//
// Service is the API side and never reaches into a customer account. Engine
// runs in cmd/ingest, the only entrypoint that does: it inspects resources
// with the read-only role and, for managed executions, starts the customer's
// automation through the trigger role. The cell holds no role that can
// change a customer resource.
//
// The business rules live in internal/playbook, which is pure. This package
// stores state, enforces the order of things and writes the audit trail.
package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to the API.
var (
	ErrInvalid   = errors.New("remediation: invalid request")
	ErrNotFound  = errors.New("remediation: not found")
	ErrState     = errors.New("remediation: not allowed in the current state")
	ErrForbidden = errors.New("remediation: not permitted")
	// ErrDisabled means the deployment has no remediation mode: the feature
	// does not exist there.
	ErrDisabled = errors.New("remediation: not configured in this deployment")
)

// DeniedError is a refusal by the execution policy or a gate, with a stable
// reason code.
type DeniedError struct {
	Reason string
	Detail string
}

func (e *DeniedError) Error() string { return "remediation: denied (" + e.Reason + "): " + e.Detail }

func denied(reason, format string, args ...any) *DeniedError {
	return &DeniedError{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// Reasons a gate refuses an execution, besides those of the policy
// (playbook.Deny*) and of the resource's state (playbook.Reason*).
const (
	ReasonNoPlan           = "no_plan"
	ReasonPlanNotReady     = "plan_not_ready"
	ReasonActionState      = "action_state"
	ReasonNotApproved      = "approval_missing"
	ReasonApprovalExpired  = "approval_expired"
	ReasonPlanChanged      = "plan_changed"
	ReasonPlaybookChanged  = "playbook_changed"
	ReasonPlaybookRetired  = "playbook_retired"
	ReasonNoConnection     = "no_connection"
	ReasonConnectionOff    = "connection_disabled"
	ReasonRegionNotAllowed = "region_not_allowed"
	ReasonResourceBusy     = "resource_busy"
	ReasonNothingToUndo    = "nothing_to_undo"
	ReasonInspectFailed    = "inspect_failed"
	ReasonNoExecutor       = "no_executor"
	ReasonStartRejected    = "start_rejected"
	ReasonAutomationFailed = "automation_failed"
	ReasonTimeout          = "timeout"
	ReasonCancelled        = "cancelled_by_user"
	ReasonLost             = "automation_lost"
	ReasonStartUnclear     = "start_unclear"
	ReasonNotStarted       = "not_started"
	ReasonEngineLost       = "engine_unreachable"
	ReasonResolved         = "resolved_by_operator"
)

// Job kinds. Inspect, verify and execute need the customer's account, so
// the worker only starts an ingest task for them; sweep runs in the worker.
const (
	InspectKind = "playbook.inspect"
	VerifyKind  = "playbook.verify"
	ExecuteKind = "playbook.execute"
	SweepKind   = "playbook.sweep"
)

// Event types of the outbox.
const (
	EventPlanReady          = events.PlanReady
	EventExecutionRequested = events.ExecutionRequested
	EventExecutionFinished  = events.ExecutionFinished
	EventExecutionVerified  = events.ExecutionVerified
	EventKillSwitch         = events.RemediationKillSwitch
)

// KillSwitchSetting is the tenant setting that stops every new automation.
const KillSwitchSetting = "remediation.kill_switch"

// Service is the API side of Optimization Playbooks.
type Service struct {
	Pool     *pgxpool.Pool
	Identity *identity.Service
	// Mode is the deployment's remediation mode (CT_REMEDIATION_MODE): off,
	// assisted or managed. A tenant gets at most this.
	Mode   string
	Logger *slog.Logger
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// enabled refuses everything but the status when the deployment is off.
func (s *Service) enabled() error {
	if s.Mode != playbook.ModeAssisted && s.Mode != playbook.ModeManaged {
		return ErrDisabled
	}
	return nil
}

func userEvent(actor identity.Actor, action, targetType, id string, details map[string]any) audit.Event {
	return audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: action, TargetType: targetType, TargetID: id,
		RequestID: actor.RequestID, Details: details}
}

func systemEvent(action, targetType, id string, details map[string]any) audit.Event {
	return audit.Event{ActorType: audit.ActorSystem, ActorID: "remediation-engine", Action: action, TargetType: targetType, TargetID: id,
		Details: details}
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic("remediation: value is not serializable: " + err.Error())
	}
	return raw
}

// KillSwitch is the tenant's kill switch.
type KillSwitch struct {
	On     bool       `json:"on"`
	Reason string     `json:"reason,omitempty"`
	By     string     `json:"by,omitempty"`
	At     *time.Time `json:"at,omitempty"`
}

func loadKillSwitch(ctx context.Context, q *dbgen.Queries) (KillSwitch, error) {
	row, err := q.GetTenantSetting(ctx, KillSwitchSetting)
	if db.IsNotFound(err) {
		return KillSwitch{}, nil
	}
	if err != nil {
		return KillSwitch{}, err
	}
	var k KillSwitch
	if err := json.Unmarshal(row.Value, &k); err != nil {
		// A setting that cannot be read stops automation instead of allowing it.
		return KillSwitch{On: true, Reason: "the kill switch setting is unreadable"}, nil
	}
	return k, nil
}

// loadPolicy returns the tenant's active execution policy and its version,
// or the read-only default (version 0) when the tenant never saved one.
func loadPolicy(ctx context.Context, q *dbgen.Queries) (playbook.Policy, int32, error) {
	row, err := q.GetActiveExecutionPolicy(ctx)
	if db.IsNotFound(err) {
		return playbook.DefaultPolicy(), 0, nil
	}
	if err != nil {
		return playbook.Policy{}, 0, err
	}
	var p playbook.Policy
	if err := json.Unmarshal(row.Policy, &p); err != nil {
		return playbook.Policy{}, 0, fmt.Errorf("remediation: policy version %d is unreadable: %w", row.Version, err)
	}
	return p.Normalize(), row.Version, nil
}

// Status is what the UI needs to decide what to show.
type Status struct {
	DeploymentMode string     `json:"deployment_mode"`
	TenantMode     string     `json:"tenant_mode"`
	EffectiveMode  string     `json:"effective_mode"`
	KillSwitch     KillSwitch `json:"kill_switch"`
	PolicyVersion  int32      `json:"policy_version"`
	PendingVersion *int32     `json:"pending_policy_version,omitempty"`
}

// Status returns the modes and the kill switch. It answers in every
// deployment, also where the feature is off.
func (s *Service) Status(ctx context.Context, tenant tenancy.ID) (Status, error) {
	mode := s.Mode
	if mode == "" {
		mode = playbook.ModeOff
	}
	out := Status{DeploymentMode: mode, TenantMode: playbook.ModeReadOnly, EffectiveMode: playbook.EffectiveMode(mode, playbook.ModeReadOnly)}
	if s.enabled() != nil {
		return out, nil
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		p, version, err := loadPolicy(ctx, q)
		if err != nil {
			return err
		}
		out.TenantMode, out.PolicyVersion = p.Mode, version
		out.EffectiveMode = playbook.EffectiveMode(mode, p.Mode)
		if out.KillSwitch, err = loadKillSwitch(ctx, q); err != nil {
			return err
		}
		pending, err := q.GetPendingExecutionPolicy(ctx)
		switch {
		case err == nil:
			out.PendingVersion = &pending.Version
		case !db.IsNotFound(err):
			return err
		}
		return nil
	})
	return out, err
}

// effective returns the tenant's effective mode and policy.
func (s *Service) effective(ctx context.Context, q *dbgen.Queries) (string, playbook.Policy, error) {
	p, _, err := loadPolicy(ctx, q)
	if err != nil {
		return "", playbook.Policy{}, err
	}
	return playbook.EffectiveMode(s.Mode, p.Mode), p, nil
}

// requireAssisted refuses plan work for a tenant that is read-only.
func (s *Service) requireAssisted(ctx context.Context, q *dbgen.Queries) (playbook.Policy, error) {
	mode, p, err := s.effective(ctx, q)
	if err != nil {
		return p, err
	}
	if mode != playbook.ModeAssisted && mode != playbook.ModeManaged {
		return p, denied(playbook.DenyTenantMode, "the tenant's execution policy is %s; an administrator must allow assisted remediation", p.Mode)
	}
	return p, nil
}
