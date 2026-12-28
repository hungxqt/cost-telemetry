-- Data governance and currency conversion (ADR-0014, phase 5).
--
-- tenant_data_policy says which data providers' cost data may be copied into
-- this cell, where the source data may be, where the cell may process it,
-- how long raw and aggregate data are kept, and whether the assistant may
-- send cost data to the model. A tenant without a row has the defaults:
-- only AWS data, no location restriction, raw files for 400 days, aggregates
-- for 37 months, assistant allowed. Copying Azure or Google Cloud data out of
-- that cloud is denied until the tenant allows it.
--
-- fx_rate_sets and fx_rates hold exchange rates that the tenant supplies.
-- They are immutable for the application: a correction is a new version.
-- Conversion never changes stored amounts; it is computed when read.

-- +goose Up

CREATE TABLE ct.tenant_data_policy (
    tenant_id                  text        NOT NULL DEFAULT ct.current_tenant_id() PRIMARY KEY
        REFERENCES ct.tenants (tenant_id),
    allowed_providers          text[]      NOT NULL DEFAULT '{aws}'
        CHECK (allowed_providers <@ ARRAY['aws', 'azure', 'gcp']::text[]),
    -- Locations of the source data (AWS bucket region, Azure storage region,
    -- BigQuery dataset location), lowercase; empty: any location.
    source_locations           text[]      NOT NULL DEFAULT '{}' CHECK (cardinality(source_locations) <= 50),
    -- AWS regions where this cell may process the tenant's data; empty: any.
    processing_regions         text[]      NOT NULL DEFAULT '{}' CHECK (cardinality(processing_regions) <= 20),
    raw_retention_days         integer     NOT NULL DEFAULT 400 CHECK (raw_retention_days BETWEEN 30 AND 3650),
    -- At least the collection look-back (13 months), so that a deleted
    -- period is never collected again.
    aggregate_retention_months integer     NOT NULL DEFAULT 37 CHECK (aggregate_retention_months BETWEEN 13 AND 120),
    ai_processing              boolean     NOT NULL DEFAULT true,
    version                    integer     NOT NULL DEFAULT 1 CHECK (version >= 1),
    reason                     text        NOT NULL CHECK (length(reason) BETWEEN 3 AND 1000),
    updated_by                 uuid,
    updated_at                 timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE ct.tenant_data_policy IS
    'Data residency, cross-cloud transfer, retention and AI processing policy of a tenant; changes are audited.';

-- The region of an Azure export's storage account, declared by the customer
-- (the read-only identity cannot read the account's properties).
ALTER TABLE ct.data_source_azure
    ADD COLUMN storage_region text CHECK (storage_region ~ '^[a-z0-9]{2,40}$');

-- Outcome of the latest retention pass of each tenant.
CREATE TABLE ct.retention_runs (
    tenant_id           text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    run_id              text        NOT NULL,
    raw_cutoff          date        NOT NULL,
    aggregate_cutoff    date        NOT NULL,
    raw_objects_deleted integer     NOT NULL DEFAULT 0 CHECK (raw_objects_deleted >= 0),
    gold_files_removed  integer     NOT NULL DEFAULT 0 CHECK (gold_files_removed >= 0),
    mart_rows_deleted   bigint      NOT NULL DEFAULT 0 CHECK (mart_rows_deleted >= 0),
    status              text        NOT NULL CHECK (status IN ('succeeded', 'failed')),
    message             text        NOT NULL DEFAULT '' CHECK (length(message) <= 2000),
    finished_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, run_id)
);

-- ---------------------------------------------------------------- FX

CREATE TABLE ct.fx_rate_sets (
    tenant_id      text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    rate_set_id    uuid        NOT NULL DEFAULT gen_random_uuid(),
    -- A series of rate sets, for example "treasury-month-end".
    name           text        NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_.-]{0,63}$'),
    effective_date date        NOT NULL,
    version        integer     NOT NULL CHECK (version >= 1),
    -- Where the rates come from, for example a treasury publication.
    source         text        NOT NULL CHECK (length(source) BETWEEN 2 AND 200),
    note           text        NOT NULL DEFAULT '' CHECK (length(note) <= 1000),
    created_by     uuid,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, rate_set_id),
    UNIQUE (tenant_id, name, effective_date, version)
);

CREATE TABLE ct.fx_rates (
    tenant_id     text            NOT NULL DEFAULT ct.current_tenant_id(),
    rate_set_id   uuid            NOT NULL,
    from_currency text            NOT NULL CHECK (from_currency ~ '^[A-Z]{3}$'),
    to_currency   text            NOT NULL CHECK (to_currency ~ '^[A-Z]{3}$'),
    -- Units of to_currency for one unit of from_currency.
    rate          numeric(38, 18) NOT NULL CHECK (rate > 0),
    PRIMARY KEY (tenant_id, rate_set_id, from_currency, to_currency),
    CHECK (from_currency <> to_currency),
    FOREIGN KEY (tenant_id, rate_set_id) REFERENCES ct.fx_rate_sets (tenant_id, rate_set_id)
);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['tenant_data_policy', 'retention_runs', 'fx_rate_sets', 'fx_rates']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE ON ct.tenant_data_policy TO ct_app_rw;
GRANT SELECT, INSERT, UPDATE ON ct.retention_runs TO ct_app_rw;
-- Rates are never changed or deleted by the application.
GRANT SELECT, INSERT ON ct.fx_rate_sets, ct.fx_rates TO ct_app_rw;

-- +goose Down

DROP TABLE ct.fx_rates;
DROP TABLE ct.fx_rate_sets;
DROP TABLE ct.retention_runs;
ALTER TABLE ct.data_source_azure DROP COLUMN storage_region;
DROP TABLE ct.tenant_data_policy;
