-- Phase 2: single sign-on (OIDC) per tenant, users and roles, sessions,
-- maker-checker approvals and the append-only audit log (F17, F19, ADR-0008).
--
-- Every table is tenant-scoped with forced row level security. Sessions and
-- login requests are looked up in the tenant named by the cookie or the OIDC
-- state, so no table needs to be read without a tenant.

-- +goose Up

-- OIDC settings of a tenant. The client secret is a reference, never a value:
-- env:<VARIABLE> or aws-sm:<secret ARN>; empty means a public client (PKCE only).
CREATE TABLE ct.tenant_sso (
    tenant_id             text        PRIMARY KEY DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    issuer                text        NOT NULL CHECK (issuer ~ '^https?://[^[:space:]]+$' AND length(issuer) <= 512),
    client_id             text        NOT NULL CHECK (length(client_id) BETWEEN 1 AND 256),
    client_secret_ref     text        CHECK (client_secret_ref ~ '^(env:[A-Z][A-Z0-9_]*|aws-sm:arn:aws[a-z-]*:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+)$'),
    allowed_email_domains text[]      NOT NULL DEFAULT '{}',
    -- When roles_claim is set, roles come from the ID token on every login:
    -- role_mapping maps claim values to roles. Otherwise roles are managed here.
    roles_claim           text        CHECK (roles_claim ~ '^[A-Za-z0-9_:./-]+$' AND length(roles_claim) <= 128),
    role_mapping          jsonb       NOT NULL DEFAULT '{}',
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ct.users (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    user_id       uuid        NOT NULL DEFAULT gen_random_uuid(),
    email         text        NOT NULL CHECK (email ~ '^[^@[:space:]]+@[^@[:space:]]+$' AND length(email) <= 320 AND email = lower(email)),
    display_name  text        NOT NULL DEFAULT '' CHECK (length(display_name) <= 200),
    issuer        text,
    subject       text        CHECK (length(subject) <= 255),
    status        text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'locked')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz,
    PRIMARY KEY (tenant_id, user_id),
    UNIQUE (tenant_id, email),
    CHECK ((issuer IS NULL) = (subject IS NULL))
);
CREATE UNIQUE INDEX users_identity ON ct.users (tenant_id, issuer, subject) WHERE subject IS NOT NULL;

CREATE TABLE ct.user_roles (
    tenant_id  text        NOT NULL DEFAULT ct.current_tenant_id(),
    user_id    uuid        NOT NULL,
    role       text        NOT NULL CHECK (role IN ('viewer', 'finops_analyst', 'app_owner', 'approver', 'operations', 'tenant_admin')),
    granted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id, role),
    FOREIGN KEY (tenant_id, user_id) REFERENCES ct.users (tenant_id, user_id) ON DELETE CASCADE
);

-- Only the SHA-256 of the session token is stored.
CREATE TABLE ct.sessions (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id(),
    token_hash   bytea       NOT NULL CHECK (length(token_hash) = 32),
    user_id      uuid        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    idle_seconds integer     NOT NULL CHECK (idle_seconds BETWEEN 60 AND 86400),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    user_agent   text        NOT NULL DEFAULT '' CHECK (length(user_agent) <= 256),
    PRIMARY KEY (tenant_id, token_hash),
    FOREIGN KEY (tenant_id, user_id) REFERENCES ct.users (tenant_id, user_id) ON DELETE CASCADE
);
CREATE INDEX sessions_user ON ct.sessions (tenant_id, user_id);

-- Pending OIDC authorization requests (state, nonce, PKCE verifier), kept for
-- ten minutes and deleted when used.
CREATE TABLE ct.login_requests (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    state_hash    bytea       NOT NULL CHECK (length(state_hash) = 32),
    nonce         text        NOT NULL CHECK (length(nonce) BETWEEN 22 AND 128),
    code_verifier text        NOT NULL CHECK (length(code_verifier) BETWEEN 43 AND 128),
    return_to     text        NOT NULL DEFAULT '/' CHECK (return_to ~ '^/[^/\\]' OR return_to = '/'),
    expires_at    timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, state_hash)
);

-- Maker-checker: a request is decided by someone other than its maker. The
-- rule is also a constraint, so no code path can bypass it.
CREATE TABLE ct.approval_requests (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    request_id      uuid        NOT NULL DEFAULT gen_random_uuid(),
    kind            text        NOT NULL CHECK (kind IN ('role_change')),
    payload         jsonb       NOT NULL,
    summary         text        NOT NULL CHECK (length(summary) BETWEEN 1 AND 500),
    requested_by    uuid        NOT NULL,
    requested_at    timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    status          text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    decided_by      uuid,
    decided_at      timestamptz,
    decision_reason text        CHECK (length(decision_reason) <= 1000),
    PRIMARY KEY (tenant_id, request_id),
    FOREIGN KEY (tenant_id, requested_by) REFERENCES ct.users (tenant_id, user_id),
    FOREIGN KEY (tenant_id, decided_by) REFERENCES ct.users (tenant_id, user_id),
    CHECK (decided_by IS NULL OR decided_by <> requested_by),
    CHECK ((status IN ('approved', 'rejected')) = (decided_by IS NOT NULL AND decided_at IS NOT NULL))
);
CREATE INDEX approval_requests_pending ON ct.approval_requests (tenant_id, requested_at) WHERE status = 'pending';

-- Audit log: append-only, one hash chain per tenant. The application role can
-- insert and read, never update or delete; triggers also block those for the
-- owner. A row's hash covers the previous hash and every field of the row.
CREATE TABLE ct.audit_events (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    seq         bigint      NOT NULL,
    event_id    uuid        NOT NULL DEFAULT gen_random_uuid(),
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor_type  text        NOT NULL CHECK (actor_type IN ('user', 'system', 'operator')),
    actor_id    text        NOT NULL CHECK (length(actor_id) BETWEEN 1 AND 200),
    action      text        NOT NULL CHECK (action ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$'),
    target_type text        NOT NULL DEFAULT '' CHECK (length(target_type) <= 100),
    target_id   text        NOT NULL DEFAULT '' CHECK (length(target_id) <= 300),
    outcome     text        NOT NULL CHECK (outcome IN ('success', 'failure', 'denied')),
    request_id  text        NOT NULL DEFAULT '' CHECK (length(request_id) <= 128),
    details     jsonb       NOT NULL DEFAULT '{}',
    prev_hash   bytea       NOT NULL CHECK (length(prev_hash) = 32),
    hash        bytea       NOT NULL CHECK (length(hash) = 32),
    PRIMARY KEY (tenant_id, seq)
);

-- Canonical text of an event: a JSON array of the fields, as PostgreSQL
-- prints jsonb. Exports carry this text so that auditors can recompute
-- sha256(prev_hash || canonical) without PostgreSQL.
CREATE FUNCTION ct.audit_canonical(tenant_id text, seq bigint, event_id uuid, occurred_at timestamptz,
                                   actor_type text, actor_id text, action text, target_type text,
                                   target_id text, outcome text, request_id text, details jsonb)
    RETURNS text
    LANGUAGE sql
    STABLE
AS $$
    SELECT jsonb_build_array(tenant_id, seq, event_id,
                             to_char(occurred_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
                             actor_type, actor_id, action, target_type, target_id, outcome, request_id, details)::text
$$;

-- +goose StatementBegin
CREATE FUNCTION ct.audit_events_chain() RETURNS trigger
    LANGUAGE plpgsql
AS $$
DECLARE
    last_seq  bigint;
    last_hash bytea;
BEGIN
    -- Serialize appends per tenant so that the chain has no forks.
    PERFORM pg_advisory_xact_lock(hashtextextended('ct.audit_events:' || NEW.tenant_id, 0));
    SELECT e.seq, e.hash INTO last_seq, last_hash
    FROM ct.audit_events e
    WHERE e.tenant_id = NEW.tenant_id
    ORDER BY e.seq DESC
    LIMIT 1;
    NEW.seq := coalesce(last_seq, 0) + 1;
    NEW.prev_hash := coalesce(last_hash, decode(repeat('00', 32), 'hex'));
    NEW.hash := sha256(NEW.prev_hash || convert_to(ct.audit_canonical(
        NEW.tenant_id, NEW.seq, NEW.event_id, NEW.occurred_at, NEW.actor_type, NEW.actor_id, NEW.action,
        NEW.target_type, NEW.target_id, NEW.outcome, NEW.request_id, NEW.details), 'UTF8'));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION ct.audit_events_append_only() RETURNS trigger
    LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'ct.audit_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_events_chain BEFORE INSERT ON ct.audit_events
    FOR EACH ROW EXECUTE FUNCTION ct.audit_events_chain();
CREATE TRIGGER audit_events_no_update BEFORE UPDATE OR DELETE ON ct.audit_events
    FOR EACH ROW EXECUTE FUNCTION ct.audit_events_append_only();
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON ct.audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION ct.audit_events_append_only();

-- Daily exports of the audit log to the Object Lock bucket.
CREATE TABLE ct.audit_exports (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    from_seq    bigint      NOT NULL CHECK (from_seq >= 1),
    through_seq bigint      NOT NULL,
    object_key  text        NOT NULL CHECK (length(object_key) <= 1024),
    sha256      text        NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    last_hash   bytea       NOT NULL CHECK (length(last_hash) = 32),
    exported_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, through_seq),
    CHECK (through_seq >= from_seq)
);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['tenant_sso', 'users', 'user_roles', 'sessions', 'login_requests',
                             'approval_requests', 'audit_events', 'audit_exports']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE, DELETE ON ct.tenant_sso, ct.users, ct.user_roles, ct.sessions,
    ct.login_requests, ct.approval_requests TO ct_app_rw;
GRANT SELECT, INSERT ON ct.audit_events, ct.audit_exports TO ct_app_rw;
GRANT EXECUTE ON FUNCTION ct.audit_canonical(text, bigint, uuid, timestamptz, text, text, text, text, text, text, text, jsonb) TO ct_app_rw;

-- +goose Down
DROP TABLE ct.audit_exports;
-- DROP TABLE does not fire the row or TRUNCATE triggers, so rollback works in dev.
DROP TABLE ct.audit_events;
DROP FUNCTION ct.audit_events_append_only();
DROP FUNCTION ct.audit_events_chain();
DROP FUNCTION ct.audit_canonical(text, bigint, uuid, timestamptz, text, text, text, text, text, text, text, jsonb);
DROP TABLE ct.approval_requests;
DROP TABLE ct.login_requests;
DROP TABLE ct.sessions;
DROP TABLE ct.user_roles;
DROP TABLE ct.users;
DROP TABLE ct.tenant_sso;
