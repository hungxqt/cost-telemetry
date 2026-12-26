// Package rbac defines the roles of a tenant (docs/requirements.md §2) and
// the permissions each role holds. The HTTP layer checks permissions only;
// roles never appear in handlers.
package rbac

import (
	"fmt"
	"sort"
)

// Permission is a right checked by the API for a route.
type Permission string

// Permissions.
const (
	Public          Permission = "public"        // no authentication
	Authenticated   Permission = "authenticated" // any signed-in user
	CostRead        Permission = "cost:read"
	IngestRead      Permission = "ingest:read"
	IngestRun       Permission = "ingest:run"
	UsersRead       Permission = "users:read"
	UsersManage     Permission = "users:manage"
	ApprovalsRead   Permission = "approvals:read"
	ApprovalsDecide Permission = "approvals:decide"
	AuditRead       Permission = "audit:read"
	// Phase 3: budgets, anomalies and notifications.
	BudgetsRead         Permission = "budgets:read"
	BudgetsImport       Permission = "budgets:import"
	BudgetsApprove      Permission = "budgets:approve"
	AnomaliesRead       Permission = "anomalies:read"
	AnomaliesManage     Permission = "anomalies:manage"
	NotificationsManage Permission = "notifications:manage"
	// Phase 4: optimization findings, the owner workflow and actions.
	FindingsRead     Permission = "findings:read"
	FindingsManage   Permission = "findings:manage"
	FindingsRespond  Permission = "findings:respond"
	ActionsPropose   Permission = "actions:propose"
	ActionsApprove   Permission = "actions:approve"
	ActionsImplement Permission = "actions:implement"
	// Phase 5: the AI assistant. Its tools still check the permissions above.
	AssistantUse   Permission = "assistant:use"
	AssistantUsage Permission = "assistant:usage"
)

// Role is a role of a tenant user.
type Role string

// Roles.
const (
	Viewer        Role = "viewer"
	FinOpsAnalyst Role = "finops_analyst"
	AppOwner      Role = "app_owner"
	Approver      Role = "approver"
	Operations    Role = "operations"
	TenantAdmin   Role = "tenant_admin"
)

// Budgets are approved by approvers only (Finance), never by the analysts
// who import them or by tenant administrators (segregation of duties).
// Optimization actions follow the same split: analysts propose, approvers
// approve, operations record what the customer's change process did, and
// owners answer for their own resources.
var matrix = map[Role][]Permission{
	Viewer: {CostRead, BudgetsRead, AnomaliesRead, FindingsRead},
	FinOpsAnalyst: {CostRead, IngestRead, IngestRun, BudgetsRead, BudgetsImport, AnomaliesRead, AnomaliesManage,
		FindingsRead, FindingsManage, FindingsRespond, ActionsPropose},
	AppOwner:   {CostRead, BudgetsRead, AnomaliesRead, FindingsRead, FindingsRespond},
	Approver:   {CostRead, ApprovalsRead, ApprovalsDecide, BudgetsRead, BudgetsApprove, AnomaliesRead, FindingsRead, ActionsApprove},
	Operations: {CostRead, IngestRead, AnomaliesRead, FindingsRead, ActionsImplement},
	TenantAdmin: {CostRead, IngestRead, IngestRun, UsersRead, UsersManage, ApprovalsRead, ApprovalsDecide, AuditRead,
		BudgetsRead, AnomaliesRead, NotificationsManage, FindingsRead},
}

// Privileged reports whether granting or revoking r needs a second person
// (maker-checker, ADR-0008): roles that change who may do what.
func Privileged(r Role) bool { return r == TenantAdmin || r == Approver }

// ParseRole validates a role name.
func ParseRole(s string) (Role, error) {
	r := Role(s)
	if _, ok := matrix[r]; !ok {
		return "", fmt.Errorf("rbac: unknown role %q", s)
	}
	return r, nil
}

// Roles returns every role, sorted.
func Roles() []Role {
	out := make([]Role, 0, len(matrix))
	for r := range matrix {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func init() {
	// Every role may ask the assistant; what it can read depends on the
	// asker's other permissions. Administrators see the tenant's AI usage.
	for r := range matrix {
		matrix[r] = append(matrix[r], AssistantUse)
	}
	matrix[TenantAdmin] = append(matrix[TenantAdmin], AssistantUsage)
}

// PermissionsOf returns the union of the roles' permissions.
func PermissionsOf(roles []Role) map[Permission]bool {
	out := map[Permission]bool{}
	for _, r := range roles {
		for _, p := range matrix[r] {
			out[p] = true
		}
	}
	return out
}

// All returns every permission held by some role.
func All() []Permission {
	seen := map[Permission]bool{}
	for _, ps := range matrix {
		for _, p := range ps {
			seen[p] = true
		}
	}
	out := make([]Permission, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
