package assistant

import (
	"slices"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/rbac"
)

// TestAssistantToolsAreReadOnly: the assistant analyses, explains and
// suggests. It has no tool that approves, starts or changes anything
// (ADR-0006, ADR-0017): every tool needs a read permission only, and no tool
// is named after an action.
func TestAssistantToolsAreReadOnly(t *testing.T) {
	read := []rbac.Permission{rbac.CostRead, rbac.AnomaliesRead, rbac.BudgetsRead, rbac.FindingsRead, rbac.ChargebackRead, rbac.ReportsRead,
		rbac.TicketsRead, rbac.SourcesRead, rbac.IngestRead}
	tools := NewToolbox(Services{}).Tools()
	if len(tools) == 0 {
		t.Fatal("the toolbox is empty")
	}
	for _, tool := range tools {
		if !slices.Contains(read, tool.Permission) {
			t.Errorf("tool %s needs %s, which is not a read permission", tool.Name, tool.Permission)
		}
		for _, verb := range []string{"execute", "approve", "apply", "rollback", "remediat", "propose", "submit", "create", "update", "delete", "set_", "run_", "start", "stop"} {
			if strings.Contains(tool.Name, verb) {
				t.Errorf("tool %s is named after an action (%s)", tool.Name, verb)
			}
		}
	}
	// No permission that changes remediation state is a read permission.
	for _, p := range []rbac.Permission{rbac.ActionsExecute, rbac.ActionsApprove, rbac.ActionsPropose, rbac.ActionsImplement, rbac.RemediationManage,
		rbac.RemediationApprove, rbac.RemediationStop} {
		if slices.Contains(read, p) {
			t.Errorf("%s is listed as a read permission", p)
		}
	}
}
