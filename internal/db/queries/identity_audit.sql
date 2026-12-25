-- Single sign-on ---------------------------------------------------------

-- name: GetTenantSSO :one
SELECT * FROM ct.tenant_sso;

-- name: UpsertTenantSSO :one
INSERT INTO ct.tenant_sso (issuer, client_id, client_secret_ref, allowed_email_domains, roles_claim, role_mapping)
VALUES (sqlc.arg(issuer), sqlc.arg(client_id), sqlc.narg(client_secret_ref), sqlc.arg(allowed_email_domains)::text[],
        sqlc.narg(roles_claim), sqlc.arg(role_mapping))
ON CONFLICT (tenant_id) DO UPDATE
SET issuer = EXCLUDED.issuer, client_id = EXCLUDED.client_id, client_secret_ref = EXCLUDED.client_secret_ref,
    allowed_email_domains = EXCLUDED.allowed_email_domains, roles_claim = EXCLUDED.roles_claim,
    role_mapping = EXCLUDED.role_mapping, updated_at = now()
RETURNING *;

-- name: CreateLoginRequest :exec
INSERT INTO ct.login_requests (state_hash, nonce, code_verifier, return_to, expires_at)
VALUES (sqlc.arg(state_hash), sqlc.arg(nonce), sqlc.arg(code_verifier), sqlc.arg(return_to), sqlc.arg(expires_at));

-- name: TakeLoginRequest :one
-- Deletes and returns an unexpired request, so a state can be used once.
DELETE FROM ct.login_requests
WHERE state_hash = sqlc.arg(state_hash) AND expires_at > now()
RETURNING *;

-- name: DeleteExpiredLoginRequests :execrows
DELETE FROM ct.login_requests WHERE expires_at <= now();

-- Users and roles ------------------------------------------------------------

-- name: CreateUser :one
INSERT INTO ct.users (email, display_name) VALUES (lower(sqlc.arg(email)), sqlc.arg(display_name))
RETURNING *;

-- name: GetUser :one
SELECT * FROM ct.users WHERE user_id = sqlc.arg(user_id);

-- name: GetUserByIdentity :one
SELECT * FROM ct.users WHERE issuer = sqlc.arg(issuer) AND subject = sqlc.arg(subject);

-- name: GetUserByEmail :one
SELECT * FROM ct.users WHERE email = lower(sqlc.arg(email));

-- name: LinkUserIdentity :one
-- Binds a pre-provisioned user to the identity provider's subject at first login.
UPDATE ct.users SET issuer = sqlc.arg(issuer), subject = sqlc.arg(subject), updated_at = now()
WHERE user_id = sqlc.arg(user_id) AND subject IS NULL
RETURNING *;

-- name: TouchUserLogin :exec
UPDATE ct.users SET last_login_at = now(), display_name = CASE WHEN sqlc.arg(display_name) = '' THEN display_name ELSE sqlc.arg(display_name) END
WHERE user_id = sqlc.arg(user_id);

-- name: SetUserStatus :execrows
UPDATE ct.users SET status = sqlc.arg(status), updated_at = now() WHERE user_id = sqlc.arg(user_id);

-- name: ListUsers :many
SELECT u.*, coalesce(array_agg(r.role ORDER BY r.role) FILTER (WHERE r.role IS NOT NULL), '{}')::text[] AS roles
FROM ct.users u LEFT JOIN ct.user_roles r ON r.user_id = u.user_id AND r.tenant_id = u.tenant_id
GROUP BY u.tenant_id, u.user_id
ORDER BY u.email;

-- name: ListUserRoles :many
SELECT role FROM ct.user_roles WHERE user_id = sqlc.arg(user_id) ORDER BY role;

-- name: GrantRole :exec
INSERT INTO ct.user_roles (user_id, role) VALUES (sqlc.arg(user_id), sqlc.arg(role)) ON CONFLICT DO NOTHING;

-- name: RevokeRole :execrows
DELETE FROM ct.user_roles WHERE user_id = sqlc.arg(user_id) AND role = sqlc.arg(role);

-- name: ReplaceRolesFromClaim :exec
DELETE FROM ct.user_roles WHERE user_id = sqlc.arg(user_id) AND NOT (role = ANY (sqlc.arg(roles)::text[]));

-- name: CountUsersWithRole :one
SELECT count(*) FROM ct.user_roles r JOIN ct.users u ON u.user_id = r.user_id AND u.tenant_id = r.tenant_id
WHERE r.role = sqlc.arg(role) AND u.status = 'active';

-- Sessions -------------------------------------------------------------------

-- name: CreateSession :exec
INSERT INTO ct.sessions (token_hash, user_id, idle_seconds, expires_at, user_agent)
VALUES (sqlc.arg(token_hash), sqlc.arg(user_id), sqlc.arg(idle_seconds), sqlc.arg(expires_at), sqlc.arg(user_agent));

-- name: GetActiveSession :one
SELECT s.*, u.email, u.display_name, u.status AS user_status
FROM ct.sessions s JOIN ct.users u ON u.user_id = s.user_id AND u.tenant_id = s.tenant_id
WHERE s.token_hash = sqlc.arg(token_hash)
  AND s.revoked_at IS NULL
  AND s.expires_at > now()
  AND s.last_seen_at + make_interval(secs => s.idle_seconds) > now();

-- name: TouchSession :exec
UPDATE ct.sessions SET last_seen_at = now()
WHERE token_hash = sqlc.arg(token_hash) AND last_seen_at < now() - interval '1 minute';

-- name: RevokeSession :execrows
UPDATE ct.sessions SET revoked_at = now() WHERE token_hash = sqlc.arg(token_hash) AND revoked_at IS NULL;

-- name: RevokeUserSessions :execrows
UPDATE ct.sessions SET revoked_at = now() WHERE user_id = sqlc.arg(user_id) AND revoked_at IS NULL;

-- Approvals (maker-checker) -----------------------------------------------------

-- name: CreateApprovalRequest :one
INSERT INTO ct.approval_requests (kind, payload, summary, requested_by, expires_at)
VALUES (sqlc.arg(kind), sqlc.arg(payload), sqlc.arg(summary), sqlc.arg(requested_by), sqlc.arg(expires_at))
RETURNING *;

-- name: GetApprovalRequestForUpdate :one
SELECT * FROM ct.approval_requests WHERE request_id = sqlc.arg(request_id) FOR UPDATE;

-- name: DecideApprovalRequest :execrows
UPDATE ct.approval_requests
SET status = sqlc.arg(status), decided_by = sqlc.arg(decided_by), decided_at = now(), decision_reason = sqlc.narg(reason)
WHERE request_id = sqlc.arg(request_id) AND status = 'pending' AND expires_at > now();

-- name: ExpireApprovalRequests :execrows
UPDATE ct.approval_requests SET status = 'expired' WHERE status = 'pending' AND expires_at <= now();

-- name: ListApprovalRequests :many
SELECT * FROM ct.approval_requests
WHERE status = ANY (sqlc.arg(statuses)::text[])
ORDER BY requested_at DESC
LIMIT sqlc.arg(max_rows)::int;

-- Audit ------------------------------------------------------------------

-- name: InsertAuditEvent :one
INSERT INTO ct.audit_events (actor_type, actor_id, action, target_type, target_id, outcome, request_id, details)
VALUES (sqlc.arg(actor_type), sqlc.arg(actor_id), sqlc.arg(action), sqlc.arg(target_type), sqlc.arg(target_id),
        sqlc.arg(outcome), sqlc.arg(request_id), sqlc.arg(details))
RETURNING seq, event_id, occurred_at, hash;

-- name: ListAuditEvents :many
SELECT seq, event_id, occurred_at, actor_type, actor_id, action, target_type, target_id, outcome, request_id, details
FROM ct.audit_events
WHERE seq > sqlc.arg(after_seq) AND (sqlc.arg(action_prefix)::text = '' OR action LIKE sqlc.arg(action_prefix)::text || '%')
ORDER BY seq
LIMIT sqlc.arg(max_rows)::int;

-- name: AuditChain :many
-- Rows with their canonical text, for verification and export.
SELECT seq, prev_hash, hash,
       ct.audit_canonical(tenant_id, seq, event_id, occurred_at, actor_type, actor_id, action, target_type,
                          target_id, outcome, request_id, details) AS canonical
FROM ct.audit_events
WHERE seq > sqlc.arg(after_seq)
ORDER BY seq
LIMIT sqlc.arg(max_rows)::int;

-- name: AuditHashAt :one
SELECT hash FROM ct.audit_events WHERE seq = sqlc.arg(seq);

-- name: LatestAuditExport :one
SELECT * FROM ct.audit_exports ORDER BY through_seq DESC LIMIT 1;

-- name: InsertAuditExport :exec
INSERT INTO ct.audit_exports (from_seq, through_seq, object_key, sha256, last_hash)
VALUES (sqlc.arg(from_seq), sqlc.arg(through_seq), sqlc.arg(object_key), sqlc.arg(sha256), sqlc.arg(last_hash));