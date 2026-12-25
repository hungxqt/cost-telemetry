package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/oidcauth"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// IdentityService manages users, sessions and approvals; *identity.Service
// implements it.
type IdentityService interface {
	SessionLookup
	CreateSession(ctx context.Context, tenant tenancy.ID, userID, userAgent string) (string, time.Time, error)
	Logout(ctx context.Context, cookie, requestID string) error
	RecordLoginFailure(ctx context.Context, tenant tenancy.ID, reason, outcome, requestID string) error
	ListUsers(ctx context.Context, tenant tenancy.ID) ([]identity.User, error)
	CreateUser(ctx context.Context, tenant tenancy.ID, actor identity.Actor, email, name string, roles []string) (identity.User, identity.ChangeResult, error)
	ChangeRoles(ctx context.Context, tenant tenancy.ID, actor identity.Actor, userID string, grant, revoke []string) (identity.ChangeResult, error)
	SetLocked(ctx context.Context, tenant tenancy.ID, actor identity.Actor, userID string, locked bool) error
	ListApprovals(ctx context.Context, tenant tenancy.ID, statuses []string) ([]identity.Approval, error)
	Decide(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, requestID string, approve bool, reason string) (identity.Approval, error)
}

// LoginFlow is the OIDC login; *oidcauth.Flow implements it.
type LoginFlow interface {
	Start(ctx context.Context, tenant tenancy.ID, returnTo string) (string, error)
	Callback(ctx context.Context, state, code, requestID string) (oidcauth.Result, error)
}

// AuditReader lists and verifies audit events; audit.Reader implements it.
type AuditReader interface {
	List(ctx context.Context, tenant tenancy.ID, afterSeq int64, actionPrefix string, limit int) ([]audit.Entry, error)
	Verify(ctx context.Context, tenant tenancy.ID) (audit.Verification, error)
}

// AuthConfig controls the login routes and the session cookie.
type AuthConfig struct {
	Flow          LoginFlow
	DefaultTenant tenancy.ID // used when /auth/login has no tenant parameter
	CookieSecure  bool
}

type adminHandlers struct {
	logger   *slog.Logger
	identity IdentityService
	audit    AuditReader
	auth     AuthConfig
}

func actorOf(r *http.Request) (identity.Actor, *Principal, bool) {
	p := PrincipalFrom(r.Context())
	return identity.Actor{UserID: p.UserID, RequestID: RequestID(r.Context())}, p, p.UserID != ""
}

func (h adminHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidInput
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, identity.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), "identity: invalid request: "))
	case errors.Is(err, identity.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, identity.ErrSelfApproval):
		writeProblem(w, r, http.StatusForbidden, "self_approval", "A request cannot be decided by the person who made it.")
	case errors.Is(err, identity.ErrSelf):
		writeProblem(w, r, http.StatusForbidden, "self_change", "You cannot change your own access this way.")
	case errors.Is(err, identity.ErrForbidden):
		writeProblem(w, r, http.StatusForbidden, "forbidden", "You do not have permission for this action.")
	case errors.Is(err, identity.ErrLastAdmin):
		writeProblem(w, r, http.StatusConflict, "last_admin", "The tenant must keep at least one active tenant administrator.")
	case errors.Is(err, identity.ErrNotPending):
		writeProblem(w, r, http.StatusConflict, "not_pending", "The request is no longer pending.")
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

func requireUser(w http.ResponseWriter, r *http.Request) (identity.Actor, *Principal, bool) {
	actor, p, ok := actorOf(r)
	if !ok {
		writeProblem(w, r, http.StatusForbidden, "user_required", "This action needs a signed-in user; local development mode has none.")
	}
	return actor, p, ok
}

// ---- login -------------------------------------------------------------------

func (h adminHandlers) login(w http.ResponseWriter, r *http.Request) {
	if h.auth.Flow == nil {
		writeProblem(w, r, http.StatusNotFound, "sso_disabled", "Single sign-on is not enabled.")
		return
	}
	tenant := h.auth.DefaultTenant
	if t := r.URL.Query().Get("tenant"); t != "" {
		id, err := tenancy.ParseID(t)
		if err != nil {
			writeProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant is not a valid tenant ID")
			return
		}
		tenant = id
	}
	if tenant == "" {
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant is required")
		return
	}
	target, err := h.auth.Flow.Start(r.Context(), tenant, r.URL.Query().Get("return_to"))
	if errors.Is(err, oidcauth.ErrNoSSO) {
		writeProblem(w, r, http.StatusNotFound, "sso_not_configured", "Single sign-on is not configured for this tenant.")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "login start failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusBadGateway, "idp_unavailable", "The identity provider is not reachable.")
		return
	}
	// target is the authorization endpoint from the tenant's OIDC discovery
	// document, not request input.
	http.Redirect(w, r, target, http.StatusFound) //nolint:gosec // see above
}

func (h adminHandlers) callback(w http.ResponseWriter, r *http.Request) {
	if h.auth.Flow == nil {
		writeProblem(w, r, http.StatusNotFound, "sso_disabled", "Single sign-on is not enabled.")
		return
	}
	q := r.URL.Query()
	reqID := RequestID(r.Context())
	if e := q.Get("error"); e != "" {
		h.loginFailed(w, r, "", "provider_error", "provider returned "+truncate(e, 64), audit.Failure)
		return
	}
	res, err := h.auth.Flow.Callback(r.Context(), q.Get("state"), q.Get("code"), reqID)
	if err != nil {
		code, outcome := "login_failed", audit.Failure
		switch {
		case errors.Is(err, oidcauth.ErrInvalidState):
			code = "invalid_state"
		case errors.Is(err, identity.ErrNotProvisioned), errors.Is(err, identity.ErrDomainForbidden):
			code, outcome = "not_provisioned", audit.Denied
		case errors.Is(err, identity.ErrLocked):
			code, outcome = "locked", audit.Denied
		}
		h.loginFailed(w, r, res.Tenant, code, err.Error(), outcome)
		return
	}
	cookie, expires, err := h.identity.CreateSession(r.Context(), res.Tenant, res.UserID, r.UserAgent())
	if err != nil {
		h.loginFailed(w, r, res.Tenant, "login_failed", err.Error(), audit.Failure)
		return
	}
	// Secure is false only with CT_ENVIRONMENT=local (config refuses it elsewhere).
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: cookie, Path: "/", Expires: expires, //nolint:gosec // see above
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, res.ReturnTo, http.StatusFound)
}

func (h adminHandlers) loginFailed(w http.ResponseWriter, r *http.Request, tenant tenancy.ID, code, reason, outcome string) {
	h.logger.WarnContext(r.Context(), "login failed", slog.String("code", code), slog.String("reason", reason),
		slog.String("alarm", "login_failure"))
	if tenant != "" {
		if err := h.identity.RecordLoginFailure(r.Context(), tenant, code, outcome, RequestID(r.Context())); err != nil {
			h.logger.ErrorContext(r.Context(), "audit of failed login failed", slog.Any("error", err))
		}
	}
	http.Redirect(w, r, "/?login_error="+url.QueryEscape(code), http.StatusFound)
}

func (h adminHandlers) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil {
		if err := h.identity.Logout(r.Context(), c.Value, RequestID(r.Context())); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, //nolint:gosec // as in callback
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---- users -------------------------------------------------------------------

func (h adminHandlers) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := h.identity.ListUsers(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users, "roles": rbac.Roles()})
}

type createUserRequest struct {
	Email       string   `json:"email"`
	DisplayName string   `json:"display_name"`
	Roles       []string `json:"roles"`
}

func (h adminHandlers) createUser(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req createUserRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	user, res, err := h.identity.CreateUser(r.Context(), tenantOf(r), actor, req.Email, req.DisplayName, req.Roles)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": user, "change": res})
}

type rolesRequest struct {
	Grant  []string `json:"grant"`
	Revoke []string `json:"revoke"`
}

func (h adminHandlers) changeRoles(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req rolesRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.identity.ChangeRoles(r.Context(), tenantOf(r), actor, r.PathValue("user_id"), req.Grant, req.Revoke)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Approval != nil {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (h adminHandlers) setLocked(locked bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _, ok := requireUser(w, r)
		if !ok {
			return
		}
		if err := h.identity.SetLocked(r.Context(), tenantOf(r), actor, r.PathValue("user_id"), locked); err != nil {
			h.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- approvals -------------------------------------------------------------------

func (h adminHandlers) listApprovals(w http.ResponseWriter, r *http.Request) {
	statuses := []string{"pending"}
	if s := r.URL.Query().Get("status"); s != "" {
		statuses = strings.Split(s, ",")
		for _, st := range statuses {
			if !identity.ValidStatus(st) {
				h.fail(w, r, invalidInput{"status must be pending, approved, rejected or expired"})
				return
			}
		}
	}
	list, err := h.identity.ListApprovals(r.Context(), tenantOf(r), statuses)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": list})
}

type decisionRequest struct {
	Approve bool   `json:"approve"`
	Reason  string `json:"reason"`
}

func (h adminHandlers) decide(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req decisionRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	a, err := h.identity.Decide(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("request_id"), req.Approve, req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// ---- audit -------------------------------------------------------------------

func (h adminHandlers) listAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var after int64
	if s := q.Get("after_seq"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			h.fail(w, r, invalidInput{"after_seq must be a non-negative integer"})
			return
		}
		after = n
	}
	limit := 100
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			h.fail(w, r, invalidInput{"limit must be in [1, 1000]"})
			return
		}
		limit = n
	}
	prefix := q.Get("action")
	if len(prefix) > 100 || strings.ContainsAny(prefix, "%_\\") {
		h.fail(w, r, invalidInput{"action must be a plain prefix such as users."})
		return
	}
	events, err := h.audit.List(r.Context(), tenantOf(r), after, prefix, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h adminHandlers) verifyAudit(w http.ResponseWriter, r *http.Request) {
	v, err := h.audit.Verify(r.Context(), tenantOf(r))
	if err != nil && !errors.Is(err, audit.ErrBroken) {
		h.fail(w, r, err)
		return
	}
	if !v.Valid {
		h.logger.ErrorContext(r.Context(), "audit chain is broken", slog.Int64("broken_at", v.BrokenAt), slog.String("alarm", "audit_chain_broken"))
	}
	writeJSON(w, http.StatusOK, v)
}
