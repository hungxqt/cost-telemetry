package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// User is a tenant user as shown to administrators.
type User struct {
	ID          string     `json:"user_id"`
	Email       string     `json:"email"`
	DisplayName string     `json:"display_name"`
	Status      string     `json:"status"`
	Roles       []string   `json:"roles"`
	Linked      bool       `json:"linked"` // has signed in with the identity provider
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
}

// ListUsers returns the tenant's users with their roles.
func (s *Service) ListUsers(ctx context.Context, tenant tenancy.ID) ([]User, error) {
	out := []User{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListUsers(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, User{ID: r.UserID, Email: r.Email, DisplayName: r.DisplayName, Status: r.Status,
				Roles: r.Roles, Linked: r.Subject != nil, LastLoginAt: r.LastLoginAt})
		}
		return nil
	})
	return out, err
}

// RoleChange is the payload of a role_change approval request.
type RoleChange struct {
	UserID string   `json:"user_id"`
	Grant  []string `json:"grant"`
	Revoke []string `json:"revoke"`
}

// ChangeResult reports what was applied at once and what awaits approval.
type ChangeResult struct {
	Applied  RoleChange `json:"applied"`
	Approval *Approval  `json:"approval,omitempty"`
}

// CreateUser provisions a user who can then sign in with the identity
// provider, and requests the given roles (privileged roles need approval).
func (s *Service) CreateUser(ctx context.Context, tenant tenancy.ID, actor Actor, email, name string, roles []string) (User, ChangeResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !emailPattern.MatchString(email) || len(name) > 200 {
		return User{}, ChangeResult{}, fmt.Errorf("%w: e-mail or name", ErrInvalid)
	}
	var (
		user User
		res  ChangeResult
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.CreateUser(ctx, dbgen.CreateUserParams{Email: email, DisplayName: name})
		if err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				return fmt.Errorf("%w: a user with this e-mail exists", ErrInvalid)
			}
			return err
		}
		if err := audit.Record(ctx, q, actor.event("users.created", "user", row.UserID, map[string]any{"email": email})); err != nil {
			return err
		}
		if res, err = s.changeRoles(ctx, q, actor, row.UserID, roles, nil); err != nil {
			return err
		}
		user = User{ID: row.UserID, Email: row.Email, DisplayName: row.DisplayName, Status: row.Status, Roles: res.Applied.Grant}
		return nil
	})
	return user, res, err
}

// ChangeRoles grants and revokes roles. Non-privileged changes apply at once;
// privileged ones (tenant_admin, approver) become an approval request that
// another administrator must approve.
func (s *Service) ChangeRoles(ctx context.Context, tenant tenancy.ID, actor Actor, userID string, grant, revoke []string) (ChangeResult, error) {
	var res ChangeResult
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetUser(ctx, userID); err != nil {
			if db.IsNotFound(err) {
				return ErrNotFound
			}
			return err
		}
		var err error
		res, err = s.changeRoles(ctx, q, actor, userID, grant, revoke)
		return err
	})
	return res, err
}

func (s *Service) changeRoles(ctx context.Context, q *dbgen.Queries, actor Actor, userID string, grant, revoke []string) (ChangeResult, error) {
	res := ChangeResult{Applied: RoleChange{UserID: userID, Grant: []string{}, Revoke: []string{}}}
	pending := RoleChange{UserID: userID, Grant: []string{}, Revoke: []string{}}
	for _, list := range [][]string{grant, revoke} {
		for _, r := range list {
			if _, err := rbac.ParseRole(r); err != nil {
				return res, fmt.Errorf("%w: %w", ErrInvalid, err)
			}
		}
	}
	if userID == actor.UserID && (len(grant) > 0 || len(revoke) > 0) {
		return res, ErrSelf
	}
	for _, r := range grant {
		if rbac.Privileged(rbac.Role(r)) {
			pending.Grant = append(pending.Grant, r)
		} else {
			res.Applied.Grant = append(res.Applied.Grant, r)
		}
	}
	for _, r := range revoke {
		if rbac.Privileged(rbac.Role(r)) {
			pending.Revoke = append(pending.Revoke, r)
		} else {
			res.Applied.Revoke = append(res.Applied.Revoke, r)
		}
	}
	if err := applyRoles(ctx, q, actor, res.Applied); err != nil {
		return res, err
	}
	if len(pending.Grant) > 0 || len(pending.Revoke) > 0 {
		a, err := s.requestApproval(ctx, q, actor, pending)
		if err != nil {
			return res, err
		}
		res.Approval = &a
	}
	return res, nil
}

func applyRoles(ctx context.Context, q *dbgen.Queries, actor Actor, c RoleChange) error {
	for _, r := range c.Grant {
		if err := q.GrantRole(ctx, dbgen.GrantRoleParams{UserID: c.UserID, Role: r}); err != nil {
			return err
		}
		if err := audit.Record(ctx, q, actor.event("users.role_granted", "user", c.UserID, map[string]any{"role": r})); err != nil {
			return err
		}
	}
	for _, r := range c.Revoke {
		n, err := q.RevokeRole(ctx, dbgen.RevokeRoleParams{UserID: c.UserID, Role: r})
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if r == string(rbac.TenantAdmin) {
			if err := ensureAdminLeft(ctx, q); err != nil {
				return err
			}
		}
		if err := audit.Record(ctx, q, actor.event("users.role_revoked", "user", c.UserID, map[string]any{"role": r})); err != nil {
			return err
		}
	}
	if len(c.Revoke) > 0 {
		// Permissions are read per request, but revoke sessions so that the
		// change takes effect even for cached clients.
		if _, err := q.RevokeUserSessions(ctx, c.UserID); err != nil {
			return err
		}
	}
	return nil
}

func ensureAdminLeft(ctx context.Context, q *dbgen.Queries) error {
	n, err := q.CountUsersWithRole(ctx, string(rbac.TenantAdmin))
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLastAdmin
	}
	return nil
}

// SetLocked locks or unlocks a user. Locking ends the user's sessions.
func (s *Service) SetLocked(ctx context.Context, tenant tenancy.ID, actor Actor, userID string, locked bool) error {
	if userID == actor.UserID {
		return ErrSelf
	}
	status, action := "active", "users.unlocked"
	if locked {
		status, action = "locked", "users.locked"
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.SetUserStatus(ctx, dbgen.SetUserStatusParams{UserID: userID, Status: status})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if locked {
			if err := ensureAdminLeft(ctx, q); err != nil {
				return err
			}
			if _, err := q.RevokeUserSessions(ctx, userID); err != nil {
				return err
			}
		}
		return audit.Record(ctx, q, actor.event(action, "user", userID, nil))
	})
}

// BootstrapAdmin creates (or finds) a user and makes it tenant_admin without
// approval. It is an operator command for a new tenant, audited as such.
func BootstrapAdmin(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, operator, email, name string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !emailPattern.MatchString(email) {
		return "", fmt.Errorf("%w: e-mail", ErrInvalid)
	}
	var id string
	err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		u, err := q.GetUserByEmail(ctx, email)
		if db.IsNotFound(err) {
			u, err = q.CreateUser(ctx, dbgen.CreateUserParams{Email: email, DisplayName: name})
		}
		if err != nil {
			return err
		}
		id = u.UserID
		if err := q.GrantRole(ctx, dbgen.GrantRoleParams{UserID: u.UserID, Role: string(rbac.TenantAdmin)}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorOperator, ActorID: operator, Action: "users.admin_bootstrapped",
			TargetType: "user", TargetID: u.UserID, Details: map[string]any{"email": email}})
	})
	return id, err
}

// ---- approvals -----------------------------------------------------------------

// Approval is a maker-checker request.
type Approval struct {
	ID          string          `json:"request_id"`
	Kind        string          `json:"kind"`
	Summary     string          `json:"summary"`
	Payload     json.RawMessage `json:"payload"`
	Status      string          `json:"status"`
	RequestedBy string          `json:"requested_by"`
	RequestedAt time.Time       `json:"requested_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedBy   *string         `json:"decided_by,omitempty"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	Reason      *string         `json:"reason,omitempty"`
}

func toApproval(r dbgen.CtApprovalRequest) Approval {
	return Approval{ID: r.RequestID, Kind: r.Kind, Summary: r.Summary, Payload: r.Payload, Status: r.Status,
		RequestedBy: r.RequestedBy, RequestedAt: r.RequestedAt, ExpiresAt: r.ExpiresAt, DecidedBy: r.DecidedBy,
		DecidedAt: r.DecidedAt, Reason: r.DecisionReason}
}

func (s *Service) requestApproval(ctx context.Context, q *dbgen.Queries, actor Actor, c RoleChange) (Approval, error) {
	var parts []string
	if len(c.Grant) > 0 {
		parts = append(parts, "grant "+strings.Join(c.Grant, ", "))
	}
	if len(c.Revoke) > 0 {
		parts = append(parts, "revoke "+strings.Join(c.Revoke, ", "))
	}
	return s.RequestApproval(ctx, q, actor, KindRoleChange, strings.Join(parts, "; ")+" for user "+c.UserID, c)
}

// RequestApproval opens a maker-checker request of kind in the transaction
// of q, audits it and emits an approval.requested event. actor is the maker.
func (s *Service) RequestApproval(ctx context.Context, q *dbgen.Queries, actor Actor, kind, summary string, payload any) (Approval, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Approval{}, err
	}
	if len(summary) > 500 {
		summary = summary[:500]
	}
	row, err := q.CreateApprovalRequest(ctx, dbgen.CreateApprovalRequestParams{
		Kind: kind, Payload: raw, Summary: summary, RequestedBy: actor.UserID, ExpiresAt: time.Now().Add(s.approvalTTL()),
	})
	if err != nil {
		return Approval{}, err
	}
	if err := audit.Record(ctx, q, actor.event("approvals.requested", "approval", row.RequestID,
		map[string]any{"kind": row.Kind, "payload": json.RawMessage(raw)})); err != nil {
		return Approval{}, err
	}
	if _, err := events.Emit(ctx, q, events.Event{Type: events.ApprovalRequested, SubjectType: "approval", SubjectID: row.RequestID,
		Payload: map[string]any{"request_id": row.RequestID, "kind": row.Kind, "summary": row.Summary, "expires_at": row.ExpiresAt}}); err != nil {
		return Approval{}, err
	}
	return toApproval(row), nil
}

// ListApprovals lists requests with the given statuses, newest first.
func (s *Service) ListApprovals(ctx context.Context, tenant tenancy.ID, statuses []string) ([]Approval, error) {
	out := []Approval{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.ExpireApprovalRequests(ctx); err != nil {
			return err
		}
		rows, err := q.ListApprovalRequests(ctx, dbgen.ListApprovalRequestsParams{Statuses: statuses, MaxRows: 200})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, toApproval(r))
		}
		return nil
	})
	return out, err
}

// Decide approves or rejects a pending request. The decider must not be the
// maker (also a database constraint) and, for role changes, must be allowed
// to manage users. Approving applies the change in the same transaction.
func (s *Service) Decide(ctx context.Context, tenant tenancy.ID, actor Actor, perms map[rbac.Permission]bool,
	requestID string, approve bool, reason string) (Approval, error) {
	if len(reason) > 1000 {
		return Approval{}, fmt.Errorf("%w: reason is too long", ErrInvalid)
	}
	var out Approval
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		row, err := q.GetApprovalRequestForUpdate(ctx, requestID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Status != "pending" || !row.ExpiresAt.After(time.Now()) {
			return ErrNotPending
		}
		if row.RequestedBy == actor.UserID {
			return ErrSelfApproval
		}
		kind, ok := s.kind(row.Kind)
		if !ok {
			return fmt.Errorf("identity: no handler for approval kind %q", row.Kind)
		}
		if !perms[kind.Permission] {
			return ErrForbidden
		}
		status := "rejected"
		if approve {
			status = "approved"
		}
		if err := kind.Apply(ctx, q, actor, toApproval(row), approve); err != nil {
			return err
		}
		var r *string
		if reason != "" {
			r = &reason
		}
		n, err := q.DecideApprovalRequest(ctx, dbgen.DecideApprovalRequestParams{
			Status: status, DecidedBy: &actor.UserID, Reason: r, RequestID: requestID,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotPending
		}
		if err := audit.Record(ctx, q, actor.event("approvals."+status, "approval", requestID,
			map[string]any{"kind": row.Kind, "reason": reason})); err != nil {
			return err
		}
		if _, err := events.Emit(ctx, q, events.Event{Type: events.ApprovalDecided, SubjectType: "approval", SubjectID: requestID,
			Payload: map[string]any{"request_id": requestID, "kind": row.Kind, "summary": row.Summary, "status": status}}); err != nil {
			return err
		}
		row.Status, row.DecidedBy, row.DecisionReason = status, &actor.UserID, r
		now := time.Now()
		row.DecidedAt = &now
		out = toApproval(row)
		return nil
	})
	return out, err
}

// Approval kinds.
const (
	KindRoleChange    = "role_change"
	KindBudgetVersion = "budget_version"
	// KindOptimizationAction is an action on a finding (internal/optimize).
	KindOptimizationAction = "optimization_action"
	// KindPeriodVersion closes or restates a chargeback period (internal/chargeback).
	KindPeriodVersion = "period_version"
)

// ApprovalKind decides requests of one kind.
type ApprovalKind struct {
	// Permission the checker needs in addition to approvals:decide.
	Permission rbac.Permission
	// Apply runs in the decision's transaction, before the request is marked
	// decided. approved is false for a rejection. It may refuse the decision,
	// for example with ErrSelfApproval.
	Apply func(ctx context.Context, q *dbgen.Queries, actor Actor, req Approval, approved bool) error
}

// RegisterKind adds the handler of an approval kind.
func (s *Service) RegisterKind(name string, k ApprovalKind) {
	if s.kinds == nil {
		s.kinds = map[string]ApprovalKind{}
	}
	s.kinds[name] = k
}

func (s *Service) kind(name string) (ApprovalKind, bool) {
	if name == KindRoleChange {
		return ApprovalKind{Permission: rbac.UsersManage, Apply: applyRoleChange}, true
	}
	k, ok := s.kinds[name]
	return k, ok
}

func applyRoleChange(ctx context.Context, q *dbgen.Queries, actor Actor, req Approval, approved bool) error {
	var change RoleChange
	if err := json.Unmarshal(req.Payload, &change); err != nil {
		return err
	}
	if change.UserID == actor.UserID {
		return ErrSelf
	}
	if !approved {
		return nil
	}
	return applyRoles(ctx, q, actor, change)
}

// ValidStatus reports whether s is an approval status.
func ValidStatus(s string) bool {
	return slices.Contains([]string{"pending", "approved", "rejected", "expired"}, s)
}

// ConfigureSSO sets a tenant's OIDC provider. It is an operator command: a
// wrong provider could let outsiders in, so it is not exposed in the API.
func ConfigureSSO(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, operator string, sso SSO) (string, error) {
	u, err := url.Parse(sso.Issuer)
	local := u != nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
	if err != nil || u.Host == "" || (u.Scheme != "https" && !local) {
		return "", fmt.Errorf("%w: the issuer must be an https URL (http only for localhost)", ErrInvalid)
	}
	if sso.ClientID == "" {
		return "", fmt.Errorf("%w: client ID is required", ErrInvalid)
	}
	mapping, err := json.Marshal(sso.RoleMapping)
	if err != nil {
		return "", err
	}
	var secretRef, rolesClaim *string
	if sso.ClientSecretRef != "" {
		secretRef = &sso.ClientSecretRef
	}
	if sso.RolesClaim != "" {
		rolesClaim = &sso.RolesClaim
	}
	if sso.AllowedEmailDomains == nil {
		sso.AllowedEmailDomains = []string{}
	}
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertTenantSSO(ctx, dbgen.UpsertTenantSSOParams{
			Issuer: sso.Issuer, ClientID: sso.ClientID, ClientSecretRef: secretRef,
			AllowedEmailDomains: sso.AllowedEmailDomains, RolesClaim: rolesClaim, RoleMapping: mapping,
		}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorOperator, ActorID: operator, Action: "sso.configured",
			TargetType: "tenant", TargetID: tenant.String(), Details: map[string]any{
				"issuer": sso.Issuer, "client_id": sso.ClientID, "domains": sso.AllowedEmailDomains,
				"roles_claim": sso.RolesClaim, "role_mapping": sso.RoleMapping, "secret_ref_set": sso.ClientSecretRef != ""}})
	})
	return sso.Issuer, err
}
