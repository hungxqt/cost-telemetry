-- Phase 3: budgets with versions and maker-checker approval (F06), anomalies
-- from tenant rules and AWS Cost Anomaly Detection (F07), the event outbox
-- and notification channels (F16, ADR-0003 §2), and break-glass credentials
-- (F18, ADR-0008).
--
-- Every table is tenant-scoped with forced row level security.

-- +goose Up

-- Maker-checker gains budget versions; the pipeline gains the analyze step.
ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check
    CHECK (kind IN ('role_change', 'budget_version'));
ALTER TABLE ct.ingest_runs DROP CONSTRAINT ingest_runs_step_check;
ALTER TABLE ct.ingest_runs ADD CONSTRAINT ingest_runs_step_check
    CHECK (step IN ('collect', 'transform', 'mart', 'reconcile', 'analyze', 'done'));

-- Business events, written in the transaction of the change that caused them
-- and dispatched at least once to notification channels and the event bus.
CREATE TABLE ct.outbox_events (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    event_id      uuid        NOT NULL DEFAULT gen_random_uuid(),
    event_type    text        NOT NULL CHECK (event_type ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$' AND length(event_type) <= 100),
    severity      text        NOT NULL DEFAULT 'info' CHECK (severity IN ('info', 'warning', 'critical')),
    subject_type  text        NOT NULL DEFAULT '' CHECK (length(subject_type) <= 100),
    subject_id    text        NOT NULL DEFAULT '' CHECK (length(subject_id) <= 300),
    payload       jsonb       NOT NULL DEFAULT '{}',
    occurred_at   timestamptz NOT NULL DEFAULT now(),
    dispatched_at timestamptz,
    PRIMARY KEY (tenant_id, event_id)
);
CREATE INDEX outbox_events_pending ON ct.outbox_events (tenant_id, occurred_at) WHERE dispatched_at IS NULL;

-- Where a tenant's events are sent. target is a comma-separated list of
-- e-mail addresses, or an https URL for webhook and teams; Go validates it
-- against the cell's allowed webhook hosts.
CREATE TABLE ct.notification_channels (
    tenant_id      text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    channel_id     uuid        NOT NULL DEFAULT gen_random_uuid(),
    kind           text        NOT NULL CHECK (kind IN ('email', 'webhook', 'teams')),
    display_name   text        NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    target         text        NOT NULL CHECK (length(target) BETWEEN 3 AND 2048),
    -- HMAC-SHA256 key that signs webhook requests; shown once when created.
    signing_secret text        CHECK (length(signing_secret) BETWEEN 32 AND 128),
    event_types    text[]      NOT NULL DEFAULT '{}', -- empty: every event type
    min_severity   text        NOT NULL DEFAULT 'info' CHECK (min_severity IN ('info', 'warning', 'critical')),
    locale         text        NOT NULL DEFAULT 'en' CHECK (locale IN ('en', 'vi')),
    enabled        boolean     NOT NULL DEFAULT true,
    created_by     uuid,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, channel_id),
    CHECK ((kind = 'webhook') = (signing_secret IS NOT NULL))
);

CREATE TABLE ct.notification_deliveries (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id(),
    delivery_id uuid        NOT NULL DEFAULT gen_random_uuid(),
    event_id    uuid        NOT NULL,
    channel_id  uuid        NOT NULL,
    status      text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts    integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error  text        CHECK (length(last_error) <= 2000),
    created_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    PRIMARY KEY (tenant_id, delivery_id),
    UNIQUE (tenant_id, event_id, channel_id),
    FOREIGN KEY (tenant_id, event_id) REFERENCES ct.outbox_events (tenant_id, event_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, channel_id) REFERENCES ct.notification_channels (tenant_id, channel_id) ON DELETE CASCADE
);
CREATE INDEX notification_deliveries_recent ON ct.notification_deliveries (tenant_id, created_at DESC);

-- A budget plan imported from the Excel template. A version is immutable once
-- imported; it becomes active only when someone other than its maker approves
-- it, and the previously active version is then superseded.
CREATE TABLE ct.budget_versions (
    tenant_id           text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    version_id          uuid           NOT NULL DEFAULT gen_random_uuid(),
    version_no          integer        NOT NULL CHECK (version_no >= 1),
    name                text           NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    metric              text           NOT NULL CHECK (metric IN ('billed_cost', 'effective_cost')),
    currency            text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    status              text           NOT NULL DEFAULT 'draft'
                                       CHECK (status IN ('draft', 'pending_approval', 'approved', 'rejected', 'superseded')),
    source_filename     text           NOT NULL CHECK (length(source_filename) BETWEEN 1 AND 255),
    source_sha256       text           NOT NULL CHECK (source_sha256 ~ '^[0-9a-f]{64}$'),
    line_count          integer        NOT NULL CHECK (line_count >= 1),
    total_amount        numeric(38,10) NOT NULL,
    created_by          uuid           NOT NULL,
    created_at          timestamptz    NOT NULL DEFAULT now(),
    approval_request_id uuid,
    approved_at         timestamptz,
    PRIMARY KEY (tenant_id, version_id),
    UNIQUE (tenant_id, version_no),
    FOREIGN KEY (tenant_id, created_by) REFERENCES ct.users (tenant_id, user_id),
    FOREIGN KEY (tenant_id, approval_request_id) REFERENCES ct.approval_requests (tenant_id, request_id)
);
-- At most one active version per tenant.
CREATE UNIQUE INDEX budget_versions_active ON ct.budget_versions (tenant_id) WHERE status = 'approved';

CREATE TABLE ct.budget_lines (
    tenant_id       text           NOT NULL DEFAULT ct.current_tenant_id(),
    version_id      uuid           NOT NULL,
    line_no         integer        NOT NULL CHECK (line_no >= 1),
    -- '' is the whole tenant; otherwise a semantic dimension such as account,
    -- service or tag:<key> (internal/semantic).
    scope_dimension text           NOT NULL CHECK (length(scope_dimension) <= 140),
    scope_value     text           NOT NULL CHECK (length(scope_value) <= 512),
    period_month    date           NOT NULL CHECK (extract(day FROM period_month) = 1),
    amount          numeric(38,10) NOT NULL CHECK (amount >= 0),
    thresholds      integer[]      NOT NULL DEFAULT '{80,100}',
    PRIMARY KEY (tenant_id, version_id, line_no),
    UNIQUE (tenant_id, version_id, scope_dimension, scope_value, period_month),
    FOREIGN KEY (tenant_id, version_id) REFERENCES ct.budget_versions (tenant_id, version_id) ON DELETE CASCADE
);

-- Thresholds already crossed, so each one raises one event.
CREATE TABLE ct.budget_alerts (
    tenant_id     text           NOT NULL DEFAULT ct.current_tenant_id(),
    version_id    uuid           NOT NULL,
    line_no       integer        NOT NULL,
    threshold     integer        NOT NULL CHECK (threshold BETWEEN 1 AND 1000),
    actual_amount numeric(38,10) NOT NULL,
    crossed_at    timestamptz    NOT NULL DEFAULT now(),
    event_id      uuid           NOT NULL,
    PRIMARY KEY (tenant_id, version_id, line_no, threshold),
    FOREIGN KEY (tenant_id, version_id, line_no) REFERENCES ct.budget_lines (tenant_id, version_id, line_no) ON DELETE CASCADE
);

-- Anomaly rules of a tenant: a day is anomalous when its cost exceeds the
-- mean of the baseline days by both thresholds. No rows means the defaults
-- of internal/anomaly.
CREATE TABLE ct.anomaly_rules (
    tenant_id            text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    rule_id              text           NOT NULL CHECK (rule_id ~ '^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$'),
    dimension            text           NOT NULL CHECK (length(dimension) <= 140),
    metric               text           NOT NULL DEFAULT 'billed_cost' CHECK (metric IN ('billed_cost', 'effective_cost')),
    baseline_days        integer        NOT NULL DEFAULT 14 CHECK (baseline_days BETWEEN 7 AND 90),
    min_increase_percent numeric(9,2)   NOT NULL CHECK (min_increase_percent > 0),
    min_increase_amount  numeric(38,10) NOT NULL CHECK (min_increase_amount >= 0),
    critical_amount      numeric(38,10) NOT NULL CHECK (critical_amount >= 0),
    enabled              boolean        NOT NULL DEFAULT true,
    updated_at           timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, rule_id)
);

CREATE TABLE ct.anomalies (
    tenant_id         text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    anomaly_id        uuid           NOT NULL DEFAULT gen_random_uuid(),
    source            text           NOT NULL CHECK (source IN ('rule', 'aws_cad')),
    -- The rule ID, or the anomaly ID of AWS Cost Anomaly Detection.
    source_key        text           NOT NULL CHECK (length(source_key) BETWEEN 1 AND 300),
    dimension         text           NOT NULL CHECK (length(dimension) <= 140),
    dimension_value   text           NOT NULL CHECK (length(dimension_value) <= 512),
    usage_date        date           NOT NULL,
    currency          text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    metric            text           NOT NULL CHECK (length(metric) <= 40),
    expected_amount   numeric(38,10) NOT NULL,
    actual_amount     numeric(38,10) NOT NULL,
    impact_amount     numeric(38,10) NOT NULL,
    impact_percent    numeric(38,4),
    severity          text           NOT NULL CHECK (severity IN ('warning', 'critical')),
    contributors      jsonb          NOT NULL DEFAULT '[]',
    status            text           NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'acknowledged', 'resolved', 'dismissed')),
    status_note       text           CHECK (length(status_note) <= 1000),
    status_by         uuid,
    status_at         timestamptz,
    first_detected_at timestamptz    NOT NULL DEFAULT now(),
    last_detected_at  timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, anomaly_id),
    UNIQUE (tenant_id, source, source_key, dimension_value, usage_date, currency)
);
CREATE INDEX anomalies_recent ON ct.anomalies (tenant_id, usage_date DESC);

-- Time-limited local credentials for emergency access when the identity
-- provider is unavailable (ADR-0008): Argon2id password and TOTP.
CREATE TABLE ct.breakglass_credentials (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id(),
    user_id         uuid        NOT NULL,
    password_hash   text        NOT NULL CHECK (password_hash LIKE '$argon2id$%' AND length(password_hash) <= 200),
    totp_secret     bytea       NOT NULL CHECK (length(totp_secret) = 20),
    last_totp_step  bigint      NOT NULL DEFAULT 0,
    failed_attempts integer     NOT NULL DEFAULT 0 CHECK (failed_attempts >= 0),
    locked_until    timestamptz,
    expires_at      timestamptz NOT NULL,
    issued_by       text        NOT NULL CHECK (length(issued_by) BETWEEN 1 AND 200),
    issued_at       timestamptz NOT NULL DEFAULT now(),
    last_used_at    timestamptz,
    PRIMARY KEY (tenant_id, user_id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES ct.users (tenant_id, user_id) ON DELETE CASCADE
);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['outbox_events', 'notification_channels', 'notification_deliveries', 'budget_versions',
                             'budget_lines', 'budget_alerts', 'anomaly_rules', 'anomalies', 'breakglass_credentials']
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
DROP TABLE ct.breakglass_credentials;
DROP TABLE ct.anomalies;
DROP TABLE ct.anomaly_rules;
DROP TABLE ct.budget_alerts;
DROP TABLE ct.budget_lines;
DROP TABLE ct.budget_versions;
DROP TABLE ct.notification_deliveries;
DROP TABLE ct.notification_channels;
DROP TABLE ct.outbox_events;
UPDATE ct.ingest_runs SET step = 'reconcile' WHERE step = 'analyze';
ALTER TABLE ct.ingest_runs DROP CONSTRAINT ingest_runs_step_check;
ALTER TABLE ct.ingest_runs ADD CONSTRAINT ingest_runs_step_check
    CHECK (step IN ('collect', 'transform', 'mart', 'reconcile', 'done'));
DELETE FROM ct.approval_requests WHERE kind = 'budget_version';
ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check CHECK (kind IN ('role_change'));
