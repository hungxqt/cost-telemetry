-- Data policy -------------------------------------------------------------------

-- name: GetTenantDataPolicy :one
SELECT * FROM ct.tenant_data_policy;

-- name: UpsertTenantDataPolicy :one
-- expected_version is the version the caller read (0: no policy yet), so
-- that two administrators cannot overwrite each other's change.
INSERT INTO ct.tenant_data_policy (allowed_providers, source_locations, processing_regions, raw_retention_days,
                                   aggregate_retention_months, ai_processing, reason, updated_by)
SELECT sqlc.arg(allowed_providers)::text[], sqlc.arg(source_locations)::text[], sqlc.arg(processing_regions)::text[],
       sqlc.arg(raw_retention_days), sqlc.arg(aggregate_retention_months), sqlc.arg(ai_processing), sqlc.arg(reason),
       sqlc.narg(updated_by)
WHERE sqlc.arg(expected_version)::integer = 0
ON CONFLICT (tenant_id) DO NOTHING
RETURNING *;

-- name: UpdateTenantDataPolicy :one
UPDATE ct.tenant_data_policy
SET allowed_providers          = sqlc.arg(allowed_providers)::text[],
    source_locations           = sqlc.arg(source_locations)::text[],
    processing_regions         = sqlc.arg(processing_regions)::text[],
    raw_retention_days         = sqlc.arg(raw_retention_days),
    aggregate_retention_months = sqlc.arg(aggregate_retention_months),
    ai_processing              = sqlc.arg(ai_processing),
    reason                     = sqlc.arg(reason),
    updated_by                 = sqlc.narg(updated_by),
    version                    = version + 1,
    updated_at                 = now()
WHERE version = sqlc.arg(expected_version)::integer
RETURNING *;

-- Retention ---------------------------------------------------------------------

-- name: DeleteMartBefore :execrows
DELETE FROM ct.mart_cost_daily WHERE billing_period < sqlc.arg(cutoff)::date;

-- name: DeleteCoverageBefore :execrows
DELETE FROM ct.source_coverage WHERE billing_period < sqlc.arg(cutoff)::date;

-- name: RecordRetentionRun :exec
INSERT INTO ct.retention_runs (run_id, raw_cutoff, aggregate_cutoff, raw_objects_deleted, gold_files_removed,
                               mart_rows_deleted, status, message)
VALUES (sqlc.arg(run_id), sqlc.arg(raw_cutoff), sqlc.arg(aggregate_cutoff), sqlc.arg(raw_objects_deleted),
        sqlc.arg(gold_files_removed), sqlc.arg(mart_rows_deleted), sqlc.arg(status), sqlc.arg(message))
ON CONFLICT (tenant_id, run_id) DO UPDATE
SET raw_objects_deleted = EXCLUDED.raw_objects_deleted,
    gold_files_removed  = EXCLUDED.gold_files_removed,
    mart_rows_deleted   = EXCLUDED.mart_rows_deleted,
    status              = EXCLUDED.status,
    message             = EXCLUDED.message,
    finished_at         = now();

-- name: LatestRetentionRun :one
SELECT * FROM ct.retention_runs ORDER BY finished_at DESC LIMIT 1;

-- Exchange rates ----------------------------------------------------------------

-- name: NextFXRateSetVersion :one
SELECT coalesce(max(version), 0)::integer + 1 AS version
FROM ct.fx_rate_sets
WHERE name = sqlc.arg(name) AND effective_date = sqlc.arg(effective_date);

-- name: CreateFXRateSet :one
INSERT INTO ct.fx_rate_sets (name, effective_date, version, source, note, created_by)
VALUES (sqlc.arg(name), sqlc.arg(effective_date), sqlc.arg(version), sqlc.arg(source), sqlc.arg(note),
        sqlc.narg(created_by))
RETURNING *;

-- name: CreateFXRate :exec
INSERT INTO ct.fx_rates (rate_set_id, from_currency, to_currency, rate)
VALUES (sqlc.arg(rate_set_id), sqlc.arg(from_currency), sqlc.arg(to_currency), sqlc.arg(rate));

-- name: ListFXRateSets :many
SELECT * FROM ct.fx_rate_sets ORDER BY effective_date DESC, name, version DESC LIMIT sqlc.arg(max_rows);

-- name: GetFXRateSet :one
SELECT * FROM ct.fx_rate_sets WHERE rate_set_id = sqlc.arg(rate_set_id);

-- name: ListFXRates :many
SELECT * FROM ct.fx_rates WHERE rate_set_id = sqlc.arg(rate_set_id) ORDER BY from_currency, to_currency;
