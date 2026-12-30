-- Optimization Playbooks, assisted remediation (ADR-0017).
--
-- An action keeps its seven statuses. A plan binds one version of a playbook
-- to the action's resource; an execution records one time the plan was
-- carried out, by the customer's people (manual) or by an automation the
-- customer owns (managed). An approval covers one plan, by its hash, until
-- approved_until.
--
-- Existing actions have no plan and behave as before. Nothing here lets the
-- product change a customer resource.

-- +goose Up

CREATE TABLE ct.action_plans (
    tenant_id        text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    plan_id          uuid        NOT NULL DEFAULT gen_random_uuid(),
    action_id        uuid        NOT NULL,
    seq              integer     NOT NULL CHECK (seq >= 1),
    playbook_id      text        NOT NULL CHECK (playbook_id ~ '^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*){1,4}$'),
    playbook_version integer     NOT NULL CHECK (playbook_version >= 1),
    -- SHA-256 of the definition: a definition that changes without a new
    -- version is noticed before an automation starts.
    playbook_hash    text        NOT NULL CHECK (playbook_hash ~ '^[0-9a-f]{64}$'),
    playbook_origin  text        NOT NULL CHECK (playbook_origin IN ('builtin', 'custom')),
    provider         text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    account_id       text        NOT NULL CHECK (length(account_id) BETWEEN 1 AND 256),
    region           text        NOT NULL CHECK (length(region) <= 64),
    resource_type    text        NOT NULL CHECK (length(resource_type) BETWEEN 1 AND 100),
    resource_id      text        NOT NULL CHECK (length(resource_id) BETWEEN 1 AND 512),
    -- account/region/resource: the unit of the resource lock.
    resource_key     text        NOT NULL CHECK (length(resource_key) BETWEEN 1 AND 1100),
    parameters       jsonb       NOT NULL DEFAULT '{}',
    attestations     jsonb       NOT NULL DEFAULT '[]',
    change           jsonb       NOT NULL DEFAULT '{}',
    facts            jsonb       NOT NULL DEFAULT '{}',
    checks           jsonb       NOT NULL DEFAULT '[]',
    rendered         jsonb       NOT NULL DEFAULT '{}',
    savings          jsonb       NOT NULL DEFAULT '{}',
    risk             text        NOT NULL CHECK (risk IN ('low', 'medium', 'high')),
    reversibility    text        NOT NULL CHECK (reversibility IN ('automatic', 'manual', 'compensating', 'irreversible')),
    status           text        NOT NULL DEFAULT 'inspecting'
                                 CHECK (status IN ('inspecting', 'ready', 'blocked', 'failed', 'superseded')),
    plan_hash        text        CHECK (plan_hash ~ '^[0-9a-f]{64}$'),
    error            text        CHECK (length(error) <= 1000),
    inspected_at     timestamptz,
    created_by       uuid        NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plan_id),
    UNIQUE (tenant_id, action_id, seq),
    FOREIGN KEY (tenant_id, action_id) REFERENCES ct.actions (tenant_id, action_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, created_by) REFERENCES ct.users (tenant_id, user_id),
    -- A plan that can be approved or shown as blocked always has its hash.
    CHECK (status = 'superseded' OR (status IN ('ready', 'blocked')) = (plan_hash IS NOT NULL))
);
CREATE INDEX action_plans_inspecting ON ct.action_plans (tenant_id, created_at) WHERE status = 'inspecting';

-- The action's current plan, the plan hash its approval covers and until when.
ALTER TABLE ct.actions
    ADD COLUMN plan_id            uuid,
    ADD COLUMN approved_plan_hash text CHECK (approved_plan_hash ~ '^[0-9a-f]{64}$'),
    ADD COLUMN approved_until     timestamptz,
    ADD CONSTRAINT actions_plan_fk FOREIGN KEY (tenant_id, plan_id) REFERENCES ct.action_plans (tenant_id, plan_id),
    ADD CONSTRAINT actions_approval_binding CHECK ((approved_plan_hash IS NULL) = (approved_until IS NULL));

CREATE TABLE ct.executions (
    tenant_id        text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    execution_id     uuid        NOT NULL DEFAULT gen_random_uuid(),
    action_id        uuid        NOT NULL,
    plan_id          uuid        NOT NULL,
    plan_hash        text        NOT NULL CHECK (plan_hash ~ '^[0-9a-f]{64}$'),
    kind             text        NOT NULL CHECK (kind IN ('apply', 'rollback')),
    mode             text        NOT NULL CHECK (mode IN ('manual', 'managed')),
    attempt          integer     NOT NULL CHECK (attempt >= 1),
    status           text        NOT NULL CHECK (status IN ('pending', 'prechecking', 'starting', 'running', 'succeeded',
                                                            'failed', 'blocked', 'timed_out', 'cancelled', 'unknown')),
    verification     text        NOT NULL DEFAULT 'none' CHECK (verification IN ('none', 'pending', 'passed', 'failed', 'unavailable')),
    verify_attempts  integer     NOT NULL DEFAULT 0,
    resource_key     text        NOT NULL CHECK (length(resource_key) BETWEEN 1 AND 1100),
    connection_id    uuid,
    mechanism        text        NOT NULL DEFAULT '' CHECK (mechanism IN ('', 'aws_ssm_automation', 'azure_automation_runbook', 'gcp_workflow')),
    -- The idempotency key sent to the provider; equal to execution_id.
    client_token     uuid        NOT NULL,
    external_id      text        CHECK (length(external_id) <= 512),
    parent_id        uuid,       -- the apply a rollback undoes
    change_ref       text        CHECK (length(change_ref) <= 200),
    requested_by     uuid        NOT NULL,
    requested_at     timestamptz NOT NULL DEFAULT now(),
    started_at       timestamptz,
    finished_at      timestamptz,
    heartbeat_at     timestamptz,
    next_check_at    timestamptz,
    -- Looks at the provider in the current status: start attempts, then polls.
    checks           integer     NOT NULL DEFAULT 0,
    cancel_requested boolean     NOT NULL DEFAULT false,
    reason_code      text        CHECK (reason_code ~ '^[a-z][a-z0-9_]{0,63}$'),
    status_reason    text        CHECK (length(status_reason) <= 1000),
    evidence         jsonb       NOT NULL DEFAULT '{}',
    resolved_by      uuid,
    PRIMARY KEY (tenant_id, execution_id),
    UNIQUE (tenant_id, plan_id, kind, attempt),
    UNIQUE (tenant_id, client_token),
    FOREIGN KEY (tenant_id, action_id) REFERENCES ct.actions (tenant_id, action_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, plan_id) REFERENCES ct.action_plans (tenant_id, plan_id),
    FOREIGN KEY (tenant_id, parent_id) REFERENCES ct.executions (tenant_id, execution_id),
    FOREIGN KEY (tenant_id, requested_by) REFERENCES ct.users (tenant_id, user_id),
    FOREIGN KEY (tenant_id, resolved_by) REFERENCES ct.users (tenant_id, user_id),
    CHECK ((mode = 'managed') = (mechanism <> '')),
    -- A manual execution records what the customer's people did: it never
    -- waits for, or talks to, a provider.
    CHECK (mode = 'managed' OR status = 'succeeded')
);
-- The resource lock: one managed execution in flight per resource. An
-- execution whose outcome is unknown keeps the lock until a person resolves
-- it: its automation may still be running.
CREATE UNIQUE INDEX executions_resource_lock ON ct.executions (tenant_id, resource_key)
    WHERE mode = 'managed' AND status IN ('pending', 'prechecking', 'starting', 'running', 'unknown');
CREATE INDEX executions_active ON ct.executions (tenant_id, next_check_at)
    WHERE status IN ('pending', 'prechecking', 'starting', 'running');
CREATE INDEX executions_verifying ON ct.executions (tenant_id, finished_at) WHERE verification = 'pending';
CREATE INDEX executions_action ON ct.executions (tenant_id, action_id, requested_at DESC);

ALTER TABLE ct.ticket_events DROP CONSTRAINT ticket_events_kind_check;
ALTER TABLE ct.ticket_events ADD CONSTRAINT ticket_events_kind_check
    CHECK (kind IN ('created', 'status', 'assigned', 'comment', 'checklist', 'follow_up', 'sla_breached', 'execution'));

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['action_plans', 'executions']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- Plans and executions are history: the application never deletes them.
GRANT SELECT, INSERT, UPDATE ON ct.action_plans, ct.executions TO ct_app_rw;

-- +goose Down
ALTER TABLE ct.actions
    DROP CONSTRAINT actions_approval_binding,
    DROP CONSTRAINT actions_plan_fk,
    DROP COLUMN approved_until,
    DROP COLUMN approved_plan_hash,
    DROP COLUMN plan_id;
DROP TABLE ct.executions;
DROP TABLE ct.action_plans;
DELETE FROM ct.ticket_events WHERE kind = 'execution';
ALTER TABLE ct.ticket_events DROP CONSTRAINT ticket_events_kind_check;
ALTER TABLE ct.ticket_events ADD CONSTRAINT ticket_events_kind_check
    CHECK (kind IN ('created', 'status', 'assigned', 'comment', 'checklist', 'follow_up', 'sla_breached'));
