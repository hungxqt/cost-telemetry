-- Multi-cloud FinOps features (ADR-0014): anomalies per data provider with
-- one alert per anomaly when several detectors see it, and optimization
-- findings from Azure Advisor and Google Cloud Recommender.
--
-- Existing anomalies and findings come from AWS data and keep their values.

-- +goose Up

-- ---------------------------------------------------------------- anomalies

ALTER TABLE ct.anomalies
    ADD COLUMN provider text NOT NULL DEFAULT 'aws' CHECK (provider IN ('aws', 'azure', 'gcp')),
    -- Set when another detector already reported the same anomaly (same
    -- provider, value, day and currency): no second alert is sent.
    ADD COLUMN duplicate_of uuid;
ALTER TABLE ct.anomalies ADD CONSTRAINT anomalies_duplicate_fk
    FOREIGN KEY (tenant_id, duplicate_of) REFERENCES ct.anomalies (tenant_id, anomaly_id) ON DELETE SET NULL (duplicate_of);
ALTER TABLE ct.anomalies DROP CONSTRAINT anomalies_tenant_id_source_source_key_dimension_value_usage_key;
ALTER TABLE ct.anomalies ADD CONSTRAINT anomalies_natural_key
    UNIQUE (tenant_id, source, source_key, provider, dimension_value, usage_date, currency);
CREATE INDEX anomalies_same_day ON ct.anomalies (tenant_id, provider, usage_date, currency, dimension_value)
    WHERE duplicate_of IS NULL;

-- ---------------------------------------------------------------- findings

ALTER TABLE ct.findings DROP CONSTRAINT findings_source_check;
ALTER TABLE ct.findings ADD CONSTRAINT findings_source_check
    CHECK (source IN ('aws_coh', 'azure_advisor', 'gcp_recommender'));
ALTER TABLE ct.findings DROP CONSTRAINT findings_account_id_check;
-- AWS account IDs, Azure subscription IDs and GCP project IDs.
ALTER TABLE ct.findings ADD CONSTRAINT findings_account_id_check
    CHECK (length(account_id) BETWEEN 1 AND 256 AND account_id !~ '[[:space:]]');
ALTER TABLE ct.findings DROP CONSTRAINT findings_region_check;
ALTER TABLE ct.findings ADD CONSTRAINT findings_region_check CHECK (length(region) <= 64);
ALTER TABLE ct.findings ADD COLUMN provider text NOT NULL DEFAULT 'aws' CHECK (provider IN ('aws', 'azure', 'gcp'));
ALTER TABLE ct.findings ADD CONSTRAINT findings_source_provider CHECK (
    (source = 'aws_coh' AND provider = 'aws') OR
    (source = 'azure_advisor' AND provider = 'azure') OR
    (source = 'gcp_recommender' AND provider = 'gcp'));
ALTER TABLE ct.findings ADD CONSTRAINT findings_source_provider_fk
    FOREIGN KEY (tenant_id, source_id, provider) REFERENCES ct.data_sources (tenant_id, source_id, provider)
    ON DELETE CASCADE NOT VALID;
ALTER TABLE ct.findings VALIDATE CONSTRAINT findings_source_provider_fk;

-- +goose Down

ALTER TABLE ct.findings DROP CONSTRAINT findings_source_provider_fk;
ALTER TABLE ct.findings DROP CONSTRAINT findings_source_provider;
ALTER TABLE ct.findings DROP COLUMN provider;
ALTER TABLE ct.findings DROP CONSTRAINT findings_region_check;
ALTER TABLE ct.findings ADD CONSTRAINT findings_region_check CHECK (length(region) <= 32);
ALTER TABLE ct.findings DROP CONSTRAINT findings_account_id_check;
ALTER TABLE ct.findings ADD CONSTRAINT findings_account_id_check CHECK (account_id ~ '^[0-9]{12}$');
ALTER TABLE ct.findings DROP CONSTRAINT findings_source_check;
ALTER TABLE ct.findings ADD CONSTRAINT findings_source_check CHECK (source IN ('aws_coh'));
DROP INDEX ct.anomalies_same_day;
ALTER TABLE ct.anomalies DROP CONSTRAINT anomalies_natural_key;
ALTER TABLE ct.anomalies ADD CONSTRAINT anomalies_tenant_id_source_source_key_dimension_value_usage_key
    UNIQUE (tenant_id, source, source_key, dimension_value, usage_date, currency);
ALTER TABLE ct.anomalies DROP CONSTRAINT anomalies_duplicate_fk;
ALTER TABLE ct.anomalies DROP COLUMN duplicate_of, DROP COLUMN provider;
