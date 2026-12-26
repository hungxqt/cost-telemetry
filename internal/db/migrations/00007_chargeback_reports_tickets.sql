-- Phase 6: chargeback and period close (F13), reports (F15) and operational
-- tickets (F12).
--
-- Chargeback: cost centers and a mapping from one dimension (account or a
-- tag) to them. Closing a period stores an immutable snapshot (a version) of
-- its lines; the application role may insert lines but never change them, so
-- every version is reproduced exactly. A restatement is a new version, both
-- with maker-checker approval.

-- +goose Up

ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check
    CHECK (kind IN ('role_change', 'budget_version', 'optimization_action', 'period_version'));

CREATE TABLE ct.cost_centers (
    tenant_id      text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    cost_center_id text        NOT NULL CHECK (cost_center_id ~ '^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$'),
    name           text        NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    gl_account     text        NOT NULL DEFAULT '' CHECK (length(gl_account) <= 64),
    active         boolean     NOT NULL DEFAULT true,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, cost_center_id)
);

-- Values of the tenant's chargeback dimension (setting chargeback.dimension:
-- sub_account_id, or tag:<key>) mapped to cost centers.
CREATE TABLE ct.cost_center_mappings (
    tenant_id      text NOT NULL DEFAULT ct.current_tenant_id(),
    value          text NOT NULL CHECK (length(value) BETWEEN 1 AND 256),
    cost_center_id text NOT NULL,
    PRIMARY KEY (tenant_id, value),
    FOREIGN KEY (tenant_id, cost_center_id) REFERENCES ct.cost_centers (tenant_id, cost_center_id) ON DELETE CASCADE
);

-- Invoice totals entered by Finance, reconciled with the mart at close.
CREATE TABLE ct.invoices (
    tenant_id      text           NOT NULL DEFAULT ct.current_tenant_id(),
    source_id      text           NOT NULL,
    billing_period date           NOT NULL CHECK (extract(day FROM billing_period) = 1),
    invoice_ref    text           NOT NULL CHECK (length(invoice_ref) BETWEEN 1 AND 100),
    currency       text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    amount         numeric(38,10) NOT NULL,
    entered_by     uuid           NOT NULL,
    entered_at     timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source_id, billing_period, invoice_ref),
    FOREIGN KEY (tenant_id, source_id) REFERENCES ct.data_sources (tenant_id, source_id) ON DELETE CASCADE
);

CREATE TABLE ct.periods (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    billing_period  date        NOT NULL CHECK (extract(day FROM billing_period) = 1),
    status          text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'locked')),
    current_version integer,
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, billing_period),
    CHECK ((status = 'locked') = (current_version IS NOT NULL))
);

CREATE TABLE ct.period_versions (
    tenant_id           text           NOT NULL DEFAULT ct.current_tenant_id(),
    billing_period      date           NOT NULL,
    version             integer        NOT NULL CHECK (version >= 1),
    kind                text           NOT NULL CHECK (kind IN ('close', 'restatement')),
    status              text           NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    reason              text           NOT NULL DEFAULT '' CHECK (length(reason) <= 1000),
    override_reason     text           NOT NULL DEFAULT '' CHECK (length(override_reason) <= 1000),
    dimension           text           NOT NULL CHECK (length(dimension) <= 140),
    basis               text           NOT NULL DEFAULT 'effective_cost' CHECK (basis IN ('effective_cost')),
    source_runs         jsonb          NOT NULL DEFAULT '{}',
    reconciliation      jsonb          NOT NULL DEFAULT '[]',
    totals              jsonb          NOT NULL DEFAULT '[]',
    -- Names and GL accounts of the cost centers at the time, so that the
    -- journal of a version never changes when a cost center is renamed.
    cost_centers        jsonb          NOT NULL DEFAULT '{}',
    line_count          integer        NOT NULL CHECK (line_count >= 0),
    content_hash        text           NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    requested_by        uuid           NOT NULL,
    requested_at        timestamptz    NOT NULL DEFAULT now(),
    approval_request_id uuid,
    decided_by          uuid,
    decided_at          timestamptz,
    PRIMARY KEY (tenant_id, billing_period, version),
    FOREIGN KEY (tenant_id, billing_period) REFERENCES ct.periods (tenant_id, billing_period),
    FOREIGN KEY (tenant_id, approval_request_id) REFERENCES ct.approval_requests (tenant_id, request_id),
    CHECK (decided_by IS NULL OR decided_by <> requested_by)
);
-- At most one version of a period waits for approval.
CREATE UNIQUE INDEX period_versions_one_pending ON ct.period_versions (tenant_id, billing_period) WHERE status = 'pending';

-- Manual corrections of a period (credits, refunds, shared costs). Included
-- in every version requested after they are recorded; reversed with an
-- opposite adjustment once a version uses them.
CREATE TABLE ct.adjustments (
    tenant_id      text           NOT NULL DEFAULT ct.current_tenant_id(),
    adjustment_id  uuid           NOT NULL DEFAULT gen_random_uuid(),
    billing_period date           NOT NULL CHECK (extract(day FROM billing_period) = 1),
    cost_center_id text           NOT NULL,
    currency       text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    amount         numeric(38,10) NOT NULL CHECK (amount <> 0),
    reason         text           NOT NULL CHECK (length(reason) BETWEEN 3 AND 1000),
    created_by     uuid           NOT NULL,
    created_at     timestamptz    NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, adjustment_id),
    FOREIGN KEY (tenant_id, cost_center_id) REFERENCES ct.cost_centers (tenant_id, cost_center_id)
);
CREATE INDEX adjustments_period ON ct.adjustments (tenant_id, billing_period, created_at);

-- Lines of a version: usage (cost center, account, service) and adjustments.
-- cost_center_id '' is unallocated cost.
CREATE TABLE ct.period_version_lines (
    tenant_id      text           NOT NULL DEFAULT ct.current_tenant_id(),
    billing_period date           NOT NULL,
    version        integer        NOT NULL,
    line_no        integer        NOT NULL CHECK (line_no >= 1),
    kind           text           NOT NULL CHECK (kind IN ('usage', 'adjustment')),
    cost_center_id text           NOT NULL CHECK (length(cost_center_id) <= 64),
    sub_account_id text           NOT NULL DEFAULT '' CHECK (length(sub_account_id) <= 64),
    service_code   text           NOT NULL DEFAULT '' CHECK (length(service_code) <= 200),
    adjustment_id  uuid,
    description    text           NOT NULL DEFAULT '' CHECK (length(description) <= 1000),
    currency       text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    billed_cost    numeric(38,10) NOT NULL,
    amount         numeric(38,10) NOT NULL,
    PRIMARY KEY (tenant_id, billing_period, version, line_no),
    FOREIGN KEY (tenant_id, billing_period, version) REFERENCES ct.period_versions (tenant_id, billing_period, version)
);

-- ---------------------------------------------------------------- reports

CREATE TABLE ct.reports (
    tenant_id      text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    report_id      uuid        NOT NULL DEFAULT gen_random_uuid(),
    kind           text        NOT NULL CHECK (kind IN ('monthly', 'chargeback')),
    billing_period date        NOT NULL CHECK (extract(day FROM billing_period) = 1),
    version        integer,
    locale         text        NOT NULL DEFAULT 'vi' CHECK (locale IN ('vi', 'en')),
    status         text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'failed')),
    error          text        NOT NULL DEFAULT '' CHECK (length(error) <= 2000),
    requested_by   uuid,       -- NULL: the monthly schedule
    created_at     timestamptz NOT NULL DEFAULT now(),
    ready_at       timestamptz,
    PRIMARY KEY (tenant_id, report_id),
    CHECK ((kind = 'chargeback') = (version IS NOT NULL))
);
CREATE INDEX reports_recent ON ct.reports (tenant_id, created_at DESC);
-- The schedule creates one monthly report per period.
CREATE UNIQUE INDEX reports_scheduled_once ON ct.reports (tenant_id, billing_period) WHERE requested_by IS NULL AND kind = 'monthly';

-- Generated files, kept in the database with their SHA-256 (recorded in the
-- audit chain) so that an evidence pack can be verified later.
CREATE TABLE ct.report_files (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id(),
    report_id    uuid        NOT NULL,
    name         text        NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_.-]{0,63}$'),
    content_type text        NOT NULL CHECK (length(content_type) <= 100),
    sha256       text        NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    size_bytes   integer     NOT NULL CHECK (size_bytes BETWEEN 1 AND 52428800),
    content      bytea       NOT NULL,
    PRIMARY KEY (tenant_id, report_id, name),
    FOREIGN KEY (tenant_id, report_id) REFERENCES ct.reports (tenant_id, report_id) ON DELETE CASCADE
);

-- ---------------------------------------------------------------- tickets

CREATE TABLE ct.tickets (
    tenant_id            text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    ticket_id            uuid        NOT NULL DEFAULT gen_random_uuid(),
    ticket_no            bigint      GENERATED ALWAYS AS IDENTITY,
    title                text        NOT NULL CHECK (length(title) BETWEEN 3 AND 200),
    description          text        NOT NULL DEFAULT '' CHECK (length(description) <= 5000),
    kind                 text        NOT NULL CHECK (kind IN ('general', 'action', 'anomaly')),
    priority             text        NOT NULL CHECK (priority IN ('p1', 'p2', 'p3', 'p4')),
    status               text        NOT NULL DEFAULT 'open'
                                     CHECK (status IN ('open', 'in_progress', 'resolved', 'closed', 'cancelled', 'rolled_back')),
    assignee_id          uuid,
    action_id            uuid,
    anomaly_id           uuid,
    created_by           uuid        NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    response_due_at      timestamptz NOT NULL,
    resolve_due_at       timestamptz NOT NULL,
    first_response_at    timestamptz,
    resolved_at          timestamptz,
    closed_at            timestamptz,
    response_breached    boolean     NOT NULL DEFAULT false,
    resolve_breached     boolean     NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id, ticket_id),
    FOREIGN KEY (tenant_id, assignee_id) REFERENCES ct.users (tenant_id, user_id),
    FOREIGN KEY (tenant_id, action_id) REFERENCES ct.actions (tenant_id, action_id),
    FOREIGN KEY (tenant_id, anomaly_id) REFERENCES ct.anomalies (tenant_id, anomaly_id),
    CHECK ((kind = 'action') = (action_id IS NOT NULL)),
    CHECK ((kind = 'anomaly') = (anomaly_id IS NOT NULL))
);
CREATE INDEX tickets_open ON ct.tickets (tenant_id, status, resolve_due_at);
-- One open ticket per action.
CREATE UNIQUE INDEX tickets_one_per_action ON ct.tickets (tenant_id, action_id)
    WHERE action_id IS NOT NULL AND status NOT IN ('closed', 'cancelled', 'rolled_back');

CREATE TABLE ct.ticket_checklist (
    tenant_id text        NOT NULL DEFAULT ct.current_tenant_id(),
    ticket_id uuid        NOT NULL,
    item_no   integer     NOT NULL CHECK (item_no BETWEEN 1 AND 20),
    text      text        NOT NULL CHECK (length(text) BETWEEN 1 AND 300),
    done_by   uuid,
    done_at   timestamptz,
    PRIMARY KEY (tenant_id, ticket_id, item_no),
    FOREIGN KEY (tenant_id, ticket_id) REFERENCES ct.tickets (tenant_id, ticket_id) ON DELETE CASCADE,
    CHECK ((done_by IS NULL) = (done_at IS NULL))
);

-- The ticket's timeline: status changes, comments, checklist, follow-ups.
CREATE TABLE ct.ticket_events (
    tenant_id  text        NOT NULL DEFAULT ct.current_tenant_id(),
    event_id   uuid        NOT NULL DEFAULT gen_random_uuid(),
    ticket_id  uuid        NOT NULL,
    kind       text        NOT NULL CHECK (kind IN ('created', 'status', 'assigned', 'comment', 'checklist', 'follow_up', 'sla_breached')),
    actor_id   uuid,       -- NULL: the system
    body       text        NOT NULL DEFAULT '' CHECK (length(body) <= 5000),
    data       jsonb       NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, event_id),
    FOREIGN KEY (tenant_id, ticket_id) REFERENCES ct.tickets (tenant_id, ticket_id) ON DELETE CASCADE
);
CREATE INDEX ticket_events_ticket ON ct.ticket_events (tenant_id, ticket_id, created_at);

-- Checks of the result after D+1, D+7 and D+30 for tickets of actions.
CREATE TABLE ct.ticket_followups (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id(),
    ticket_id   uuid        NOT NULL,
    day         integer     NOT NULL CHECK (day IN (1, 7, 30)),
    due_at      timestamptz NOT NULL,
    status      text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'cancelled')),
    observed    jsonb       NOT NULL DEFAULT '{}',
    checked_at  timestamptz,
    PRIMARY KEY (tenant_id, ticket_id, day),
    FOREIGN KEY (tenant_id, ticket_id) REFERENCES ct.tickets (tenant_id, ticket_id) ON DELETE CASCADE
);
CREATE INDEX ticket_followups_due ON ct.ticket_followups (tenant_id, due_at) WHERE status = 'pending';

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['cost_centers', 'cost_center_mappings', 'invoices', 'periods', 'period_versions', 'adjustments',
                             'period_version_lines', 'reports', 'report_files', 'tickets', 'ticket_checklist', 'ticket_events',
                             'ticket_followups']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE, DELETE ON ct.cost_centers, ct.cost_center_mappings, ct.invoices, ct.reports, ct.report_files,
    ct.tickets, ct.ticket_checklist, ct.ticket_followups TO ct_app_rw;
GRANT SELECT, INSERT, UPDATE ON ct.periods, ct.period_versions TO ct_app_rw;
GRANT SELECT, INSERT, DELETE ON ct.adjustments TO ct_app_rw;
-- Versions are immutable: lines and the ticket timeline are append-only.
GRANT SELECT, INSERT ON ct.period_version_lines, ct.ticket_events TO ct_app_rw;

-- +goose Down
DROP TABLE ct.ticket_followups;
DROP TABLE ct.ticket_events;
DROP TABLE ct.ticket_checklist;
DROP TABLE ct.tickets;
DROP TABLE ct.report_files;
DROP TABLE ct.reports;
DROP TABLE ct.period_version_lines;
DROP TABLE ct.adjustments;
DROP TABLE ct.period_versions;
DROP TABLE ct.periods;
DROP TABLE ct.invoices;
DROP TABLE ct.cost_center_mappings;
DROP TABLE ct.cost_centers;
DELETE FROM ct.approval_requests WHERE kind = 'period_version';
ALTER TABLE ct.approval_requests DROP CONSTRAINT approval_requests_kind_check;
ALTER TABLE ct.approval_requests ADD CONSTRAINT approval_requests_kind_check
    CHECK (kind IN ('role_change', 'budget_version', 'optimization_action'));
