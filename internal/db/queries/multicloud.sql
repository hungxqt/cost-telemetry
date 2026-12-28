-- Provider configuration -----------------------------------------------------

-- name: CreateDataSourceAzure :exec
INSERT INTO ct.data_source_azure (source_id, entra_tenant_id, client_id, storage_account, container, root_path,
                                  export_name, billing_scope, reconcile, storage_region)
VALUES (sqlc.arg(source_id), sqlc.arg(entra_tenant_id), sqlc.arg(client_id), sqlc.arg(storage_account),
        sqlc.arg(container), sqlc.arg(root_path), sqlc.arg(export_name), sqlc.arg(billing_scope), sqlc.arg(reconcile),
        sqlc.narg(storage_region));

-- name: GetDataSourceAzure :one
SELECT * FROM ct.data_source_azure WHERE source_id = sqlc.arg(source_id);

-- name: CreateDataSourceGCP :exec
INSERT INTO ct.data_source_gcp (source_id, billing_account_id, project_id, dataset_id, table_id, job_project_id,
                                location, wif_provider, service_account_email, max_bytes_billed, standard_export_table)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_account_id), sqlc.arg(project_id), sqlc.arg(dataset_id),
        sqlc.arg(table_id), sqlc.arg(job_project_id), sqlc.arg(location), sqlc.arg(wif_provider),
        sqlc.narg(service_account_email), sqlc.arg(max_bytes_billed), sqlc.narg(standard_export_table));

-- name: GetDataSourceGCP :one
SELECT * FROM ct.data_source_gcp WHERE source_id = sqlc.arg(source_id);

-- name: SetDataSourceEnabled :execrows
UPDATE ct.data_sources SET enabled = sqlc.arg(enabled), updated_at = now() WHERE source_id = sqlc.arg(source_id);

-- Snapshots --------------------------------------------------------------------

-- name: UpsertSnapshot :one
-- Records a collected delivery. Collecting the same delivery again (a retry
-- or a forced reload) reuses the snapshot; a published snapshot stays
-- published until a newer one replaces it.
INSERT INTO ct.source_snapshots (source_id, billing_period, provider, source_kind, delivery_id, delivered_at,
                                 schema_version, file_format, source_rows, file_count, byte_count, files,
                                 first_run_id, run_id)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_period), sqlc.arg(provider), sqlc.arg(source_kind),
        sqlc.arg(delivery_id), sqlc.narg(delivered_at), sqlc.arg(schema_version), sqlc.arg(file_format),
        sqlc.narg(source_rows), sqlc.arg(file_count), sqlc.arg(byte_count), sqlc.arg(files), sqlc.arg(run_id),
        sqlc.arg(run_id))
ON CONFLICT (tenant_id, source_id, billing_period, delivery_id) DO UPDATE
SET delivered_at   = EXCLUDED.delivered_at,
    schema_version = EXCLUDED.schema_version,
    file_format    = EXCLUDED.file_format,
    source_rows    = EXCLUDED.source_rows,
    file_count     = EXCLUDED.file_count,
    byte_count     = EXCLUDED.byte_count,
    files          = EXCLUDED.files,
    run_id         = EXCLUDED.run_id,
    status         = CASE WHEN ct.source_snapshots.status = 'published' THEN 'published' ELSE 'collected' END,
    status_reason  = NULL,
    updated_at     = now()
RETURNING snapshot_id;

-- name: SetSnapshotNormalized :exec
UPDATE ct.source_snapshots
SET normalization_version = sqlc.arg(normalization_version), rows_read = sqlc.narg(rows_read), updated_at = now()
WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: RejectSnapshot :exec
-- A published snapshot keeps its status: its rows stay in the mart and the
-- reason is kept for the next attempt.
UPDATE ct.source_snapshots
SET status        = CASE WHEN status = 'published' THEN status ELSE 'rejected' END,
    status_reason = sqlc.arg(reason),
    updated_at    = now()
WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: PublishSnapshot :exec
UPDATE ct.source_snapshots
SET status = 'published', status_reason = NULL, published_at = now(), updated_at = now()
WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: SupersedeSnapshots :exec
UPDATE ct.source_snapshots
SET status = 'superseded', updated_at = now()
WHERE source_id = sqlc.arg(source_id) AND billing_period = sqlc.arg(billing_period)
  AND snapshot_id <> sqlc.arg(snapshot_id) AND status IN ('published', 'collected');

-- name: GetSnapshot :one
SELECT * FROM ct.source_snapshots WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: ListSnapshots :many
SELECT * FROM ct.source_snapshots
WHERE source_id = sqlc.arg(source_id)
ORDER BY billing_period DESC, created_at DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: UpsertDataQualityResult :exec
INSERT INTO ct.data_quality_results (snapshot_id, check_name, status, detail)
VALUES (sqlc.arg(snapshot_id), sqlc.arg(check_name), sqlc.arg(status), sqlc.arg(detail))
ON CONFLICT (tenant_id, snapshot_id, check_name) DO UPDATE
SET status = EXCLUDED.status, detail = EXCLUDED.detail, checked_at = now();

-- name: ListDataQualityResults :many
SELECT * FROM ct.data_quality_results WHERE snapshot_id = sqlc.arg(snapshot_id) ORDER BY check_name;

-- name: DeleteSnapshotTotals :exec
DELETE FROM ct.snapshot_totals WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: InsertSnapshotTotal :exec
INSERT INTO ct.snapshot_totals (snapshot_id, basis, period, currency, billed_cost, effective_cost, list_cost, line_items)
VALUES (sqlc.arg(snapshot_id), sqlc.arg(basis), sqlc.arg(period), sqlc.arg(currency), sqlc.arg(billed_cost),
        sqlc.arg(effective_cost), sqlc.arg(list_cost), sqlc.arg(line_items));

-- name: PublishedSnapshotTotals :many
-- Totals of the published snapshot of every billing period of a source.
SELECT t.period, t.currency, t.billed_cost, t.effective_cost, p.billing_period, p.snapshot_id::text AS snapshot_id
FROM ct.source_partitions p
JOIN ct.snapshot_totals t ON t.tenant_id = p.tenant_id AND t.snapshot_id = p.snapshot_id
WHERE p.source_id = sqlc.arg(source_id) AND p.billing_period >= sqlc.arg(from_period) AND t.basis = sqlc.arg(basis)
ORDER BY t.period, t.currency;

-- Coverage ---------------------------------------------------------------------

-- name: ListPublishedCells :many
-- Cells of a billing period that other sources have in the mart.
SELECT provider, billing_account_id, sub_account_id, source_id
FROM ct.source_coverage
WHERE billing_period = sqlc.arg(billing_period) AND source_id <> sqlc.arg(source_id) AND status = 'published'
GROUP BY provider, billing_account_id, sub_account_id, source_id;

-- name: ListScopeAuthority :many
SELECT * FROM ct.scope_authority ORDER BY provider, billing_account_id, sub_account_id;

-- name: UpsertScopeAuthority :exec
INSERT INTO ct.scope_authority (provider, billing_account_id, sub_account_id, source_id, reason, created_by)
VALUES (sqlc.arg(provider), sqlc.arg(billing_account_id), sqlc.arg(sub_account_id), sqlc.arg(source_id),
        sqlc.arg(reason), sqlc.narg(created_by))
ON CONFLICT (tenant_id, provider, billing_account_id, sub_account_id) DO UPDATE
SET source_id = EXCLUDED.source_id, reason = EXCLUDED.reason, created_by = EXCLUDED.created_by, created_at = now();

-- name: DeleteScopeAuthority :execrows
DELETE FROM ct.scope_authority
WHERE provider = sqlc.arg(provider) AND billing_account_id = sqlc.arg(billing_account_id)
  AND sub_account_id = sqlc.arg(sub_account_id);

-- name: DeleteSourceCoverage :exec
DELETE FROM ct.source_coverage WHERE source_id = sqlc.arg(source_id) AND billing_period = sqlc.arg(billing_period);

-- name: InsertSourceCoverage :exec
INSERT INTO ct.source_coverage (source_id, billing_period, provider, billing_account_id, sub_account_id, currency,
                                snapshot_id, status, owner_source_id, billed_cost, effective_cost, line_items)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_period), sqlc.arg(provider), sqlc.arg(billing_account_id),
        sqlc.arg(sub_account_id), sqlc.arg(currency), sqlc.arg(snapshot_id), sqlc.arg(status),
        sqlc.narg(owner_source_id), sqlc.arg(billed_cost), sqlc.arg(effective_cost), sqlc.arg(line_items));

-- name: ListSourceCoverage :many
SELECT * FROM ct.source_coverage
WHERE source_id = sqlc.arg(source_id) AND billing_period >= sqlc.arg(from_period)
ORDER BY billing_period DESC, provider, billing_account_id, sub_account_id, currency;

-- name: ListCoverageConflicts :many
SELECT * FROM ct.source_coverage WHERE status = 'conflict'
ORDER BY billing_period DESC, source_id, billing_account_id, sub_account_id;

-- name: MartTotalsBySnapshot :many
-- Mart rows of a published snapshot, for the internal consistency check.
SELECT currency, sum(billed_cost)::numeric AS billed_cost, count(*)::bigint AS rows
FROM ct.mart_cost_daily
WHERE source_id = sqlc.arg(source_id) AND billing_period = sqlc.arg(billing_period)
GROUP BY currency
ORDER BY currency;

-- Health -----------------------------------------------------------------------

-- name: UpsertSourceHealth :exec
INSERT INTO ct.source_health (source_id, status, reason_code, message, run_id, last_attempt_at, last_success_at,
                              consecutive_failures)
VALUES (sqlc.arg(source_id), sqlc.arg(status), sqlc.arg(reason_code), sqlc.arg(message), sqlc.narg(run_id), now(),
        CASE WHEN sqlc.arg(success)::boolean THEN now() END,
        CASE WHEN sqlc.arg(success)::boolean THEN 0 ELSE 1 END)
ON CONFLICT (tenant_id, source_id) DO UPDATE
SET status               = EXCLUDED.status,
    reason_code          = EXCLUDED.reason_code,
    message              = EXCLUDED.message,
    run_id               = EXCLUDED.run_id,
    last_attempt_at      = now(),
    last_success_at      = CASE WHEN sqlc.arg(success)::boolean THEN now() ELSE ct.source_health.last_success_at END,
    consecutive_failures = CASE WHEN sqlc.arg(success)::boolean THEN 0 ELSE ct.source_health.consecutive_failures + 1 END;

-- name: ListSourceHealth :many
SELECT * FROM ct.source_health ORDER BY source_id;

-- name: SourceDataThrough :many
SELECT source_id, max(usage_date)::date AS data_through
FROM ct.mart_cost_daily
GROUP BY source_id;

-- Reconciliation status ----------------------------------------------------------

-- name: UpsertReconciliationStatus :exec
INSERT INTO ct.source_reconciliation_status (source_id, reference, assurance, status, message, run_id)
VALUES (sqlc.arg(source_id), sqlc.arg(reference), sqlc.arg(assurance), sqlc.arg(status), sqlc.arg(message),
        sqlc.narg(run_id))
ON CONFLICT (tenant_id, source_id, reference) DO UPDATE
SET assurance = EXCLUDED.assurance, status = EXCLUDED.status, message = EXCLUDED.message, run_id = EXCLUDED.run_id,
    checked_at = now();

-- name: ListReconciliationStatus :many
SELECT * FROM ct.source_reconciliation_status ORDER BY source_id, reference;

-- Lineage ------------------------------------------------------------------------

-- name: MartLineage :many
-- The snapshots behind the mart rows of a date range.
SELECT m.source_id, m.provider, m.billing_period, coalesce(m.snapshot_id::text, '')::text AS snapshot_id, s.delivery_id, s.schema_version,
       s.normalization_version, s.run_id, s.published_at, sum(m.line_items)::bigint AS line_items
FROM ct.mart_cost_daily m
LEFT JOIN ct.source_snapshots s ON s.tenant_id = m.tenant_id AND s.snapshot_id = m.snapshot_id
WHERE m.usage_date >= sqlc.arg(start_date) AND m.usage_date < sqlc.arg(end_date)
GROUP BY m.source_id, m.provider, m.billing_period, m.snapshot_id, s.delivery_id, s.schema_version,
         s.normalization_version, s.run_id, s.published_at
ORDER BY m.billing_period DESC, m.source_id;

-- Reloads ------------------------------------------------------------------------

-- name: CreateReloadRequest :one
INSERT INTO ct.reload_requests (source_id, billing_period, reason, requested_by)
VALUES (sqlc.arg(source_id), sqlc.narg(billing_period), sqlc.arg(reason), sqlc.narg(requested_by))
RETURNING request_id;

-- name: ListPendingReloads :many
SELECT * FROM ct.reload_requests WHERE consumed_at IS NULL ORDER BY requested_at;

-- name: ConsumeReloads :exec
UPDATE ct.reload_requests SET consumed_by = sqlc.arg(run_id), consumed_at = now()
WHERE consumed_at IS NULL AND request_id = ANY (sqlc.arg(request_ids)::uuid[]);