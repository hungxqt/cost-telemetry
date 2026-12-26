package rbac

import "testing"

func TestMatrix(t *testing.T) {
	viewer := PermissionsOf([]Role{Viewer})
	if !viewer[CostRead] || viewer[IngestRun] || viewer[UsersManage] {
		t.Errorf("viewer permissions: %v", viewer)
	}
	admin := PermissionsOf([]Role{TenantAdmin})
	for _, p := range []Permission{UsersManage, AuditRead, ApprovalsDecide} {
		if !admin[p] {
			t.Errorf("tenant_admin lacks %s", p)
		}
	}
	// Separation of duties: only approvers and admins decide approvals.
	for _, r := range Roles() {
		if PermissionsOf([]Role{r})[ApprovalsDecide] && r != Approver && r != TenantAdmin {
			t.Errorf("%s may decide approvals", r)
		}
	}
	// Budgets: analysts import, approvers approve, nobody holds both by one role.
	for _, r := range Roles() {
		p := PermissionsOf([]Role{r})
		if p[BudgetsImport] && p[BudgetsApprove] {
			t.Errorf("%s may both import and approve budgets", r)
		}
		if p[BudgetsApprove] && r != Approver {
			t.Errorf("%s may approve budgets", r)
		}
	}
	// Optimization actions: whoever proposes cannot approve.
	for _, r := range Roles() {
		p := PermissionsOf([]Role{r})
		if p[ActionsPropose] && p[ActionsApprove] {
			t.Errorf("%s may both propose and approve actions", r)
		}
	}
	if !PermissionsOf([]Role{AppOwner})[FindingsRespond] || PermissionsOf([]Role{AppOwner})[ActionsPropose] {
		t.Error("owners answer findings but do not propose actions")
	}
	if !PermissionsOf([]Role{FinOpsAnalyst})[BudgetsImport] || !admin[NotificationsManage] {
		t.Error("analysts import budgets and admins manage notifications")
	}
	if !Privileged(TenantAdmin) || !Privileged(Approver) || Privileged(Viewer) {
		t.Error("privileged roles are tenant_admin and approver")
	}
	if _, err := ParseRole("root"); err == nil {
		t.Error("unknown role accepted")
	}
	if len(Roles()) != 6 {
		t.Errorf("roles = %v", Roles())
	}
}
