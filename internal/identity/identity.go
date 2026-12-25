// Package identity manages the users of a tenant: sessions, roles, locking,
// linking identity-provider logins, and maker-checker approval of privileged
// role changes (F17, ADR-0008). Every change is audited in the same
// transaction.
package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to callers; the API maps them to problem codes.
var (
	ErrNoSession       = errors.New("identity: no valid session")
	ErrNotFound        = errors.New("identity: not found")
	ErrInvalid         = errors.New("identity: invalid request")
	ErrSelfApproval    = errors.New("identity: a request cannot be decided by the person who made it")
	ErrNotPending      = errors.New("identity: the request is no longer pending")
	ErrLastAdmin       = errors.New("identity: the tenant must keep at least one active tenant_admin")
	ErrSelf            = errors.New("identity: you cannot change your own access this way")
	ErrForbidden       = errors.New("identity: not allowed")
	ErrNotProvisioned  = errors.New("identity: the user is not provisioned in this tenant")
	ErrLocked          = errors.New("identity: the user is locked")
	ErrDomainForbidden = errors.New("identity: the e-mail domain is not allowed for this tenant")
)

// Service is the identity service of a cell.
type Service struct {
	Pool        *pgxpool.Pool
	IdleTimeout time.Duration // default 30 minutes
	MaxAge      time.Duration // absolute session lifetime; default 12 hours
	// ApprovalTTL is how long a maker-checker request stays open; default 7 days.
	ApprovalTTL time.Duration

	kinds map[string]ApprovalKind
}

func (s *Service) idle() time.Duration { return defaultDuration(s.IdleTimeout, 30*time.Minute) }
func (s *Service) maxAge() time.Duration {
	return defaultDuration(s.MaxAge, 12*time.Hour)
}
func (s *Service) approvalTTL() time.Duration { return defaultDuration(s.ApprovalTTL, 7*24*time.Hour) }

func defaultDuration(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// Actor identifies who performs an action, for audit.
type Actor struct {
	UserID    string
	RequestID string
}

func (a Actor) event(action, targetType, targetID string, details map[string]any) audit.Event {
	return audit.Event{ActorType: audit.ActorUser, ActorID: a.UserID, Action: action, TargetType: targetType,
		TargetID: targetID, RequestID: a.RequestID, Details: details}
}

// ---- sessions ------------------------------------------------------------------

// Session is an authenticated session.
type Session struct {
	Tenant      tenancy.ID
	UserID      string
	Email       string
	DisplayName string
	Roles       []rbac.Role
	ExpiresAt   time.Time
}

func newToken() (string, []byte) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token := base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(token))
	return token, sum[:]
}

// CreateSession starts a session for userID and returns the cookie value
// "<tenant>.<token>". Only the token's SHA-256 is stored.
func (s *Service) CreateSession(ctx context.Context, tenant tenancy.ID, userID, userAgent string) (string, time.Time, error) {
	token, hash := newToken()
	expires := time.Now().Add(s.maxAge())
	if len(userAgent) > 256 {
		userAgent = userAgent[:256]
	}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		return q.CreateSession(ctx, dbgen.CreateSessionParams{
			TokenHash: hash, UserID: userID, IdleSeconds: int32(s.idle() / time.Second), //nolint:gosec // bounded by config
			ExpiresAt: expires, UserAgent: userAgent,
		})
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return tenant.String() + "." + token, expires, nil
}

func parseCookie(value string) (tenancy.ID, []byte, error) {
	t, token, ok := strings.Cut(value, ".")
	if !ok || len(token) != 43 {
		return "", nil, ErrNoSession
	}
	tenant, err := tenancy.ParseID(t)
	if err != nil {
		return "", nil, ErrNoSession
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		return "", nil, ErrNoSession
	}
	sum := sha256.Sum256([]byte(token))
	return tenant, sum[:], nil
}

// Lookup returns the session of a cookie value, enforcing the idle and the
// absolute timeouts and the user's status.
func (s *Service) Lookup(ctx context.Context, cookie string) (*Session, error) {
	tenant, hash, err := parseCookie(cookie)
	if err != nil {
		return nil, err
	}
	var sess *Session
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetActiveSession(ctx, hash)
		if db.IsNotFound(err) {
			return ErrNoSession
		}
		if err != nil {
			return err
		}
		if row.UserStatus != "active" {
			return ErrNoSession
		}
		roles, err := q.ListUserRoles(ctx, row.UserID)
		if err != nil {
			return err
		}
		if err := q.TouchSession(ctx, hash); err != nil {
			return err
		}
		sess = &Session{Tenant: tenant, UserID: row.UserID, Email: row.Email, DisplayName: row.DisplayName,
			Roles: toRoles(roles), ExpiresAt: row.ExpiresAt}
		return nil
	})
	return sess, err
}

// Logout revokes the session of a cookie value.
func (s *Service) Logout(ctx context.Context, cookie, requestID string) error {
	tenant, hash, err := parseCookie(cookie)
	if err != nil {
		return nil
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetActiveSession(ctx, hash)
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.RevokeSession(ctx, hash); err != nil {
			return err
		}
		return audit.Record(ctx, q, Actor{UserID: row.UserID, RequestID: requestID}.event("auth.logout", "user", row.UserID, nil))
	})
}

func toRoles(s []string) []rbac.Role {
	out := make([]rbac.Role, 0, len(s))
	for _, r := range s {
		out = append(out, rbac.Role(r))
	}
	return out
}

// ---- login -------------------------------------------------------------------

// SSO is the single sign-on configuration of a tenant.
type SSO struct {
	Issuer              string
	ClientID            string
	ClientSecretRef     string
	AllowedEmailDomains []string
	// RolesClaim, when set, makes the identity provider the source of roles:
	// RoleMapping maps claim values to roles, and unknown users are created
	// at first login. Group membership at the IdP then replaces this
	// application's maker-checker for those roles.
	RolesClaim  string
	RoleMapping map[string]string
}

// LoadSSO returns the tenant's SSO configuration.
func (s *Service) LoadSSO(ctx context.Context, tenant tenancy.ID) (SSO, error) {
	var out SSO
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetTenantSSO(ctx)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = SSO{Issuer: row.Issuer, ClientID: row.ClientID, AllowedEmailDomains: row.AllowedEmailDomains, RoleMapping: map[string]string{}}
		if row.ClientSecretRef != nil {
			out.ClientSecretRef = *row.ClientSecretRef
		}
		if row.RolesClaim != nil {
			out.RolesClaim = *row.RolesClaim
		}
		return json.Unmarshal(row.RoleMapping, &out.RoleMapping)
	})
	return out, err
}

// Identity is what the identity provider asserted about a user.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified *bool
	Name          string
	ClaimValues   []string // values of SSO.RolesClaim, when configured
}

// Login resolves a verified identity to a user and returns the user ID.
// Users are matched by (issuer, subject), or by e-mail for users that an
// administrator created before their first login.
func (s *Service) Login(ctx context.Context, tenant tenancy.ID, sso SSO, id Identity, requestID string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(id.Email))
	var userID string
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		user, err := q.GetUserByIdentity(ctx, dbgen.GetUserByIdentityParams{Issuer: &id.Issuer, Subject: &id.Subject})
		switch {
		case err == nil:
		case !db.IsNotFound(err):
			return err
		default:
			if email == "" || (id.EmailVerified != nil && !*id.EmailVerified) {
				return ErrNotProvisioned
			}
			if !domainAllowed(email, sso.AllowedEmailDomains) {
				return ErrDomainForbidden
			}
			user, err = q.GetUserByEmail(ctx, email)
			switch {
			case err == nil:
				if user.Subject != nil {
					// The e-mail belongs to another identity at the provider.
					return ErrNotProvisioned
				}
				if user, err = q.LinkUserIdentity(ctx, dbgen.LinkUserIdentityParams{Issuer: &id.Issuer, Subject: &id.Subject, UserID: user.UserID}); err != nil {
					return err
				}
			case db.IsNotFound(err) && sso.RolesClaim != "":
				if user, err = q.CreateUser(ctx, dbgen.CreateUserParams{Email: email, DisplayName: truncate(id.Name, 200)}); err != nil {
					return err
				}
				if user, err = q.LinkUserIdentity(ctx, dbgen.LinkUserIdentityParams{Issuer: &id.Issuer, Subject: &id.Subject, UserID: user.UserID}); err != nil {
					return err
				}
				if err := audit.Record(ctx, q, audit.Event{ActorType: audit.ActorSystem, ActorID: "sso", Action: "users.created",
					TargetType: "user", TargetID: user.UserID, RequestID: requestID,
					Details: map[string]any{"email": email, "source": "identity_provider"}}); err != nil {
					return err
				}
			case db.IsNotFound(err):
				return ErrNotProvisioned
			default:
				return err
			}
		}
		if user.Status != "active" {
			return ErrLocked
		}
		if sso.RolesClaim != "" {
			if err := syncClaimRoles(ctx, q, user.UserID, sso, id.ClaimValues, requestID); err != nil {
				return err
			}
		}
		if err := q.TouchUserLogin(ctx, dbgen.TouchUserLoginParams{UserID: user.UserID, DisplayName: truncate(id.Name, 200)}); err != nil {
			return err
		}
		userID = user.UserID
		return audit.Record(ctx, q, Actor{UserID: user.UserID, RequestID: requestID}.event("auth.login", "user", user.UserID,
			map[string]any{"issuer": id.Issuer}))
	})
	return userID, err
}

func syncClaimRoles(ctx context.Context, q *dbgen.Queries, userID string, sso SSO, values []string, requestID string) error {
	want := map[string]bool{}
	for _, v := range values {
		if r, ok := sso.RoleMapping[v]; ok {
			if _, err := rbac.ParseRole(r); err == nil {
				want[r] = true
			}
		}
	}
	roles := make([]string, 0, len(want))
	for r := range want {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	before, err := q.ListUserRoles(ctx, userID)
	if err != nil {
		return err
	}
	if err := q.ReplaceRolesFromClaim(ctx, dbgen.ReplaceRolesFromClaimParams{UserID: userID, Roles: roles}); err != nil {
		return err
	}
	for _, r := range roles {
		if err := q.GrantRole(ctx, dbgen.GrantRoleParams{UserID: userID, Role: r}); err != nil {
			return err
		}
	}
	if strings.Join(before, ",") != strings.Join(roles, ",") {
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorSystem, ActorID: "sso", Action: "users.roles_synced",
			TargetType: "user", TargetID: userID, RequestID: requestID,
			Details: map[string]any{"before": before, "after": roles, "claim": sso.RolesClaim}})
	}
	return nil
}

// RecordLoginFailure audits a failed or denied login attempt.
func (s *Service) RecordLoginFailure(ctx context.Context, tenant tenancy.ID, reason, outcome, requestID string) error {
	return audit.RecordAlone(ctx, s.Pool, tenant, audit.Event{ActorType: audit.ActorSystem, ActorID: "sso",
		Action: "auth.login", Outcome: outcome, RequestID: requestID, Details: map[string]any{"reason": reason}})
}

func domainAllowed(email string, domains []string) bool {
	if len(domains) == 0 {
		return true
	}
	_, domain, _ := strings.Cut(email, "@")
	for _, d := range domains {
		if strings.EqualFold(domain, strings.TrimPrefix(d, "@")) {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var emailPattern = regexp.MustCompile(`^[^@\s]{1,64}@[A-Za-z0-9.-]{1,255}\.[A-Za-z]{2,}$`)

// ---- login requests ------------------------------------------------------------

// LoginRequest is a pending OIDC authorization request.
type LoginRequest struct {
	Nonce        string
	CodeVerifier string
	ReturnTo     string
}

func stateHash(state string) []byte {
	sum := sha256.Sum256([]byte(state))
	return sum[:]
}

// SaveLoginRequest stores the nonce and PKCE verifier of a login for ten
// minutes, keyed by the hash of its state.
func (s *Service) SaveLoginRequest(ctx context.Context, tenant tenancy.ID, state string, r LoginRequest) error {
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.DeleteExpiredLoginRequests(ctx); err != nil {
			return err
		}
		return q.CreateLoginRequest(ctx, dbgen.CreateLoginRequestParams{
			StateHash: stateHash(state), Nonce: r.Nonce, CodeVerifier: r.CodeVerifier, ReturnTo: r.ReturnTo,
			ExpiresAt: time.Now().Add(10 * time.Minute),
		})
	})
}

// TakeLoginRequest returns and deletes the login request of state, so each
// state works once.
func (s *Service) TakeLoginRequest(ctx context.Context, tenant tenancy.ID, state string) (LoginRequest, error) {
	var out LoginRequest
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.TakeLoginRequest(ctx, stateHash(state))
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = LoginRequest{Nonce: row.Nonce, CodeVerifier: row.CodeVerifier, ReturnTo: row.ReturnTo}
		return nil
	})
	return out, err
}

// ValidReturnTo reports whether p is a safe local redirect path.
func ValidReturnTo(p string) bool {
	return p == "/" || (len(p) > 1 && len(p) <= 512 && p[0] == '/' && p[1] != '/' && p[1] != '\\' && !strings.ContainsAny(p, "\r\n"))
}
