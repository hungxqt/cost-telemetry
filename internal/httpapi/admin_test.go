package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/oidcauth"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeIdentity struct {
	sessions  map[string]*identity.Session
	created   []string
	decisions int
	loggedOut bool
}

func (f *fakeIdentity) Lookup(_ context.Context, cookie string) (*identity.Session, error) {
	if s, ok := f.sessions[cookie]; ok {
		return s, nil
	}
	return nil, identity.ErrNoSession
}
func (f *fakeIdentity) CreateSession(_ context.Context, tenant tenancy.ID, userID, _ string) (string, time.Time, error) {
	return tenant.String() + ".new-session", time.Now().Add(time.Hour), nil
}
func (f *fakeIdentity) Logout(context.Context, string, string) error { f.loggedOut = true; return nil }
func (f *fakeIdentity) RecordLoginFailure(context.Context, tenancy.ID, string, string, string) error {
	return nil
}
func (f *fakeIdentity) ListUsers(context.Context, tenancy.ID) ([]identity.User, error) {
	return []identity.User{{ID: "u1", Email: "a@example.com", Roles: []string{"viewer"}}}, nil
}
func (f *fakeIdentity) CreateUser(_ context.Context, _ tenancy.ID, actor identity.Actor, email, _ string, _ []string) (identity.User, identity.ChangeResult, error) {
	f.created = append(f.created, actor.UserID+":"+email)
	return identity.User{ID: "u2", Email: email}, identity.ChangeResult{}, nil
}
func (f *fakeIdentity) ChangeRoles(_ context.Context, _ tenancy.ID, actor identity.Actor, userID string, grant, _ []string) (identity.ChangeResult, error) {
	if userID == actor.UserID {
		return identity.ChangeResult{}, identity.ErrSelf
	}
	res := identity.ChangeResult{}
	for _, g := range grant {
		if rbac.Privileged(rbac.Role(g)) {
			res.Approval = &identity.Approval{ID: "req-1", Status: "pending"}
		}
	}
	return res, nil
}
func (f *fakeIdentity) SetLocked(context.Context, tenancy.ID, identity.Actor, string, bool) error {
	return identity.ErrLastAdmin
}
func (f *fakeIdentity) ListApprovals(context.Context, tenancy.ID, []string) ([]identity.Approval, error) {
	return []identity.Approval{}, nil
}
func (f *fakeIdentity) Decide(context.Context, tenancy.ID, identity.Actor, map[rbac.Permission]bool, string, bool, string) (identity.Approval, error) {
	f.decisions++
	return identity.Approval{}, identity.ErrSelfApproval
}

type fakeAudit struct{}

func (fakeAudit) List(context.Context, tenancy.ID, int64, string, int) ([]audit.Entry, error) {
	return []audit.Entry{}, nil
}
func (fakeAudit) Verify(context.Context, tenancy.ID) (audit.Verification, error) {
	return audit.Verification{Valid: true, Events: 3, LastSeq: 3}, nil
}

type fakeFlow struct{}

func (fakeFlow) Start(_ context.Context, tenant tenancy.ID, _ string) (string, error) {
	return "https://idp.example.com/authorize?state=" + tenant.String() + ".x", nil
}
func (fakeFlow) Callback(_ context.Context, state, _, _ string) (oidcauth.Result, error) {
	if state == "bad" {
		return oidcauth.Result{}, oidcauth.ErrInvalidState
	}
	return oidcauth.Result{Tenant: "tenant-a", UserID: "u1", ReturnTo: "/#/explorer"}, nil
}

func sessionDeps(logs *bytes.Buffer) (Deps, *fakeIdentity) {
	d := testDeps(logs)
	d.MaxBodyBytes = 1 << 16
	fi := &fakeIdentity{sessions: map[string]*identity.Session{
		"admin":  {Tenant: "tenant-a", UserID: "admin-1", Roles: []rbac.Role{rbac.TenantAdmin}},
		"viewer": {Tenant: "tenant-a", UserID: "viewer-1", Roles: []rbac.Role{rbac.Viewer}},
	}}
	d.Identity, d.Audit = fi, fakeAudit{}
	d.Auth = SessionAuthenticator{Sessions: fi}
	d.Login = AuthConfig{Flow: fakeFlow{}, DefaultTenant: "tenant-a", CookieSecure: true}
	d.Cost, d.Ingest = &fakeCost{}, &fakeIngest{}
	return d, fi
}

func withCookie(v string, csrf bool) http.Header {
	h := http.Header{"Cookie": {SessionCookie + "=" + v}}
	if csrf {
		h.Set(csrfHeader, "1")
	}
	return h
}

func TestSessionCookieCSRFAndPermissions(t *testing.T) {
	var logs bytes.Buffer
	d, fi := sessionDeps(&logs)
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"email":"new@example.com","roles":["viewer"]}`
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/users", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no cookie: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/users", "", withCookie("forged", false)); rec.Code != http.StatusUnauthorized {
		t.Errorf("unknown session: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/users", "", withCookie("viewer", false)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer listing users: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/cost/catalog", "", withCookie("viewer", false)); rec.Code != http.StatusOK {
		t.Errorf("viewer reading the catalog: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodPost, "/api/v1/admin/users", body, withCookie("admin", false))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"code":"csrf"`) || len(fi.created) != 0 {
		t.Errorf("POST without the CSRF header: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/users", body, withCookie("admin", true)); rec.Code != http.StatusCreated || fi.created[0] != "admin-1:new@example.com" {
		t.Errorf("create user: %d %s %v", rec.Code, rec.Body, fi.created)
	}
	rec = serve(t, h, http.MethodPost, "/api/v1/admin/users/u9/roles", `{"grant":["tenant_admin"]}`, withCookie("admin", true))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"request_id":"req-1"`) {
		t.Errorf("privileged grant must await approval: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/users/admin-1/roles", `{"grant":["viewer"]}`, withCookie("admin", true)); rec.Code != http.StatusForbidden {
		t.Errorf("changing one's own roles: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/users/u9/lock", "", withCookie("admin", true)); rec.Code != http.StatusConflict {
		t.Errorf("locking the last admin: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/approvals/req-1/decision", `{"approve":true}`, withCookie("admin", true)); rec.Code != http.StatusForbidden || fi.decisions != 1 {
		t.Errorf("self approval: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/audit/verify", "", withCookie("admin", false)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"valid":true`) {
		t.Errorf("verify audit: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/audit?action=users%25", "", withCookie("admin", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("LIKE wildcards in the action prefix: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/auth/logout", "", withCookie("viewer", true)); rec.Code != http.StatusNoContent || !fi.loggedOut ||
		!strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Errorf("logout: %d %v", rec.Code, rec.Header())
	}
}

func TestLocalPrincipalCannotMakeUserChanges(t *testing.T) {
	var logs bytes.Buffer
	d, _ := sessionDeps(&logs)
	d.Auth = LocalAuthenticator{Tenant: "tenant-a"}
	h, _ := NewHandler(d)
	rec := serve(t, h, http.MethodPost, "/api/v1/admin/users", `{"email":"x@example.com"}`, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "user_required") {
		t.Errorf("local principal creating a user: %d %s", rec.Code, rec.Body)
	}
}

func TestLoginRedirects(t *testing.T) {
	var logs bytes.Buffer
	d, _ := sessionDeps(&logs)
	h, _ := NewHandler(d)
	rec := serve(t, h, http.MethodGet, "/api/v1/auth/login?return_to=/x", "", nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://idp.example.com/") {
		t.Errorf("login: %d %v", rec.Code, rec.Header())
	}
	rec = serve(t, h, http.MethodGet, "/api/v1/auth/callback?state=ok&code=c", "", nil)
	cookie := rec.Header().Get("Set-Cookie")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/#/explorer" ||
		!strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "SameSite=Lax") {
		t.Errorf("callback: %d %v", rec.Code, rec.Header())
	}
	rec = serve(t, h, http.MethodGet, "/api/v1/auth/callback?state=bad&code=c", "", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/?login_error=invalid_state" || rec.Header().Get("Set-Cookie") != "" {
		t.Errorf("failed callback: %d %v", rec.Code, rec.Header())
	}
}
