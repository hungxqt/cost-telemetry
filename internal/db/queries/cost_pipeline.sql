-- Data sources -------------------------------------------------------------

-- name: CreateDataSource :one
INSERT INTO ct.data_sources (source_id, kind, provider, display_name, export_uri, role_arn, external_id, bucket_region,
                             federation_audience, location_key, scope_type, scope_id)
VALUES (sqlc.arg(source_id), sqlc.arg(kind), sqlc.arg(provider), sqlc.arg(display_name), sqlc.arg(export_uri),
        sqlc.narg(role_arn), sqlc.narg(external_id), sqlc.narg(bucket_region), sqlc.narg(federation_audience),
        sqlc.narg(location_key), sqlc.arg(scope_type), sqlc.arg(scope_id))
RETURNING *;

-- name: GetDataSource :one
SELECT * FROM ct.data_sources WHERE source_id = sqlc.arg(source_id);

-- name: ListDataSources :many
SELECT * FROM ct.data_sources ORDER BY source_id;

-- name: ListEnabledDataSources :many
SELECT * FROM ct.data_sources WHERE enabled ORDER BY source_id;

-- name: ListSourcePartitions :many
SELECT * FROM ct.source_partitions WHERE source_id = sqlc.arg(source_id) ORDER BY billing_period;

-- name: UpsertSourcePartition :exec
INSERT INTO ct.source_partitions (source_id, billing_period, execution_id, row_count, run_id, snapshot_id)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_period), sqlc.arg(execution_id), sqlc.arg(row_count), sqlc.arg(run_id),
        sqlc.narg(snapshot_id))
ON CONFLICT (tenant_id, source_id, billing_period) DO UPDATE
SET execution_id = EXCLUDED.execution_id,
    row_count    = EXCLUDED.row_count,
    run_id       = EXCLUDED.run_id,
    snapshot_id  = EXCLUDED.snapshot_id,
    processed_at = now();

-- Ingest runs --------------------------------------------------------------

-- name: CreateIngestRun :one
INSERT INTO ct.ingest_runs (run_id, trigger) VALUES (sqlc.arg(run_id), sqlc.arg(trigger))
ON CONFLICT (tenant_id, run_id) DO NOTHING
RETURNING *;

-- name: GetIngestRun :one
SELECT * FROM ct.ingest_runs WHERE run_id = sqlc.arg(run_id);

-- name: UpdateIngestRunStep :exec
UPDATE ct.ingest_runs
SET step = sqlc.arg(step), state = sqlc.arg(state), updated_at = now()
WHERE run_id = sqlc.arg(run_id) AND status = 'running';

-- name: FinishIngestRun :exec
UPDATE ct.ingest_runs
SET status = sqlc.arg(status), error = sqlc.narg(error), step = CASE WHEN sqlc.arg(status) IN ('succeeded', 'partial') THEN 'done' ELSE step END,
    updated_at = now(), finished_at = now()
WHERE run_id = sqlc.arg(run_id);

-- name: ListIngestRuns :many
SELECT * FROM ct.ingest_runs ORDER BY started_at DESC LIMIT sqlc.arg(max_rows)::int;

-- name: LatestSucceededIngestRun :one
SELECT * FROM ct.ingest_runs WHERE status = 'succeeded' ORDER BY finished_at DESC LIMIT 1;

-- Leases -------------------------------------------------------------------

-- name: AcquireLease :one
-- Returns a row only when the caller now holds the lease: it was free,
-- expired, or already held by the same holder.
INSERT INTO ct.tenant_leases (name, holder, lease_until)
VALUES (sqlc.arg(name), sqlc.arg(holder), now() + make_interval(secs => sqlc.arg(lease_seconds)::int))
ON CONFLICT (tenant_id, name) DO UPDATE
SET holder = EXCLUDED.holder, lease_until = EXCLUDED.lease_until
WHERE ct.tenant_leases.lease_until < now() OR ct.tenant_leases.holder = EXCLUDED.holder
RETURNING holder, lease_until;

-- name: ReleaseLease :exec
DELETE FROM ct.tenant_leases WHERE name = sqlc.arg(name) AND holder = sqlc.arg(holder);

-- Jobs ---------------------------------------------------------------------

-- name: EnqueueJob :one
INSERT INTO ct.jobs (kind, payload, max_attempts, run_after, dedupe_key)
VALUES (sqlc.arg(kind), sqlc.arg(payload), sqlc.arg(max_attempts),
        now() + make_interval(secs => sqlc.arg(delay_seconds)::int), sqlc.narg(dedupe_key))
ON CONFLICT (tenant_id, kind, dedupe_key) WHERE dedupe_key IS NOT NULL AND status IN ('queued', 'running')
DO NOTHING
RETURNING job_id;

-- name: GetJob :one
SELECT * FROM ct.jobs WHERE job_id = sqlc.arg(job_id);

-- name: FindPendingJob :one
SELECT job_id FROM ct.jobs
WHERE kind = sqlc.arg(kind) AND dedupe_key = sqlc.arg(dedupe_key) AND status IN ('queued', 'running');

-- name: KillExhaustedJobs :execrows
UPDATE ct.jobs
SET status = 'dead', lease_owner = NULL, lease_until = NULL, updated_at = now(), finished_at = now(),
    last_error = 'lease expired during the last allowed attempt'
WHERE status = 'running' AND lease_until < now() AND attempts >= max_attempts;

-- name: ClaimJobs :many
WITH next AS (
    SELECT j.tenant_id, j.job_id
    FROM ct.jobs j
    WHERE j.kind = ANY (sqlc.arg(kinds)::text[])
      AND ((j.status = 'queued' AND j.run_after <= now())
        OR (j.status = 'running' AND j.lease_until < now() AND j.attempts < j.max_attempts))
    ORDER BY j.run_after
    LIMIT sqlc.arg(max_jobs)::int
    FOR UPDATE SKIP LOCKED
)
UPDATE ct.jobs AS u
SET status      = 'running',
    attempts    = u.attempts + 1,
    lease_owner = sqlc.arg(owner)::text,
    lease_until = now() + make_interval(secs => sqlc.arg(lease_seconds)::int),
    updated_at  = now()
FROM next
WHERE u.tenant_id = next.tenant_id AND u.job_id = next.job_id
RETURNING u.job_id, u.kind, u.payload, u.attempts, u.max_attempts;

-- name: ExtendJobLease :execrows
UPDATE ct.jobs
SET lease_until = now() + make_interval(secs => sqlc.arg(lease_seconds)::int), updated_at = now()
WHERE job_id = sqlc.arg(job_id) AND lease_owner = sqlc.arg(owner)::text AND status = 'running';

-- name: CompleteJob :execrows
UPDATE ct.jobs
SET status = 'succeeded', lease_owner = NULL, lease_until = NULL, last_error = NULL,
    updated_at = now(), finished_at = now()
WHERE job_id = sqlc.arg(job_id) AND lease_owner = sqlc.arg(owner)::text AND status = 'running';

-- name: FailJob :one
-- Requeues the job after retry_after_seconds, or marks it dead when attempts
-- are exhausted or the error is permanent.
UPDATE ct.jobs
SET status      = CASE WHEN attempts >= max_attempts OR sqlc.arg(permanent)::boolean THEN 'dead' ELSE 'queued' END,
    finished_at = CASE WHEN attempts >= max_attempts OR sqlc.arg(permanent)::boolean THEN now() END,
    run_after   = now() + make_interval(secs => sqlc.arg(retry_after_seconds)::int),
    last_error  = sqlc.arg(error)::text,
    lease_owner = NULL,
    lease_until = NULL,
    updated_at  = now()
WHERE job_id = sqlc.arg(job_id) AND lease_owner = sqlc.arg(owner)::text AND status = 'running'
RETURNING status;

-- Reconciliation -----------------------------------------------------------

-- name: UpsertReconciliation :exec
INSERT INTO ct.cost_reconciliation (source_id, billing_period, currency, reference, reference_amount,
                                    mart_amount, difference, difference_ratio, within_tolerance, run_id,
                                    assurance, period_basis, cost_basis, tolerance_ratio, tolerance_amount)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_period), sqlc.arg(currency), sqlc.arg(reference),
        sqlc.arg(reference_amount), sqlc.arg(mart_amount), sqlc.arg(difference), sqlc.narg(difference_ratio),
        sqlc.arg(within_tolerance), sqlc.arg(run_id), sqlc.arg(assurance), sqlc.arg(period_basis),
        sqlc.arg(cost_basis), sqlc.narg(tolerance_ratio), sqlc.narg(tolerance_amount))
ON CONFLICT (tenant_id, source_id, billing_period, currency, reference) DO UPDATE
SET reference_amount = EXCLUDED.reference_amount,
    mart_amount      = EXCLUDED.mart_amount,
    difference       = EXCLUDED.difference,
    difference_ratio = EXCLUDED.difference_ratio,
    within_tolerance = EXCLUDED.within_tolerance,
    run_id           = EXCLUDED.run_id,
    assurance        = EXCLUDED.assurance,
    period_basis     = EXCLUDED.period_basis,
    cost_basis       = EXCLUDED.cost_basis,
    tolerance_ratio  = EXCLUDED.tolerance_ratio,
    tolerance_amount = EXCLUDED.tolerance_amount,
    checked_at       = now();

-- name: ListReconciliation :many
SELECT * FROM ct.cost_reconciliation
WHERE billing_period >= sqlc.arg(from_period)
ORDER BY billing_period DESC, source_id, currency;

-- name: MartTotalsByPeriod :many
SELECT source_id, billing_period, currency, sum(billed_cost)::numeric AS billed_cost
FROM ct.mart_cost_daily
WHERE source_id = sqlc.arg(source_id) AND billing_period >= sqlc.arg(from_period)
GROUP BY source_id, billing_period, currency
ORDER BY billing_period;
