package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeOptimization struct {
	filter   optimize.Filter
	outcomes int
}

func (f *fakeOptimization) Summary(context.Context, tenancy.ID) ([]optimize.SummaryLine, error) {
	return []optimize.SummaryLine{}, nil
}
func (f *fakeOptimization) List(_ context.Context, _ tenancy.ID, fl optimize.Filter) ([]optimize.Finding, error) {
	f.filter = fl
	return []optimize.Finding{}, nil
}
func (f *fakeOptimization) Get(context.Context, tenancy.ID, string) (optimize.Finding, []optimize.Alternative, error) {
	return optimize.Finding{}, nil, optimize.ErrNotFound
}
func (f *fakeOptimization) RequestOwner(context.Context, tenancy.ID, identity.Actor, string, string) error {
	return optimize.ErrState
}
func (f *fakeOptimization) Respond(_ context.Context, _ tenancy.ID, _ identity.Actor, perms map[rbac.Permission]bool, _ string, _ optimize.Response) error {
	if !perms[rbac.FindingsManage] {
		return optimize.ErrForbidden
	}
	return nil
}
func (f *fakeOptimization) Propose(context.Context, tenancy.ID, identity.Actor, string, optimize.ProposeInput) (optimize.Action, error) {
	return optimize.Action{ID: "a1", Status: "proposed"}, nil
}
func (f *fakeOptimization) Submit(context.Context, tenancy.ID, identity.Actor, string) (identity.Approval, error) {
	return identity.Approval{ID: "r1"}, nil
}
func (f *fakeOptimization) RecordOutcome(context.Context, tenancy.ID, identity.Actor, string, optimize.Outcome) error {
	f.outcomes++
	return nil
}
func (f *fakeOptimization) Actions(context.Context, tenancy.ID, []string, int) ([]optimize.Action, error) {
	return []optimize.Action{}, nil
}
func (f *fakeOptimization) ExportApproved(context.Context, tenancy.ID) ([]byte, error) {
	return []byte("action_id,finding_id\na1,f1\n"), nil
}
func (f *fakeOptimization) GetOwners(context.Context, tenancy.ID) (optimize.Owners, error) {
	return optimize.Owners{TagKey: "app", Mappings: []optimize.OwnerMapping{}}, nil
}
func (f *fakeOptimization) SetOwners(context.Context, tenancy.ID, identity.Actor, optimize.Owners) error {
	return nil
}

func TestOptimizationRoutes(t *testing.T) {
	var logs bytes.Buffer
	d, fi := sessionDeps(&logs)
	fi.sessions["owner"] = &identity.Session{Tenant: "tenant-a", UserID: "owner-1", Roles: []rbac.Role{rbac.AppOwner}}
	fi.sessions["analyst"] = &identity.Session{Tenant: "tenant-a", UserID: "analyst-1", Roles: []rbac.Role{rbac.FinOpsAnalyst}}
	fi.sessions["ops"] = &identity.Session{Tenant: "tenant-a", UserID: "ops-1", Roles: []rbac.Role{rbac.Operations}}
	fo := &fakeOptimization{}
	d.Optimization = fo
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}

	if rec := serve(t, h, http.MethodGet, "/api/v1/optimization/findings?mine=true&status=open,accepted", "", withCookie("owner", false)); rec.Code != http.StatusOK ||
		fo.filter.OwnerUserID != "owner-1" || len(fo.filter.Statuses) != 2 {
		t.Errorf("mine: %d %+v", rec.Code, fo.filter)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/findings/f1/actions", `{"summary":"stop"}`, withCookie("owner", true)); rec.Code != http.StatusForbidden {
		t.Errorf("owner proposing: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/findings/f1/actions", `{"summary":"stop"}`, withCookie("analyst", true)); rec.Code != http.StatusCreated {
		t.Errorf("analyst proposing: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/findings/f1/response", `{"decision":"accept"}`, withCookie("owner", true)); rec.Code != http.StatusForbidden {
		t.Errorf("owner of another resource: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/findings/f1/owner-request", `{}`, withCookie("analyst", true)); rec.Code != http.StatusConflict {
		t.Errorf("owner request in a wrong state: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/outcome", `{"status":"implemented","change_ref":"CHG-1"}`, withCookie("analyst", true)); rec.Code != http.StatusForbidden || fo.outcomes != 0 {
		t.Errorf("analyst recording an outcome: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/optimization/actions/a1/outcome", `{"status":"implemented","change_ref":"CHG-1"}`, withCookie("ops", true)); rec.Code != http.StatusNoContent || fo.outcomes != 1 {
		t.Errorf("operations recording an outcome: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodGet, "/api/v1/optimization/actions/export", "", withCookie("viewer", false))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("export: %d %v", rec.Code, rec.Header())
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/optimization/findings/f9", "", withCookie("viewer", false)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown finding: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/optimization/owners", `{"tag_key":"app","mappings":[]}`, withCookie("owner", true)); rec.Code != http.StatusForbidden {
		t.Errorf("owner changing owner settings: %d", rec.Code)
	}
}
