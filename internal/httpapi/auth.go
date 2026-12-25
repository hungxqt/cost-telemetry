package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sort"

	"github.com/hungxqt/cost-telemetry/internal/platform/logging"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Permissions of phase 1. Roles that bundle them arrive with SSO (phase 2).
const (
	// PermissionAuthenticated allows any signed-in principal.
	PermissionAuthenticated Permission = "authenticated"
	PermissionCostRead      Permission = "cost:read"
	PermissionIngestRead    Permission = "ingest:read"
	PermissionIngestRun     Permission = "ingest:run"
)

// AllPermissions lists every permission except public.
var AllPermissions = []Permission{PermissionAuthenticated, PermissionCostRead, PermissionIngestRead, PermissionIngestRun}

// Principal is the authenticated caller. Its tenant comes from the session,
// never from request input.
type Principal struct {
	Subject     string
	Tenant      tenancy.ID
	Permissions map[Permission]bool
}

// Can reports whether the principal holds p.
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
	for _, p := range AllPermissions {
		perms[p] = true
	}
	return &Principal{Subject: "local-developer", Tenant: a.Tenant, Permissions: perms}, nil
}

type principalKey struct{}

// PrincipalFrom returns the principal of an authorized request.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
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
		if !p.Can(perm) {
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
	writeJSON(w, http.StatusOK, meResponse{Subject: p.Subject, TenantID: p.Tenant.String(), Permissions: perms})
}
