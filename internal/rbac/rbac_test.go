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
	// Managed remediation (ADR-0017): no single role sets the scope, approves
	// and runs. Administrators manage, approvers approve, operations execute.
	for _, r := range Roles() {
		p := PermissionsOf([]Role{r})
		held := 0
		for _, perm := range []Permission{RemediationManage, RemediationApprove, ActionsExecute} {
			if p[perm] {
				held++
			}
		}
		if held > 1 {
			t.Errorf("%s holds %d of remediation:manage, remediation:approve and actions:execute", r, held)
		}
		if p[ActionsExecute] && (p[ActionsApprove] || p[ActionsPropose]) {
			t.Errorf("%s may run an automation and also propose or approve its action", r)
		}
		if p[RemediationApprove] && r != Approver {
			t.Errorf("%s may approve an execution policy", r)
		}
		if p[RemediationManage] && r != TenantAdmin {
			t.Errorf("%s may manage remediation", r)
		}
		// Anyone on call can stop automation; viewers, analysts and owners cannot start or stop it.
		if (r == Viewer || r == FinOpsAnalyst || r == AppOwner) && (p[RemediationStop] || p[ActionsExecute] || p[RemediationManage]) {
			t.Errorf("%s holds a remediation permission", r)
		}
	}
	for _, r := range []Role{TenantAdmin, Approver, Operations} {
		if !PermissionsOf([]Role{r})[RemediationStop] {
			t.Errorf("%s cannot turn the kill switch on", r)
		}
	}
	if !PermissionsOf([]Role{Operations})[ActionsExecute] || !PermissionsOf([]Role{FinOpsAnalyst})[ActionsPropose] {
		t.Error("operations execute and analysts propose")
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
