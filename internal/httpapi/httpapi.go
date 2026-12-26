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
	// Phase 3: budgets, anomalies, notification channels, break-glass sign-in.
	Budgets       BudgetService
	Anomalies     AnomalyService
	Notifications NotificationService
	Breakglass    BreakglassService // nil disables break-glass sign-in
	// Phase 4: optimization findings, owner workflow and actions.
	Optimization OptimizationService
	// Phase 5: the AI assistant; nil or disabled hides it.
	Assistant AssistantService
	// Phase 6: chargeback and period close, reports, tickets.
	Chargeback ChargebackService
	Reports    ReportService
	Tickets    TicketService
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
	p := phase3Handlers{logger: d.Logger, budgets: d.Budgets, anomalies: d.Anomalies, channels: d.Notifications,
		breakglass: d.Breakglass, auth: d.Login}
	o := optimizationHandlers{logger: d.Logger, svc: d.Optimization}
	ai := assistantHandlers{logger: d.Logger, svc: d.Assistant}
	p6 := phase6Handlers{logger: d.Logger, chargeback: d.Chargeback, reports: d.Reports, tickets: d.Tickets}
	routes := []Route{
		{Method: http.MethodGet, Path: "/healthz", Permission: PermissionPublic, Handler: healthz},
		{Method: http.MethodGet, Path: "/readyz", Permission: PermissionPublic, Handler: readyz(d.Logger, d.DB)},
		{Method: http.MethodGet, Path: "/api/v1/version", Permission: PermissionPublic, Handler: version(d.Build)},
		{Method: http.MethodGet, Path: "/api/v1/me", Permission: PermissionAuthenticated, Handler: me},
		{Method: http.MethodGet, Path: "/api/v1/cost/catalog", Permission: PermissionCostRead, Handler: catalog},
		{Method: http.MethodGet, Path: "/api/v1/cost/overview", Permission: PermissionCostRead, Handler: c.overview},
		{Method: http.MethodPost, Path: "/api/v1/cost/query", Permission: PermissionCostRead, Handler: c.query},
		{Method: http.MethodGet, Path: "/api/v1/cost/dimensions/{dimension}/values", Permission: PermissionCostRead, Handler: c.dimensionValues},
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
		{Method: http.MethodPost, Path: "/api/v1/auth/breakglass", Permission: PermissionPublic, Handler: p.breakglassLogin},
		{Method: http.MethodGet, Path: "/api/v1/budgets/template", Permission: PermissionBudgetsRead, Handler: p.budgetTemplate},
		{Method: http.MethodGet, Path: "/api/v1/budgets/versions", Permission: PermissionBudgetsRead, Handler: p.listBudgetVersions},
		{Method: http.MethodPost, Path: "/api/v1/budgets/versions", Permission: PermissionBudgetsImport, Handler: p.importBudget},
		{Method: http.MethodGet, Path: "/api/v1/budgets/versions/{version_id}", Permission: PermissionBudgetsRead, Handler: p.getBudgetVersion},
		{Method: http.MethodPost, Path: "/api/v1/budgets/versions/{version_id}/submit", Permission: PermissionBudgetsImport, Handler: p.submitBudget},
		{Method: http.MethodGet, Path: "/api/v1/budgets/status", Permission: PermissionBudgetsRead, Handler: p.budgetStatus},
		{Method: http.MethodGet, Path: "/api/v1/anomalies", Permission: PermissionAnomaliesRead, Handler: p.listAnomalies},
		{Method: http.MethodPost, Path: "/api/v1/anomalies/{anomaly_id}/status", Permission: PermissionAnomaliesManage, Handler: p.setAnomalyStatus},
		{Method: http.MethodGet, Path: "/api/v1/anomalies/rules", Permission: PermissionAnomaliesRead, Handler: p.anomalyRules},
		{Method: http.MethodPut, Path: "/api/v1/anomalies/rules", Permission: PermissionAnomaliesManage, Handler: p.setAnomalyRules},
		{Method: http.MethodGet, Path: "/api/v1/admin/notification-channels", Permission: PermissionNotificationsManage, Handler: p.listChannels},
		{Method: http.MethodPost, Path: "/api/v1/admin/notification-channels", Permission: PermissionNotificationsManage, Handler: p.createChannel},
		{Method: http.MethodPatch, Path: "/api/v1/admin/notification-channels/{channel_id}", Permission: PermissionNotificationsManage, Handler: p.updateChannel},
		{Method: http.MethodDelete, Path: "/api/v1/admin/notification-channels/{channel_id}", Permission: PermissionNotificationsManage, Handler: p.deleteChannel},
		{Method: http.MethodPost, Path: "/api/v1/admin/notification-channels/{channel_id}/test", Permission: PermissionNotificationsManage, Handler: p.testChannel},
		{Method: http.MethodGet, Path: "/api/v1/admin/notification-deliveries", Permission: PermissionNotificationsManage, Handler: p.listDeliveries},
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
		{Method: http.MethodGet, Path: "/api/v1/assistant/status", Permission: PermissionAssistantUse, Handler: ai.status},
		{Method: http.MethodPost, Path: "/api/v1/assistant/questions", Permission: PermissionAssistantUse, Handler: ai.ask},
		{Method: http.MethodGet, Path: "/api/v1/assistant/conversations", Permission: PermissionAssistantUse, Handler: ai.conversations},
		{Method: http.MethodGet, Path: "/api/v1/assistant/conversations/{conversation_id}", Permission: PermissionAssistantUse, Handler: ai.conversation},
		{Method: http.MethodGet, Path: "/api/v1/admin/assistant/usage", Permission: PermissionAssistantUsage, Handler: ai.usage},
	}
	return append(routes, phase6Routes(p6)...)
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
