package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// fakeRemediation implements the calls the tests make; any other call
// panics on the nil embedded interface.
type fakeRemediation struct {
	RemediationService
	executions int
	plans      int
	deny       *remediation.DeniedError
	killPerms  map[rbac.Permission]bool
	policy     playbook.Policy
}

func (f *fakeRemediation) Status(context.Context, tenancy.ID) (remediation.Status, error) {
	return remediation.Status{DeploymentMode: playbook.ModeManaged, TenantMode: playbook.ModeManaged, EffectiveMode: playbook.ModeManaged}, nil
}

func (f *fakeRemediation) PlanOf(_ context.Context, _ tenancy.ID, id string) (remediation.PlanView, error) {
	if id == "missing" {
		return remediation.PlanView{}, remediation.ErrNotFound
	}
	return remediation.PlanView{ActionID: id, Mode: playbook.ModeManaged, History: []remediation.PlanSummary{}, Playbooks: []remediation.PlaybookOption{}}, nil
}

func (f *fakeRemediation) CreatePlan(context.Context, tenancy.ID, identity.Actor, string, remediation.CreatePlanInput) (remediation.Plan, error) {
	f.plans++
	return remediation.Plan{ID: "p1", Status: "inspecting"}, nil
}

func (f *fakeRemediation) ExportPlan(_ context.Context, _ tenancy.ID, _, lang string) (string, []byte, error) {
	return "playbook-" + lang + ".md", []byte("# plan"), nil
}

func (f *fakeRemediation) RequestExecution(context.Context, tenancy.ID, identity.Actor, string, remediation.ExecutionInput) (remediation.Execution, error) {
	if f.deny != nil {
		return remediation.Execution{}, f.deny
	}
	f.executions++
	return remediation.Execution{ID: "e1", Status: playbook.ExecPending}, nil
}

func (f *fakeRemediation) Resolve(context.Context, tenancy.ID, identity.Actor, string, remediation.Resolution) (remediation.Execution, error) {
	return remediation.Execution{}, remediation.ErrState
}

func (f *fakeRemediation) SetPolicy(_ context.Context, _ tenancy.ID, _ identity.Actor, p playbook.Policy, _ string) (remediation.PolicyView, error) {
	f.policy = p
	v := remediation.PolicyView{Active: remediation.PolicyVersion{Version: 1, Policy: playbook.DefaultPolicy(), Status: "active"}}
	if p.Mode == playbook.ModeManaged {
		v.Pending = &remediation.PolicyVersion{Version: 2, Policy: p, Status: "pending"}
	}
	return v, nil
}

func (f *fakeRemediation) SetKillSwitch(_ context.Context, _ tenancy.ID, _ identity.Actor, perms map[rbac.Permission]bool, on bool, _ string) (remediation.KillSwitch, error) {
	f.killPerms = perms
	if !on && !perms[rbac.RemediationManage] {
		return remediation.KillSwitch{}, remediation.ErrForbidden
	}
	return remediation.KillSwitch{On: on}, nil
}

func (f *fakeRemediation) Connections(context.Context, tenancy.ID) ([]remediation.Connection, error) {
	return []remediation.Connection{}, nil
}

func (f *fakeRemediation) CreateConnection(context.Context, tenancy.ID, identity.Actor, remediation.ConnectionInput) (remediation.Connection, error) {
	return remediation.Connection{ID: "c1", ExternalID: "ct-0123456789abcdef0123456789abcdef"}, nil
}

func (f *fakeRemediation) RegisterPlaybook(context.Context, tenancy.ID, identity.Actor, playbook.Definition) (remediation.PlaybookInfo, error) {
	return remediation.PlaybookInfo{}, remediation.ErrInvalid
}

func TestRemediationRoutes(t *testing.T) {
	var logs bytes.Buffer
	d, fi := sessionDeps(&logs)
	for name, role := range map[string]rbac.Role{"analyst": rbac.FinOpsAnalyst, "ops": rbac.Operations, "approver": rbac.Approver,
		"admin": rbac.TenantAdmin, "owner": rbac.AppOwner} {
		fi.sessions[name] = &identity.Session{Tenant: "tenant-a", UserID: name + "-1", Roles: []rbac.Role{role}}
	}
	execute := `{"kind":"apply","change_ref":"CHG-1"}`

	// Mode off: the status says so, and every other route is not configured.
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodGet, "/api/v1/optimization/remediation", "", withCookie("viewer", false))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deployment_mode":"off"`) || !strings.Contains(rec.Body.String(), `"effective_mode":"off"`) {
		t.Fatalf("status with the mode off: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path, body, who string }{
		{http.MethodGet, "/api/v1/optimization/playbooks", "", "viewer"},
		{http.MethodGet, "/api/v1/optimization/actions/a1/plan", "", "viewer"},
		{http.MethodPost, "/api/v1/optimization/actions/a1/plans", `{}`, "analyst"},
		{http.MethodPost, "/api/v1/optimization/actions/a1/executions", execute, "ops"},
		{http.MethodPut, "/api/v1/admin/remediation/policy", `{"policy":{},"reason":"x"}`, "admin"},
		{http.MethodPut, "/api/v1/admin/remediation/kill-switch", `{"on":true,"reason":"x"}`, "ops"},
		{http.MethodGet, "/api/v1/admin/remediation/connections", "", "admin"},
	} {
		rec := serve(t, h, c.method, c.path, c.body, withCookie(c.who, c.method != http.MethodGet))
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"not_configured"`) {
			t.Errorf("%s %s with the mode off: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}

	fr := &fakeRemediation{}
	d.Remediation = fr
	if h, err = NewHandler(d); err != nil {
		t.Fatal(err)
	}
	// Reading a plan needs findings:read; creating one needs actions:propose.
	if rec := serve(t, h, http.MethodGet, "/api/v1/optimization/actions/a1/plan", "", withCookie("viewer", false)); rec.Code != http.StatusOK {
		t.Errorf("viewer reading a plan: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/optimization/actions/missing/plan", "", withCookie("viewer", false)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown action: %d", rec.Code)
	}
	for who, want := range map[string]int{"viewer": http.StatusForbidden, "ops": http.StatusForbidden, "approver": http.StatusForbidden,
		"admin": http.StatusForbidden, "analyst": http.StatusAccepted} {
		if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/plans", `{"playbook_id":"aws.ebs.gp2-to-gp3"}`, withCookie(who, true)); rec.Code != want {
			t.Errorf("%s creating a plan: %d, want %d", who, rec.Code, want)
		}
	}
	// Only operations ask for an automation: not the analyst who proposed,
	// the approver who approved or the administrator who set the scope.
	for who, want := range map[string]int{"viewer": http.StatusForbidden, "owner": http.StatusForbidden, "analyst": http.StatusForbidden,
		"approver": http.StatusForbidden, "admin": http.StatusForbidden, "ops": http.StatusAccepted} {
		if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/executions", execute, withCookie(who, true)); rec.Code != want {
			t.Errorf("%s requesting an execution: %d, want %d", who, rec.Code, want)
		}
	}
	if fr.executions != 1 || fr.plans != 1 {
		t.Errorf("%d executions and %d plans reached the service", fr.executions, fr.plans)
	}
	// A cookie session without the CSRF header starts nothing.
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/executions", execute, withCookie("ops", false)); rec.Code != http.StatusForbidden || fr.executions != 1 {
		t.Errorf("execution without the CSRF header: %d", rec.Code)
	}
	// A refusal carries its stable reason code.
	fr.deny = &remediation.DeniedError{Reason: playbook.DenyKillSwitch, Detail: "the kill switch is on"}
	rec = serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/executions", execute, withCookie("ops", true))
	var problem map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &problem)
	if rec.Code != http.StatusConflict || problem["code"] != "policy_denied" || problem["reason"] != "kill_switch" ||
		rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("denied execution: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/executions/e1/resolution", `{"status":"succeeded","note":"checked"}`, withCookie("ops", true)); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"code":"invalid_state"`) {
		t.Errorf("resolving an execution that is not unknown: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/executions/e1/resolution", `{"status":"succeeded","note":"checked"}`, withCookie("approver", true)); rec.Code != http.StatusForbidden {
		t.Errorf("approver resolving an execution: %d", rec.Code)
	}

	// The policy is the administrator's; a managed version waits for approval.
	for who, want := range map[string]int{"ops": http.StatusForbidden, "approver": http.StatusForbidden, "analyst": http.StatusForbidden, "admin": http.StatusAccepted} {
		if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/policy", `{"policy":{"mode":"managed"},"reason":"dev only"}`, withCookie(who, true)); rec.Code != want {
			t.Errorf("%s saving a managed policy: %d, want %d", who, rec.Code, want)
		}
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/policy", `{"policy":{"mode":"assisted"},"reason":"start"}`, withCookie("admin", true)); rec.Code != http.StatusOK {
		t.Errorf("assisted policy: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/policy", `{"policy":{"mode":"managed","allow_everything":true},"reason":"x"}`, withCookie("admin", true)); rec.Code != http.StatusBadRequest {
		t.Errorf("policy with an unknown field: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/remediation/policy", "", withCookie("viewer", false)); rec.Code == http.StatusForbidden {
		t.Errorf("viewer reading the policy: %d", rec.Code)
	}

	// Anyone on call turns the kill switch on; turning it off is the administrator's.
	for who, want := range map[string]int{"viewer": http.StatusForbidden, "analyst": http.StatusForbidden, "owner": http.StatusForbidden,
		"ops": http.StatusOK, "approver": http.StatusOK, "admin": http.StatusOK} {
		if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/kill-switch", `{"on":true,"reason":"incident"}`, withCookie(who, true)); rec.Code != want {
			t.Errorf("%s turning the kill switch on: %d, want %d", who, rec.Code, want)
		}
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/kill-switch", `{"on":false,"reason":"all clear"}`, withCookie("ops", true)); rec.Code != http.StatusForbidden ||
		fr.killPerms[rbac.RemediationManage] {
		t.Errorf("operations turning the kill switch off: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/admin/remediation/kill-switch", `{"on":false,"reason":"all clear"}`, withCookie("admin", true)); rec.Code != http.StatusOK {
		t.Errorf("administrator turning the kill switch off: %d", rec.Code)
	}

	// Connections, with their ExternalId, are the administrator's.
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/remediation/connections", "", withCookie("ops", false)); rec.Code != http.StatusForbidden {
		t.Errorf("operations listing connections: %d", rec.Code)
	}
	rec = serve(t, h, http.MethodPost, "/api/v1/admin/remediation/connections", `{"provider":"aws","account_id":"111122223333","source_id":"payer"}`, withCookie("admin", true))
	if rec.Code != http.StatusCreated || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), `"external_id"`) {
		t.Errorf("create connection: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/playbooks", `{"id":"custom.x"}`, withCookie("analyst", true)); rec.Code != http.StatusForbidden {
		t.Errorf("analyst registering a playbook: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/playbooks", `{"id":"custom.x","script":"rm -rf /"}`, withCookie("admin", true)); rec.Code != http.StatusBadRequest {
		t.Errorf("playbook with an unknown field: %d", rec.Code)
	}

	rec = serve(t, h, http.MethodGet, "/api/v1/optimization/actions/a1/plan/export?lang=vi", "", withCookie("viewer", false))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "playbook-vi.md") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("export: %d %v", rec.Code, rec.Header())
	}
}
