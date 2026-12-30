package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// RemediationService is the API side of Optimization Playbooks (ADR-0017);
// *remediation.Service implements it. It never reaches into a customer
// account: plans are inspected and automations started by the ingest tasks.
type RemediationService interface {
	Status(ctx context.Context, tenant tenancy.ID) (remediation.Status, error)
	Playbooks(ctx context.Context, tenant tenancy.ID) ([]remediation.PlaybookInfo, error)
	Playbook(ctx context.Context, tenant tenancy.ID, id string, version int32) (remediation.PlaybookInfo, error)
	RegisterPlaybook(ctx context.Context, tenant tenancy.ID, actor identity.Actor, d playbook.Definition) (remediation.PlaybookInfo, error)
	RetirePlaybook(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) error
	Mappings(ctx context.Context, tenant tenancy.ID) ([]remediation.Mapping, error)
	SetMappings(ctx context.Context, tenant tenancy.ID, actor identity.Actor, list []remediation.Mapping) error
	PlanOf(ctx context.Context, tenant tenancy.ID, actionID string) (remediation.PlanView, error)
	CreatePlan(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, in remediation.CreatePlanInput) (remediation.Plan, error)
	ExportPlan(ctx context.Context, tenant tenancy.ID, actionID, lang string) (string, []byte, error)
	Executions(ctx context.Context, tenant tenancy.ID, actionID string) ([]remediation.Execution, error)
	Execution(ctx context.Context, tenant tenancy.ID, id string) (remediation.Execution, error)
	RequestExecution(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, in remediation.ExecutionInput) (remediation.Execution, error)
	Cancel(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id, reason string) (remediation.Execution, error)
	Resolve(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string, r remediation.Resolution) (remediation.Execution, error)
	Policy(ctx context.Context, tenant tenancy.ID) (remediation.PolicyView, error)
	SetPolicy(ctx context.Context, tenant tenancy.ID, actor identity.Actor, p playbook.Policy, reason string) (remediation.PolicyView, error)
	SetKillSwitch(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, on bool, reason string) (remediation.KillSwitch, error)
	Connections(ctx context.Context, tenant tenancy.ID) ([]remediation.Connection, error)
	CreateConnection(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in remediation.ConnectionInput) (remediation.Connection, error)
	UpdateConnection(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string, in remediation.ConnectionInput) (remediation.Connection, error)
}

type remediationHandlers struct {
	serviceBase
	svc RemediationService
}

// deniedProblem is the body of a refusal by the execution policy or a gate.
type deniedProblem struct {
	problem
	Reason string `json:"reason"`
}

func (h remediationHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var no *remediation.DeniedError
	trim := func(sentinel error) string {
		return strings.TrimPrefix(strings.TrimPrefix(err.Error(), sentinel.Error()), ": ")
	}
	switch {
	case errors.As(err, &no):
		// The reason is a stable code; the UI turns it into a sentence.
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(deniedProblem{problem: problem{Type: "about:blank", Title: http.StatusText(http.StatusConflict),
			Status: http.StatusConflict, Detail: no.Detail, Instance: r.URL.Path, Code: "policy_denied", RequestID: RequestID(r.Context())},
			Reason: no.Reason})
	case errors.Is(err, remediation.ErrDisabled):
		writeProblem(w, r, http.StatusNotFound, "not_configured", "This feature is not configured for this deployment.")
	case errors.Is(err, remediation.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", trim(remediation.ErrInvalid))
	case errors.Is(err, remediation.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, remediation.ErrForbidden):
		writeProblem(w, r, http.StatusForbidden, "forbidden", trim(remediation.ErrForbidden))
	case errors.Is(err, remediation.ErrState):
		writeProblem(w, r, http.StatusConflict, "invalid_state", trim(remediation.ErrState))
	default:
		h.serviceBase.fail(w, r, err)
	}
}

// ready reports whether the routes have a service; without one the feature
// is not configured.
func (h remediationHandlers) ready(w http.ResponseWriter, r *http.Request) bool {
	if h.svc == nil {
		h.fail(w, r, remediation.ErrDisabled)
		return false
	}
	return true
}

func (h remediationHandlers) status(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusOK, remediation.Status{DeploymentMode: playbook.ModeOff, TenantMode: playbook.ModeReadOnly, EffectiveMode: playbook.ModeOff})
		return
	}
	out, err := h.svc.Status(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h remediationHandlers) listPlaybooks(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	list, err := h.svc.Playbooks(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"playbooks": list, "custom_checks": playbook.CustomChecks()})
}

func (h remediationHandlers) getPlaybook(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	var version int64
	if s := r.URL.Query().Get("version"); s != "" {
		v, err := strconv.ParseInt(s, 10, 32)
		if err != nil || v < 1 {
			h.fail(w, r, invalidInput{"version must be a positive integer"})
			return
		}
		version = v
	}
	out, err := h.svc.Playbook(r.Context(), tenantOf(r), r.PathValue("playbook_id"), int32(version))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h remediationHandlers) registerPlaybook(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var d playbook.Definition
	if err := decodeJSON(r, &d); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.RegisterPlaybook(r.Context(), tenantOf(r), actor, d)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h remediationHandlers) retirePlaybook(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if err := h.svc.RetirePlaybook(r.Context(), tenantOf(r), actor, r.PathValue("playbook_id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h remediationHandlers) getMappings(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	list, err := h.svc.Mappings(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": list})
}

type mappingsRequest struct {
	Mappings []remediation.Mapping `json:"mappings"`
}

func (h remediationHandlers) setMappings(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req mappingsRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.svc.SetMappings(r.Context(), tenantOf(r), actor, req.Mappings); err != nil {
		h.fail(w, r, err)
		return
	}
	h.getMappings(w, r)
}

func (h remediationHandlers) getPlan(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	out, err := h.svc.PlanOf(r.Context(), tenantOf(r), r.PathValue("action_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h remediationHandlers) createPlan(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var in remediation.CreatePlanInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.CreatePlan(r.Context(), tenantOf(r), actor, r.PathValue("action_id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// The plan is inspected by an ingest task; it is ready or blocked later.
	writeJSON(w, http.StatusAccepted, out)
}

func (h remediationHandlers) exportPlan(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	name, body, err := h.svc.ExportPlan(r.Context(), tenantOf(r), r.PathValue("action_id"), r.URL.Query().Get("lang"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	attachment(w, name, "text/markdown; charset=utf-8", body)
}

func (h remediationHandlers) listExecutions(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	list, err := h.svc.Executions(r.Context(), tenantOf(r), r.PathValue("action_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"executions": list})
}

func (h remediationHandlers) requestExecution(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var in remediation.ExecutionInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.RequestExecution(r.Context(), tenantOf(r), actor, r.PathValue("action_id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (h remediationHandlers) getExecution(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	out, err := h.svc.Execution(r.Context(), tenantOf(r), r.PathValue("execution_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type reasonRequest struct {
	Reason string `json:"reason"`
}

func (h remediationHandlers) cancelExecution(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req reasonRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.Cancel(r.Context(), tenantOf(r), actor, r.PathValue("execution_id"), req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (h remediationHandlers) resolveExecution(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req remediation.Resolution
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.Resolve(r.Context(), tenantOf(r), actor, r.PathValue("execution_id"), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h remediationHandlers) getPolicy(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	out, err := h.svc.Policy(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type policyRequest struct {
	Policy playbook.Policy `json:"policy"`
	Reason string          `json:"reason"`
}

func (h remediationHandlers) setPolicy(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req policyRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.SetPolicy(r.Context(), tenantOf(r), actor, req.Policy, req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// A version that allows automation waits for a second person.
	status := http.StatusOK
	if out.Pending != nil {
		status = http.StatusAccepted
	}
	writeJSON(w, status, out)
}

type killSwitchRequest struct {
	On     bool   `json:"on"`
	Reason string `json:"reason"`
}

func (h remediationHandlers) setKillSwitch(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req killSwitchRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.SetKillSwitch(r.Context(), tenantOf(r), actor, p.Permissions, req.On, req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h remediationHandlers) listConnections(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	list, err := h.svc.Connections(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": list})
}

func (h remediationHandlers) createConnection(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var in remediation.ConnectionInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.CreateConnection(r.Context(), tenantOf(r), actor, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// The response carries the ExternalId, this once.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

func (h remediationHandlers) updateConnection(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r) {
		return
	}
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var in remediation.ConnectionInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.UpdateConnection(r.Context(), tenantOf(r), actor, r.PathValue("connection_id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
