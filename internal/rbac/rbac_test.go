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
