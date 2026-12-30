package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/logging"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Permissions are defined by internal/rbac.
const (
	PermissionAuthenticated   = rbac.Authenticated
	PermissionCostRead        = rbac.CostRead
	PermissionIngestRead      = rbac.IngestRead
	PermissionIngestRun       = rbac.IngestRun
	PermissionUsersRead       = rbac.UsersRead
	PermissionUsersManage     = rbac.UsersManage
	PermissionApprovalsRead   = rbac.ApprovalsRead
	PermissionApprovalsDecide = rbac.ApprovalsDecide
	PermissionAuditRead       = rbac.AuditRead

	PermissionBudgetsRead         = rbac.BudgetsRead
	PermissionBudgetsImport       = rbac.BudgetsImport
	PermissionAnomaliesRead       = rbac.AnomaliesRead
	PermissionAnomaliesManage     = rbac.AnomaliesManage
	PermissionNotificationsManage = rbac.NotificationsManage

	PermissionFindingsRead     = rbac.FindingsRead
	PermissionFindingsManage   = rbac.FindingsManage
	PermissionFindingsRespond  = rbac.FindingsRespond
	PermissionActionsPropose   = rbac.ActionsPropose
	PermissionActionsImplement = rbac.ActionsImplement

	PermissionAssistantUse   = rbac.AssistantUse
	PermissionAssistantUsage = rbac.AssistantUsage

	PermissionChargebackRead   = rbac.ChargebackRead
	PermissionChargebackManage = rbac.ChargebackManage
	PermissionReportsRead      = rbac.ReportsRead
	PermissionReportsCreate    = rbac.ReportsCreate
	PermissionReportsSchedule  = rbac.ReportsSchedule
	PermissionTicketsRead      = rbac.TicketsRead
	PermissionTicketsManage    = rbac.TicketsManage
	PermissionTicketsRespond   = rbac.TicketsRespond
	PermissionTicketsConfigure = rbac.TicketsConfigure
	PermissionSourcesRead      = rbac.SourcesRead
	PermissionSourcesManage    = rbac.SourcesManage
	PermissionGovernanceManage = rbac.GovernanceManage
	PermissionFXManage         = rbac.FXManage

	PermissionActionsExecute    = rbac.ActionsExecute
	PermissionRemediationManage = rbac.RemediationManage
	PermissionRemediationStop   = rbac.RemediationStop
)

// SessionCookie is the name of the session cookie.
const SessionCookie = "ct_session"

// csrfHeader must accompany every state-changing request authenticated by
// cookie. Browsers cannot send a custom header cross-site without a CORS
// preflight, which this API never grants.
const csrfHeader = "X-CT-Request"

// Principal is the authenticated caller. Its tenant comes from the session,
// never from request input.
type Principal struct {
	Subject     string // user ID, or a fixed name for the local developer
	UserID      string // empty for the local developer
	Email       string
	DisplayName string
	Tenant      tenancy.ID
	Permissions map[Permission]bool
	viaCookie   bool
}

// Can reports whether the principal holds perm.
func (p *Principal) Can(perm Permission) bool {
	return perm == PermissionAuthenticated || p.Permissions[perm]
}

// Authenticator identifies the caller of a request. It returns nil without an
// error when the request carries no credentials.
type Authenticator interface {
	Authenticate(r *http.Request) (*Principal, error)
}

// LocalAuthenticator grants a fixed principal with every permission. The
// configuration refuses it outside CT_ENVIRONMENT=local.
type LocalAuthenticator struct {
	Tenant tenancy.ID
}

// Authenticate implements Authenticator.
func (a LocalAuthenticator) Authenticate(*http.Request) (*Principal, error) {
	perms := map[Permission]bool{}
	for _, p := range rbac.All() {
		perms[p] = true
	}
	return &Principal{Subject: "local-developer", Tenant: a.Tenant, Permissions: perms}, nil
}

// SessionLookup resolves a session cookie; *identity.Service implements it.
type SessionLookup interface {
	Lookup(ctx context.Context, cookie string) (*identity.Session, error)
}

// SessionAuthenticator authenticates with the session cookie.
type SessionAuthenticator struct {
	Sessions SessionLookup
}

// Authenticate implements Authenticator.
func (a SessionAuthenticator) Authenticate(r *http.Request) (*Principal, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	s, err := a.Sessions.Lookup(r.Context(), c.Value)
	if errors.Is(err, identity.ErrNoSession) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Principal{Subject: s.UserID, UserID: s.UserID, Email: s.Email, DisplayName: s.DisplayName,
		Tenant: s.Tenant, Permissions: rbac.PermissionsOf(s.Roles), viaCookie: true}, nil
}

type principalKey struct{}

// PrincipalFrom returns the principal of an authorized request.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// authorize enforces default deny: a non-public route needs an authenticator,
// an authenticated principal and the route's permission.
func authorize(auth Authenticator, logger *slog.Logger, perm Permission, next http.Handler) http.Handler {
	if perm == PermissionPublic {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth == nil {
			writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		p, err := auth.Authenticate(r)
		if err != nil {
			logger.WarnContext(r.Context(), "authentication failed", slog.Any("error", err))
			writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if p == nil || p.Tenant == "" {
			writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if p.viaCookie && !safeMethod(r.Method) && r.Header.Get(csrfHeader) != "1" {
			writeProblem(w, r, http.StatusForbidden, "csrf", "The request lacks the "+csrfHeader+" header.")
			return
		}
		if !p.Can(perm) {
			logger.WarnContext(r.Context(), "permission denied", slog.String("permission", string(perm)),
				slog.String("subject", p.Subject), slog.String("alarm", "permission_denied"))
			writeProblem(w, r, http.StatusForbidden, "forbidden", "You do not have permission for this action.")
			return
		}
		ctx := context.WithValue(r.Context(), principalKey{}, p)
		ctx = tenancy.WithID(ctx, p.Tenant)
		ctx = logging.WithAttrs(ctx, slog.String("tenant_id", p.Tenant.String()), slog.String("subject", p.Subject))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type meResponse struct {
	Subject     string   `json:"subject"`
	UserID      string   `json:"user_id,omitempty"`
	Email       string   `json:"email,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	TenantID    string   `json:"tenant_id"`
	Permissions []string `json:"permissions"`
}

func me(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	perms := []string{}
	for perm, ok := range p.Permissions {
		if ok {
			perms = append(perms, string(perm))
		}
	}
	sort.Strings(perms)
	writeJSON(w, http.StatusOK, meResponse{Subject: p.Subject, UserID: p.UserID, Email: p.Email,
		DisplayName: p.DisplayName, TenantID: p.Tenant.String(), Permissions: perms})
}
