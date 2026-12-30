-- A Google Cloud source in a cell on GCP (ADR-0016) is read with the cell's
-- ingest service account, directly or by impersonating service_account_email,
-- so it has no workload identity provider. An empty wif_provider means that;
-- a cell on AWS reports such a source as not configured.

-- +goose Up

ALTER TABLE ct.data_source_gcp DROP CONSTRAINT data_source_gcp_wif_provider_check;
ALTER TABLE ct.data_source_gcp ADD CONSTRAINT data_source_gcp_wif_provider_check CHECK (
    wif_provider = ''
    OR wif_provider ~ '^//iam\.googleapis\.com/projects/[0-9]{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$');

-- +goose Down

ALTER TABLE ct.data_source_gcp DROP CONSTRAINT data_source_gcp_wif_provider_check;
ALTER TABLE ct.data_source_gcp ADD CONSTRAINT data_source_gcp_wif_provider_check CHECK (
    wif_provider ~ '^//iam\.googleapis\.com/projects/[0-9]{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$');