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
	// Budgets, anomalies and notifications.
	BudgetsRead         Permission = "budgets:read"
	BudgetsImport       Permission = "budgets:import"
	BudgetsApprove      Permission = "budgets:approve"
	AnomaliesRead       Permission = "anomalies:read"
	AnomaliesManage     Permission = "anomalies:manage"
	NotificationsManage Permission = "notifications:manage"
	// Optimization findings, the owner workflow and actions.
	FindingsRead     Permission = "findings:read"
	FindingsManage   Permission = "findings:manage"
	FindingsRespond  Permission = "findings:respond"
	ActionsPropose   Permission = "actions:propose"
	ActionsApprove   Permission = "actions:approve"
	ActionsImplement Permission = "actions:implement"
	// The AI assistant. Its tools still check the permissions above.
	AssistantUse   Permission = "assistant:use"
	AssistantUsage Permission = "assistant:usage"
	// Chargeback and period close, reports, tickets.
	ChargebackRead    Permission = "chargeback:read"
	ChargebackManage  Permission = "chargeback:manage"
	ChargebackApprove Permission = "chargeback:approve"
	ReportsRead       Permission = "reports:read"
	ReportsCreate     Permission = "reports:create"
	ReportsSchedule   Permission = "reports:schedule"
	TicketsRead       Permission = "tickets:read"
	TicketsManage     Permission = "tickets:manage"
	TicketsRespond    Permission = "tickets:respond"
	TicketsConfigure  Permission = "tickets:configure"
	// Cost data sources: their configuration, health, snapshots and coverage
	// (read), and adding or changing sources and scope authority (manage).
	// Reloads and connection tests need ingest:run.
	SourcesRead   Permission = "sources:read"
	SourcesManage Permission = "sources:manage"
	// The tenant's data policy (cross-cloud transfer, residency, retention,
	// AI processing): read with sources:read, changed by administrators.
	GovernanceManage Permission = "governance:manage"
	// Exchange rate sets: read with cost:read, created by analysts.
	FXManage Permission = "fx:manage"
	// Optimization Playbooks (ADR-0017). Plans are read with findings:read
	// and created with actions:propose. Asking for an automation of an
	// approved plan is its own right, apart from recording what the
	// customer's people did (actions:implement). The execution policy, the
	// connections and the tenant's playbooks are managed by administrators;
	// a policy that allows automation is approved by approvers; anyone on
	// call may turn the kill switch on.
	ActionsExecute     Permission = "actions:execute"
	RemediationManage  Permission = "remediation:manage"
	RemediationApprove Permission = "remediation:approve"
	RemediationStop    Permission = "remediation:stop"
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
// owners answer for their own resources. Period close and restatements are
// requested by analysts and approved by approvers; tickets are handled by
// analysts and operations, and owners work on the tickets assigned to them.
//
// Managed remediation keeps three duties apart: administrators set where
// automation may run (remediation:manage) but neither approve nor run it;
// approvers approve the policy and each plan but do not run them; operations
// ask for the automation of an approved plan (actions:execute) but neither
// set the scope nor approve. Holding all three roles still does not let a
// person approve what they proposed.
var matrix = map[Role][]Permission{
	Viewer: {CostRead, BudgetsRead, AnomaliesRead, FindingsRead, ChargebackRead, ReportsRead, TicketsRead},
	FinOpsAnalyst: {CostRead, IngestRead, IngestRun, BudgetsRead, BudgetsImport, AnomaliesRead, AnomaliesManage,
		FindingsRead, FindingsManage, FindingsRespond, ActionsPropose, ChargebackRead, ChargebackManage, ReportsRead,
		ReportsCreate, TicketsRead, TicketsManage, TicketsRespond, SourcesRead, FXManage},
	AppOwner: {CostRead, BudgetsRead, AnomaliesRead, FindingsRead, FindingsRespond, ReportsRead, TicketsRead, TicketsRespond},
	Approver: {CostRead, ApprovalsRead, ApprovalsDecide, BudgetsRead, BudgetsApprove, AnomaliesRead, FindingsRead, ActionsApprove,
		ChargebackRead, ChargebackApprove, ReportsRead, ReportsCreate, TicketsRead, RemediationApprove, RemediationStop},
	Operations: {CostRead, IngestRead, AnomaliesRead, FindingsRead, ActionsImplement, ReportsRead, TicketsRead, TicketsManage, TicketsRespond,
		SourcesRead, ActionsExecute, RemediationStop},
	TenantAdmin: {CostRead, IngestRead, IngestRun, UsersRead, UsersManage, ApprovalsRead, ApprovalsDecide, AuditRead,
		BudgetsRead, AnomaliesRead, NotificationsManage, FindingsRead, ChargebackRead, ReportsRead, ReportsSchedule, TicketsRead, TicketsConfigure,
		SourcesRead, SourcesManage, GovernanceManage, RemediationManage, RemediationStop},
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
