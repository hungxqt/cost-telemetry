-- Phase 4: optimization findings from AWS Cost Optimization Hub (which also
-- carries Compute Optimizer), checked against CloudWatch utilization (F08,
-- F09); the owner workflow (F10); proposed actions with maker-checker
-- approval and a hand-off to the customer's change process (F11). The product
-- never changes customer resources.

-- +goose Up

ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check
    CHECK (kind IN ('role_change', 'budget_version', 'optimization_action'));

-- Read-only CloudWatch role in each workload account, deployed with a
-- StackSet (deploy/customer/telemetry-read-role.cfn.yaml). NULL: no telemetry.
ALTER TABLE ct.data_sources ADD COLUMN telemetry_role_name text
    CHECK (telemetry_role_name ~ '^[A-Za-z0-9+=,.@_-]{1,64}$');

-- One row per recommendation. Several recommendations can target the same
-- resource (rightsize, stop, Graviton); only the one with the largest
-- savings is counted, so savings are never added twice.
CREATE TABLE ct.findings (
    tenant_id                 text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    finding_id                uuid           NOT NULL DEFAULT gen_random_uuid(),
    source                    text           NOT NULL CHECK (source IN ('aws_coh')),
    source_id                 text           NOT NULL,
    recommendation_id         text           NOT NULL CHECK (length(recommendation_id) BETWEEN 1 AND 512),
    -- account/region/resource: the unit of deduplication.
    resource_key              text           NOT NULL CHECK (length(resource_key) BETWEEN 1 AND 1100),
    category                  text           NOT NULL CHECK (category IN ('resource', 'commitment')),
    account_id                text           NOT NULL CHECK (account_id ~ '^[0-9]{12}$'),
    region                    text           NOT NULL CHECK (length(region) <= 32),
    resource_id               text           NOT NULL CHECK (length(resource_id) <= 512),
    resource_arn              text           NOT NULL DEFAULT '' CHECK (length(resource_arn) <= 1024),
    resource_type             text           NOT NULL CHECK (length(resource_type) <= 100),
    action_type               text           NOT NULL CHECK (length(action_type) <= 64),
    current_summary           text           NOT NULL DEFAULT '' CHECK (length(current_summary) <= 1000),
    recommended_summary       text           NOT NULL DEFAULT '' CHECK (length(recommended_summary) <= 1000),
    recommended_resource_type text           NOT NULL DEFAULT '' CHECK (length(recommended_resource_type) <= 100),
    currency                  text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    monthly_cost              numeric(38,10) NOT NULL,
    monthly_savings           numeric(38,10) NOT NULL CHECK (monthly_savings >= 0),
    savings_percent           numeric(38,4),
    implementation_effort     text           NOT NULL DEFAULT '' CHECK (length(implementation_effort) <= 32),
    restart_needed            boolean        NOT NULL DEFAULT false,
    rollback_possible         boolean        NOT NULL DEFAULT false,
    lookback_days             integer,
    tags                      jsonb          NOT NULL DEFAULT '{}',
    origin                    text           NOT NULL DEFAULT '' CHECK (length(origin) <= 64), -- ComputeOptimizer, CostExplorer...
    source_refreshed_at       timestamptz,
    counted                   boolean        NOT NULL DEFAULT false,
    active                    boolean        NOT NULL DEFAULT true, -- false when the source stopped returning it
    owner_value               text           NOT NULL DEFAULT '' CHECK (length(owner_value) <= 256),
    owner_user_id             uuid,
    classification            text           NOT NULL DEFAULT 'unknown' CHECK (classification IN ('idle', 'underutilized', 'active', 'unknown')),
    verification              text           NOT NULL DEFAULT 'unverified' CHECK (verification IN ('confirmed', 'contradicted', 'unverified')),
    evidence                  jsonb          NOT NULL DEFAULT '{}',
    evidence_at               timestamptz,
    status                    text           NOT NULL DEFAULT 'open'
                                             CHECK (status IN ('open', 'awaiting_owner', 'accepted', 'rejected', 'excepted', 'actioned', 'resolved')),
    status_note               text           CHECK (length(status_note) <= 1000),
    status_by                 uuid,
    status_at                 timestamptz,
    exception_until           date,
    first_seen_at             timestamptz    NOT NULL DEFAULT now(),
    last_seen_at              timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, finding_id),
    UNIQUE (tenant_id, source, recommendation_id),
    FOREIGN KEY (tenant_id, source_id) REFERENCES ct.data_sources (tenant_id, source_id) ON DELETE CASCADE,
    CHECK ((status = 'excepted') = (exception_until IS NOT NULL))
);
CREATE INDEX findings_resource ON ct.findings (tenant_id, resource_key);
CREATE INDEX findings_owner ON ct.findings (tenant_id, owner_user_id) WHERE counted AND active;

-- Owner tag values (for example an application name) mapped to users. A tag
-- value that is a user's e-mail needs no mapping.
CREATE TABLE ct.owner_mappings (
    tenant_id  text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    tag_value  text        NOT NULL CHECK (length(tag_value) BETWEEN 1 AND 256),
    user_id    uuid        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, tag_value),
    FOREIGN KEY (tenant_id, user_id) REFERENCES ct.users (tenant_id, user_id) ON DELETE CASCADE
);

-- A proposed change for a finding. Approval is maker-checker; the approved
-- action is handed off to the customer's change process, and operations
-- record the outcome. Nothing here changes a resource.
CREATE TABLE ct.actions (
    tenant_id           text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    action_id           uuid        NOT NULL DEFAULT gen_random_uuid(),
    finding_id          uuid        NOT NULL,
    summary             text        NOT NULL CHECK (length(summary) BETWEEN 1 AND 1000),
    risk                text        NOT NULL CHECK (risk IN ('low', 'medium', 'high')),
    reversible          boolean     NOT NULL,
    planned_date        date,
    status              text        NOT NULL DEFAULT 'proposed'
                                    CHECK (status IN ('proposed', 'pending_approval', 'approved', 'rejected', 'implemented', 'rolled_back', 'cancelled')),
    proposed_by         uuid        NOT NULL,
    proposed_at         timestamptz NOT NULL DEFAULT now(),
    approval_request_id uuid,
    change_ref          text        CHECK (length(change_ref) <= 200), -- the customer's change ticket
    outcome_note        text        CHECK (length(outcome_note) <= 1000),
    outcome_by          uuid,
    outcome_at          timestamptz,
    PRIMARY KEY (tenant_id, action_id),
    FOREIGN KEY (tenant_id, finding_id) REFERENCES ct.findings (tenant_id, finding_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, proposed_by) REFERENCES ct.users (tenant_id, user_id),
    FOREIGN KEY (tenant_id, approval_request_id) REFERENCES ct.approval_requests (tenant_id, request_id)
);
-- At most one open action per finding.
CREATE UNIQUE INDEX actions_open ON ct.actions (tenant_id, finding_id)
    WHERE status IN ('proposed', 'pending_approval', 'approved');

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['findings', 'owner_mappings', 'actions']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ct.%I TO ct_app_rw', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE ct.actions;
DROP TABLE ct.owner_mappings;
DROP TABLE ct.findings;
ALTER TABLE ct.data_sources DROP COLUMN telemetry_role_name;
DELETE FROM ct.approval_requests WHERE kind = 'optimization_action';
ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check
    CHECK (kind IN ('role_change', 'budget_version'));
