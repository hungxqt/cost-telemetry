// Package httpapi assembles the HTTP API: routes, permissions and middleware.
//
// Every route declares a permission. Routes without one are rejected when the
// handler is built. A non-public route needs an authenticated principal that
// holds the permission (default deny); without an Authenticator every
// non-public route is denied.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/hungxqt/cost-telemetry/internal/platform/buildinfo"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
)

// Permission names the right needed to call a route (internal/rbac).
type Permission = rbac.Permission

// PermissionPublic marks routes reachable without authentication.
const PermissionPublic = rbac.Public

// Route binds a method and path pattern (net/http ServeMux syntax) to a handler.
type Route struct {
	Method     string
	Path       string
	Permission Permission
	Handler    http.HandlerFunc
}

// Pinger reports whether a dependency is reachable. *pgxpool.Pool satisfies it.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps are the dependencies of the HTTP API.
type Deps struct {
	Logger       *slog.Logger
	DB           Pinger
	Build        buildinfo.Info
	MaxBodyBytes int64
	HSTS         bool
	// Auth identifies callers; nil denies every non-public route.
	Auth     Authenticator
	Cost     CostReader
	Ingest   IngestControl
	Identity IdentityService
	Audit    AuditReader
	Login    AuthConfig
	// Budgets, anomalies, notification channels and break-glass sign-in.
	Budgets       BudgetService
	Anomalies     AnomalyService
	Notifications NotificationService
	Breakglass    BreakglassService // nil disables break-glass sign-in
	// Optimization findings, owner workflow and actions.
	Optimization OptimizationService
	// The AI assistant; nil or disabled hides it.
	Assistant AssistantService
	// Chargeback and period close, reports, tickets.
	Chargeback ChargebackService
	Reports    ReportService
	Tickets    TicketService
	// Cost data sources of every provider; nil hides the routes' data.
	Sources SourceService
	// The tenant's data policy and exchange rate sets; nil hides them.
	Governance GovernanceService
	FX         FXService
	// Optimization Playbooks (ADR-0017); nil when the deployment's
	// remediation mode is off: the routes then answer "not configured".
	Remediation RemediationService
	// SPA, when set, is served for GET requests outside /api/ (ADR-0007).
	SPA fs.FS
}

// NewHandler returns the API handler with all routes and middleware.
func NewHandler(d Deps) (http.Handler, error) {
	return newHandler(d, Routes(d))
}

// Routes lists every API route. The OpenAPI contract in api/openapi/openapi.yaml
// must describe exactly these routes; a test enforces it.
func Routes(d Deps) []Route {
	c := costHandlers{logger: d.Logger, cost: d.Cost, ingest: d.Ingest}
	a := adminHandlers{logger: d.Logger, identity: d.Identity, audit: d.Audit, auth: d.Login}
	base := serviceBase{logger: d.Logger}
	b := budgetHandlers{serviceBase: base, budgets: d.Budgets}
	an := anomalyHandlers{serviceBase: base, anomalies: d.Anomalies}
	ch := channelHandlers{serviceBase: base, channels: d.Notifications}
	bg := breakglassHandlers{serviceBase: base, breakglass: d.Breakglass, auth: d.Login}
	o := optimizationHandlers{logger: d.Logger, svc: d.Optimization}
	ai := assistantHandlers{logger: d.Logger, svc: d.Assistant}
	cb := chargebackHandlers{serviceBase: base, chargeback: d.Chargeback}
	rp := reportHandlers{serviceBase: base, reports: d.Reports}
	tk := ticketHandlers{serviceBase: base, tickets: d.Tickets}
	sr := sourceHandlers{serviceBase: base, sources: d.Sources}
	gv := governanceHandlers{serviceBase: base, policy: d.Governance, fx: d.FX}
	rm := remediationHandlers{serviceBase: base, svc: d.Remediation}
	routes := []Route{
		{Method: http.MethodGet, Path: "/healthz", Permission: PermissionPublic, Handler: healthz},
		{Method: http.MethodGet, Path: "/readyz", Permission: PermissionPublic, Handler: readyz(d.Logger, d.DB)},
		{Method: http.MethodGet, Path: "/api/v1/version", Permission: PermissionPublic, Handler: version(d.Build)},
		{Method: http.MethodGet, Path: "/api/v1/me", Permission: PermissionAuthenticated, Handler: me},
		{Method: http.MethodGet, Path: "/api/v1/cost/catalog", Permission: PermissionCostRead, Handler: catalog},
		{Method: http.MethodGet, Path: "/api/v1/cost/overview", Permission: PermissionCostRead, Handler: c.overview},
		{Method: http.MethodGet, Path: "/api/v1/cost/coverage", Permission: PermissionCostRead, Handler: c.coverage},
		{Method: http.MethodPost, Path: "/api/v1/cost/query", Permission: PermissionCostRead, Handler: c.query},
		{Method: http.MethodGet, Path: "/api/v1/cost/dimensions/{dimension}/values", Permission: PermissionCostRead, Handler: c.dimensionValues},
		{Method: http.MethodGet, Path: "/api/v1/cost/lineage", Permission: PermissionCostRead, Handler: sr.lineage},
		{Method: http.MethodGet, Path: "/api/v1/cost/converted", Permission: PermissionCostRead, Handler: gv.converted},
		{Method: http.MethodGet, Path: "/api/v1/fx/rate-sets", Permission: PermissionCostRead, Handler: gv.listRateSets},
		{Method: http.MethodPost, Path: "/api/v1/fx/rate-sets", Permission: PermissionFXManage, Handler: gv.createRateSet},
		{Method: http.MethodGet, Path: "/api/v1/fx/rate-sets/{rate_set_id}", Permission: PermissionCostRead, Handler: gv.getRateSet},
		{Method: http.MethodGet, Path: "/api/v1/governance/policy", Permission: PermissionSourcesRead, Handler: gv.getPolicy},
		{Method: http.MethodPut, Path: "/api/v1/governance/policy", Permission: PermissionGovernanceManage, Handler: gv.setPolicy},
		{Method: http.MethodGet, Path: "/api/v1/providers", Permission: PermissionCostRead, Handler: sr.providers},
		{Method: http.MethodGet, Path: "/api/v1/sources", Permission: PermissionSourcesRead, Handler: sr.listSources},
		{Method: http.MethodPost, Path: "/api/v1/sources", Permission: PermissionSourcesManage, Handler: sr.createSource},
		{Method: http.MethodGet, Path: "/api/v1/sources/conflicts", Permission: PermissionSourcesRead, Handler: sr.conflicts},
		{Method: http.MethodPut, Path: "/api/v1/sources/authorities", Permission: PermissionSourcesManage, Handler: sr.setAuthority},
		{Method: http.MethodGet, Path: "/api/v1/sources/{source_id}", Permission: PermissionSourcesRead, Handler: sr.getSource},
		{Method: http.MethodPatch, Path: "/api/v1/sources/{source_id}", Permission: PermissionSourcesManage, Handler: sr.updateSource},
		{Method: http.MethodPost, Path: "/api/v1/sources/{source_id}/check", Permission: PermissionIngestRun, Handler: sr.checkSource},
		{Method: http.MethodPost, Path: "/api/v1/sources/{source_id}/reload", Permission: PermissionIngestRun, Handler: sr.reloadSource},
		{Method: http.MethodGet, Path: "/api/v1/sources/{source_id}/snapshots", Permission: PermissionSourcesRead, Handler: sr.snapshots},
		{Method: http.MethodGet, Path: "/api/v1/sources/{source_id}/coverage", Permission: PermissionSourcesRead, Handler: sr.coverage},
		{Method: http.MethodGet, Path: "/api/v1/ingest/runs", Permission: PermissionIngestRead, Handler: c.listRuns},
		{Method: http.MethodPost, Path: "/api/v1/ingest/runs", Permission: PermissionIngestRun, Handler: c.requestRun},
		{Method: http.MethodGet, Path: "/api/v1/auth/login", Permission: PermissionPublic, Handler: a.login},
		{Method: http.MethodGet, Path: "/api/v1/auth/callback", Permission: PermissionPublic, Handler: a.callback},
		{Method: http.MethodPost, Path: "/api/v1/auth/logout", Permission: PermissionAuthenticated, Handler: a.logout},
		{Method: http.MethodGet, Path: "/api/v1/admin/users", Permission: PermissionUsersRead, Handler: a.listUsers},
		{Method: http.MethodPost, Path: "/api/v1/admin/users", Permission: PermissionUsersManage, Handler: a.createUser},
		{Method: http.MethodPost, Path: "/api/v1/admin/users/{user_id}/roles", Permission: PermissionUsersManage, Handler: a.changeRoles},
		{Method: http.MethodPost, Path: "/api/v1/admin/users/{user_id}/lock", Permission: PermissionUsersManage, Handler: a.setLocked(true)},
		{Method: http.MethodPost, Path: "/api/v1/admin/users/{user_id}/unlock", Permission: PermissionUsersManage, Handler: a.setLocked(false)},
		{Method: http.MethodGet, Path: "/api/v1/approvals", Permission: PermissionApprovalsRead, Handler: a.listApprovals},
		{Method: http.MethodPost, Path: "/api/v1/approvals/{request_id}/decision", Permission: PermissionApprovalsDecide, Handler: a.decide},
		{Method: http.MethodGet, Path: "/api/v1/admin/audit", Permission: PermissionAuditRead, Handler: a.listAudit},
		{Method: http.MethodGet, Path: "/api/v1/admin/audit/verify", Permission: PermissionAuditRead, Handler: a.verifyAudit},
		{Method: http.MethodPost, Path: "/api/v1/auth/breakglass", Permission: PermissionPublic, Handler: bg.breakglassLogin},
		{Method: http.MethodGet, Path: "/api/v1/budgets/template", Permission: PermissionBudgetsRead, Handler: b.budgetTemplate},
		{Method: http.MethodGet, Path: "/api/v1/budgets/versions", Permission: PermissionBudgetsRead, Handler: b.listBudgetVersions},
		{Method: http.MethodPost, Path: "/api/v1/budgets/versions", Permission: PermissionBudgetsImport, Handler: b.importBudget},
		{Method: http.MethodGet, Path: "/api/v1/budgets/versions/{version_id}", Permission: PermissionBudgetsRead, Handler: b.getBudgetVersion},
		{Method: http.MethodPost, Path: "/api/v1/budgets/versions/{version_id}/submit", Permission: PermissionBudgetsImport, Handler: b.submitBudget},
		{Method: http.MethodGet, Path: "/api/v1/budgets/status", Permission: PermissionBudgetsRead, Handler: b.budgetStatus},
		{Method: http.MethodGet, Path: "/api/v1/anomalies", Permission: PermissionAnomaliesRead, Handler: an.listAnomalies},
		{Method: http.MethodPost, Path: "/api/v1/anomalies/{anomaly_id}/status", Permission: PermissionAnomaliesManage, Handler: an.setAnomalyStatus},
		{Method: http.MethodGet, Path: "/api/v1/anomalies/rules", Permission: PermissionAnomaliesRead, Handler: an.anomalyRules},
		{Method: http.MethodPut, Path: "/api/v1/anomalies/rules", Permission: PermissionAnomaliesManage, Handler: an.setAnomalyRules},
		{Method: http.MethodGet, Path: "/api/v1/admin/notification-channels", Permission: PermissionNotificationsManage, Handler: ch.listChannels},
		{Method: http.MethodPost, Path: "/api/v1/admin/notification-channels", Permission: PermissionNotificationsManage, Handler: ch.createChannel},
		{Method: http.MethodPatch, Path: "/api/v1/admin/notification-channels/{channel_id}", Permission: PermissionNotificationsManage, Handler: ch.updateChannel},
		{Method: http.MethodDelete, Path: "/api/v1/admin/notification-channels/{channel_id}", Permission: PermissionNotificationsManage, Handler: ch.deleteChannel},
		{Method: http.MethodPost, Path: "/api/v1/admin/notification-channels/{channel_id}/test", Permission: PermissionNotificationsManage, Handler: ch.testChannel},
		{Method: http.MethodGet, Path: "/api/v1/admin/notification-deliveries", Permission: PermissionNotificationsManage, Handler: ch.listDeliveries},
		{Method: http.MethodGet, Path: "/api/v1/optimization/summary", Permission: PermissionFindingsRead, Handler: o.summary},
		{Method: http.MethodGet, Path: "/api/v1/optimization/findings", Permission: PermissionFindingsRead, Handler: o.listFindings},
		{Method: http.MethodGet, Path: "/api/v1/optimization/findings/{finding_id}", Permission: PermissionFindingsRead, Handler: o.getFinding},
		{Method: http.MethodPost, Path: "/api/v1/optimization/findings/{finding_id}/owner-request", Permission: PermissionFindingsManage, Handler: o.requestOwner},
		{Method: http.MethodPost, Path: "/api/v1/optimization/findings/{finding_id}/response", Permission: PermissionFindingsRespond, Handler: o.respond},
		{Method: http.MethodPost, Path: "/api/v1/optimization/findings/{finding_id}/actions", Permission: PermissionActionsPropose, Handler: o.propose},
		{Method: http.MethodGet, Path: "/api/v1/optimization/actions", Permission: PermissionFindingsRead, Handler: o.listActions},
		{Method: http.MethodGet, Path: "/api/v1/optimization/actions/export", Permission: PermissionFindingsRead, Handler: o.exportActions},
		{Method: http.MethodPost, Path: "/api/v1/optimization/actions/{action_id}/submit", Permission: PermissionActionsPropose, Handler: o.submitAction},
		{Method: http.MethodPost, Path: "/api/v1/optimization/actions/{action_id}/outcome", Permission: PermissionActionsImplement, Handler: o.recordOutcome},
		{Method: http.MethodGet, Path: "/api/v1/optimization/owners", Permission: PermissionFindingsRead, Handler: o.getOwners},
		{Method: http.MethodPut, Path: "/api/v1/optimization/owners", Permission: PermissionFindingsManage, Handler: o.setOwners},
		// Optimization Playbooks (ADR-0017). Plans are created by whoever may
		// propose actions; asking for an automation is its own permission.
		{Method: http.MethodGet, Path: "/api/v1/optimization/remediation", Permission: PermissionFindingsRead, Handler: rm.status},
		{Method: http.MethodGet, Path: "/api/v1/optimization/playbooks", Permission: PermissionFindingsRead, Handler: rm.listPlaybooks},
		{Method: http.MethodPost, Path: "/api/v1/optimization/playbooks", Permission: PermissionRemediationManage, Handler: rm.registerPlaybook},
		{Method: http.MethodGet, Path: "/api/v1/optimization/playbooks/{playbook_id}", Permission: PermissionFindingsRead, Handler: rm.getPlaybook},
		{Method: http.MethodPost, Path: "/api/v1/optimization/playbooks/{playbook_id}/retire", Permission: PermissionRemediationManage, Handler: rm.retirePlaybook},
		{Method: http.MethodGet, Path: "/api/v1/optimization/playbook-mappings", Permission: PermissionFindingsRead, Handler: rm.getMappings},
		{Method: http.MethodPut, Path: "/api/v1/optimization/playbook-mappings", Permission: PermissionRemediationManage, Handler: rm.setMappings},
		{Method: http.MethodGet, Path: "/api/v1/optimization/actions/{action_id}/plan", Permission: PermissionFindingsRead, Handler: rm.getPlan},
		{Method: http.MethodPost, Path: "/api/v1/optimization/actions/{action_id}/plans", Permission: PermissionActionsPropose, Handler: rm.createPlan},
		{Method: http.MethodGet, Path: "/api/v1/optimization/actions/{action_id}/plan/export", Permission: PermissionFindingsRead, Handler: rm.exportPlan},
		{Method: http.MethodGet, Path: "/api/v1/optimization/actions/{action_id}/executions", Permission: PermissionFindingsRead, Handler: rm.listExecutions},
		{Method: http.MethodPost, Path: "/api/v1/optimization/actions/{action_id}/executions", Permission: PermissionActionsExecute, Handler: rm.requestExecution},
		{Method: http.MethodGet, Path: "/api/v1/optimization/executions/{execution_id}", Permission: PermissionFindingsRead, Handler: rm.getExecution},
		{Method: http.MethodPost, Path: "/api/v1/optimization/executions/{execution_id}/cancel", Permission: PermissionActionsExecute, Handler: rm.cancelExecution},
		{Method: http.MethodPost, Path: "/api/v1/optimization/executions/{execution_id}/resolution", Permission: PermissionActionsExecute, Handler: rm.resolveExecution},
		{Method: http.MethodGet, Path: "/api/v1/admin/remediation/policy", Permission: PermissionFindingsRead, Handler: rm.getPolicy},
		{Method: http.MethodPut, Path: "/api/v1/admin/remediation/policy", Permission: PermissionRemediationManage, Handler: rm.setPolicy},
		{Method: http.MethodPut, Path: "/api/v1/admin/remediation/kill-switch", Permission: PermissionRemediationStop, Handler: rm.setKillSwitch},
		{Method: http.MethodGet, Path: "/api/v1/admin/remediation/connections", Permission: PermissionRemediationManage, Handler: rm.listConnections},
		{Method: http.MethodPost, Path: "/api/v1/admin/remediation/connections", Permission: PermissionRemediationManage, Handler: rm.createConnection},
		{Method: http.MethodPatch, Path: "/api/v1/admin/remediation/connections/{connection_id}", Permission: PermissionRemediationManage, Handler: rm.updateConnection},
		{Method: http.MethodGet, Path: "/api/v1/assistant/status", Permission: PermissionAssistantUse, Handler: ai.status},
		{Method: http.MethodPost, Path: "/api/v1/assistant/questions", Permission: PermissionAssistantUse, Handler: ai.ask},
		{Method: http.MethodGet, Path: "/api/v1/assistant/conversations", Permission: PermissionAssistantUse, Handler: ai.conversations},
		{Method: http.MethodGet, Path: "/api/v1/assistant/conversations/{conversation_id}", Permission: PermissionAssistantUse, Handler: ai.conversation},
		{Method: http.MethodGet, Path: "/api/v1/admin/assistant/usage", Permission: PermissionAssistantUsage, Handler: ai.usage},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/cost-centers", Permission: PermissionChargebackRead, Handler: cb.listCostCenters},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/cost-centers/{cost_center_id}", Permission: PermissionChargebackManage, Handler: cb.saveCostCenter},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/mapping", Permission: PermissionChargebackRead, Handler: cb.getMapping},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/mapping", Permission: PermissionChargebackManage, Handler: cb.setMapping},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods", Permission: PermissionChargebackRead, Handler: cb.listPeriods},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}", Permission: PermissionChargebackRead, Handler: cb.getPeriod},
		{Method: http.MethodPost, Path: "/api/v1/chargeback/periods/{period}/versions", Permission: PermissionChargebackManage, Handler: cb.requestVersion},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}/versions/{version}", Permission: PermissionChargebackRead, Handler: cb.getVersion},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}/versions/{version}/journal", Permission: PermissionChargebackRead, Handler: cb.journal},
		{Method: http.MethodPost, Path: "/api/v1/chargeback/periods/{period}/adjustments", Permission: PermissionChargebackManage, Handler: cb.addAdjustment},
		{Method: http.MethodDelete, Path: "/api/v1/chargeback/adjustments/{adjustment_id}", Permission: PermissionChargebackManage, Handler: cb.deleteAdjustment},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/periods/{period}/invoices", Permission: PermissionChargebackManage, Handler: cb.saveInvoice},
		{Method: http.MethodDelete, Path: "/api/v1/chargeback/periods/{period}/invoices/{source_id}/{invoice_ref}", Permission: PermissionChargebackManage, Handler: cb.deleteInvoice},
		{Method: http.MethodGet, Path: "/api/v1/reports", Permission: PermissionReportsRead, Handler: rp.listReports},
		{Method: http.MethodPost, Path: "/api/v1/reports", Permission: PermissionReportsCreate, Handler: rp.requestReport},
		{Method: http.MethodGet, Path: "/api/v1/reports/{report_id}", Permission: PermissionReportsRead, Handler: rp.getReport},
		{Method: http.MethodGet, Path: "/api/v1/reports/{report_id}/files/{name}", Permission: PermissionReportsRead, Handler: rp.reportFile},
		{Method: http.MethodGet, Path: "/api/v1/admin/reports/schedule", Permission: PermissionReportsSchedule, Handler: rp.getReportSchedule},
		{Method: http.MethodPut, Path: "/api/v1/admin/reports/schedule", Permission: PermissionReportsSchedule, Handler: rp.setReportSchedule},
		{Method: http.MethodGet, Path: "/api/v1/tickets", Permission: PermissionTicketsRead, Handler: tk.listTickets},
		{Method: http.MethodPost, Path: "/api/v1/tickets", Permission: PermissionTicketsManage, Handler: tk.createTicket},
		{Method: http.MethodGet, Path: "/api/v1/tickets/sla", Permission: PermissionTicketsRead, Handler: tk.getSLA},
		{Method: http.MethodPut, Path: "/api/v1/admin/tickets/sla", Permission: PermissionTicketsConfigure, Handler: tk.setSLA},
		{Method: http.MethodGet, Path: "/api/v1/tickets/{ticket_id}", Permission: PermissionTicketsRead, Handler: tk.getTicket},
		{Method: http.MethodPatch, Path: "/api/v1/tickets/{ticket_id}", Permission: PermissionTicketsRespond, Handler: tk.updateTicket},
		{Method: http.MethodPut, Path: "/api/v1/tickets/{ticket_id}/checklist/{item_no}", Permission: PermissionTicketsRespond, Handler: tk.setChecklistItem},
		{Method: http.MethodPost, Path: "/api/v1/tickets/{ticket_id}/rollback", Permission: PermissionTicketsManage, Handler: tk.rollbackTicket},
	}
	return routes
}

func newHandler(d Deps, routes []Route) (http.Handler, error) {
	if d.Logger == nil {
		return nil, errors.New("httpapi: logger is required")
	}
	mux := http.NewServeMux()
	seen := make(map[string]bool, len(routes))
	for _, rt := range routes {
		pattern := rt.Method + " " + rt.Path
		switch {
		case rt.Permission == "":
			return nil, fmt.Errorf("httpapi: route %s has no permission", pattern)
		case rt.Handler == nil:
			return nil, fmt.Errorf("httpapi: route %s has no handler", pattern)
		case seen[pattern]:
			return nil, fmt.Errorf("httpapi: route %s is registered twice", pattern)
		}
		seen[pattern] = true
		mux.Handle(pattern, authorize(d.Auth, d.Logger, rt.Permission, rt.Handler))
	}
	notFound := func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	}
	mux.HandleFunc("/", spaHandler(d.SPA, notFound))

	var h http.Handler = mux
	h = limitBody(d.MaxBodyBytes, h)
	h = securityHeaders(d.HSTS, h)
	h = accessLog(d.Logger, h)
	h = recoverPanics(d.Logger, h)
	h = withRequestID(h)
	h = otelhttp.NewHandler(h, "http.server",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return "HTTP " + r.Method }))
	return h, nil
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func readyz(logger *slog.Logger, db Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if db == nil {
			writeProblem(w, r, http.StatusServiceUnavailable, "not_ready", "A required dependency is unavailable.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			logger.WarnContext(r.Context(), "readiness check failed", slog.String("dependency", "database"), slog.Any("error", err))
			writeProblem(w, r, http.StatusServiceUnavailable, "not_ready", "A required dependency is unavailable.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	}
}

func version(info buildinfo.Info) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, info)
	}
}
