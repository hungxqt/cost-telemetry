-- Phase 1: cost data sources, ingest runs, per-tenant pipeline lease, the
-- PostgreSQL job queue (ADR-0003), the daily cost mart (ADR-0002) and the
-- reconciliation against Cost Explorer.
--
-- Every table is tenant-scoped with forced row level security. The application
-- role gets DML only; COPY FROM is not allowed under RLS, so bulk loads go
-- through a temporary table and INSERT ... SELECT (see internal/cost).

-- +goose Up

-- An AWS Data Exports (CUR 2.0, Parquet) export the tenant reads costs from.
CREATE TABLE ct.data_sources (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    source_id    text        NOT NULL CHECK (source_id ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
    kind         text        NOT NULL CHECK (kind IN ('aws_cur2')),
    display_name text        NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    -- s3://<bucket>/<prefix>/<export-name>, or file:///<path>/<export-name> in local development only.
    export_uri   text        NOT NULL CHECK (export_uri ~ '^(s3|file)://[^[:space:]]+$' AND length(export_uri) <= 1024),
    -- Read-only role in the customer account; NULL only for file:// sources.
    -- PostgreSQL regular expressions allow at most 255 repetitions, so lengths are separate checks.
    role_arn     text        CHECK (role_arn IS NULL OR (role_arn ~ '^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$' AND length(role_arn) <= 2048)),
    external_id  text        NOT NULL CHECK (external_id ~ '^[A-Za-z0-9+=,.@:/-]+$' AND length(external_id) BETWEEN 16 AND 1224),
    bucket_region text       CHECK (bucket_region IS NULL OR bucket_region ~ '^[a-z]{2}(-[a-z]+)+-[0-9]$'),
    enabled      boolean     NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source_id),
    CHECK (export_uri LIKE 'file://%' OR role_arn IS NOT NULL)
);
COMMENT ON TABLE ct.data_sources IS 'Cost data sources (Data Exports CUR 2.0) of a tenant.';

-- Last processed delivery of each billing period. Updated in the same
-- transaction as the mart, so a failed run is retried by the next one.
CREATE TABLE ct.source_partitions (
    tenant_id      text        NOT NULL DEFAULT ct.current_tenant_id(),
    source_id      text        NOT NULL,
    billing_period date        NOT NULL CHECK (extract(day FROM billing_period) = 1),
    execution_id   text        NOT NULL CHECK (length(execution_id) BETWEEN 1 AND 256),
    row_count      bigint      NOT NULL CHECK (row_count >= 0),
    run_id         text        NOT NULL,
    processed_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source_id, billing_period),
    FOREIGN KEY (tenant_id, source_id) REFERENCES ct.data_sources (tenant_id, source_id) ON DELETE CASCADE
);

-- One pipeline run (collect -> transform -> mart -> reconcile). state holds
-- what each step hands to the next, so every step can run as its own task.
CREATE TABLE ct.ingest_runs (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    run_id      text        NOT NULL CHECK (run_id ~ '^[A-Za-z0-9_-]{1,80}$'),
    trigger     text        NOT NULL CHECK (trigger IN ('schedule', 'manual', 'cli')),
    status      text        NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed')),
    step        text        NOT NULL DEFAULT 'collect' CHECK (step IN ('collect', 'transform', 'mart', 'reconcile', 'done')),
    state       jsonb       NOT NULL DEFAULT '{}',
    error       text        CHECK (length(error) <= 4000),
    started_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    PRIMARY KEY (tenant_id, run_id)
);
CREATE INDEX ingest_runs_recent ON ct.ingest_runs (tenant_id, started_at DESC);

-- Named leases per tenant. The pipeline holds "pipeline" so that only one run
-- writes a tenant's lake and mart at a time (ADR-0003 §6).
CREATE TABLE ct.tenant_leases (
    tenant_id   text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    name        text        NOT NULL CHECK (name ~ '^[a-z][a-z0-9_.]{0,63}$'),
    holder      text        NOT NULL CHECK (length(holder) BETWEEN 1 AND 200),
    lease_until timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, name)
);

-- Job queue (ADR-0003). Workers claim with FOR UPDATE SKIP LOCKED in the
-- tenant's context; an expired lease makes the job claimable again.
CREATE TABLE ct.jobs (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    job_id       uuid        NOT NULL DEFAULT gen_random_uuid(),
    kind         text        NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$'),
    payload      jsonb       NOT NULL DEFAULT '{}',
    status       text        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'succeeded', 'dead', 'cancelled')),
    attempts     integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer     NOT NULL DEFAULT 5 CHECK (max_attempts BETWEEN 1 AND 50),
    run_after    timestamptz NOT NULL DEFAULT now(),
    lease_owner  text,
    lease_until  timestamptz,
    dedupe_key   text        CHECK (length(dedupe_key) <= 200),
    last_error   text        CHECK (length(last_error) <= 4000),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz,
    PRIMARY KEY (tenant_id, job_id),
    CHECK ((status = 'running') = (lease_owner IS NOT NULL AND lease_until IS NOT NULL))
);
CREATE INDEX jobs_ready ON ct.jobs (tenant_id, run_after) WHERE status = 'queued';
CREATE INDEX jobs_leased ON ct.jobs (tenant_id, lease_until) WHERE status = 'running';
-- At most one pending job per (kind, dedupe_key).
CREATE UNIQUE INDEX jobs_dedupe ON ct.jobs (tenant_id, kind, dedupe_key)
    WHERE dedupe_key IS NOT NULL AND status IN ('queued', 'running');

-- Daily cost mart built from gold FOCUS rows (ADR-0002). A billing period of
-- a source is replaced in one transaction, so readers never see a mix.
CREATE TABLE ct.mart_cost_daily (
    tenant_id          text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    source_id          text           NOT NULL,
    billing_period     date           NOT NULL,
    usage_date         date           NOT NULL,
    billing_account_id text           NOT NULL,
    sub_account_id     text           NOT NULL,
    sub_account_name   text           NOT NULL,
    service_code       text           NOT NULL,
    service_name       text           NOT NULL,
    region_id          text           NOT NULL,
    charge_category    text           NOT NULL,
    usage_type         text           NOT NULL,
    allocation_tags    jsonb          NOT NULL DEFAULT '{}',
    currency           text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    billed_cost        numeric(38,10) NOT NULL,
    effective_cost     numeric(38,10) NOT NULL,
    list_cost          numeric(38,10) NOT NULL,
    line_items         bigint         NOT NULL CHECK (line_items > 0),
    run_id             text           NOT NULL,
    FOREIGN KEY (tenant_id, source_id) REFERENCES ct.data_sources (tenant_id, source_id) ON DELETE CASCADE
);
CREATE INDEX mart_cost_daily_date ON ct.mart_cost_daily (tenant_id, usage_date);
CREATE INDEX mart_cost_daily_period ON ct.mart_cost_daily (tenant_id, source_id, billing_period);

-- Monthly comparison of the mart with an independent reference (Cost Explorer).
CREATE TABLE ct.cost_reconciliation (
    tenant_id        text           NOT NULL DEFAULT ct.current_tenant_id(),
    source_id        text           NOT NULL,
    billing_period   date           NOT NULL,
    currency         text           NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    reference        text           NOT NULL CHECK (reference IN ('cost_explorer')),
    reference_amount numeric(38,10) NOT NULL,
    mart_amount      numeric(38,10) NOT NULL,
    difference       numeric(38,10) NOT NULL,
    -- |difference| / |reference_amount|; NULL when the reference is zero.
    difference_ratio numeric(38,10),
    within_tolerance boolean        NOT NULL,
    run_id           text           NOT NULL,
    checked_at       timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, source_id, billing_period, currency, reference),
    FOREIGN KEY (tenant_id, source_id) REFERENCES ct.data_sources (tenant_id, source_id) ON DELETE CASCADE
);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['data_sources', 'source_partitions', 'ingest_runs', 'tenant_leases',
                             'jobs', 'mart_cost_daily', 'cost_reconciliation']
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
DROP TABLE ct.cost_reconciliation;
DROP TABLE ct.mart_cost_daily;
DROP TABLE ct.jobs;
DROP TABLE ct.tenant_leases;
DROP TABLE ct.ingest_runs;
DROP TABLE ct.source_partitions;
DROP TABLE ct.data_sources;
