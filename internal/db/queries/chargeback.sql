-- name: ListCostCenters :many
SELECT * FROM ct.cost_centers ORDER BY cost_center_id;

-- name: UpsertCostCenter :one
INSERT INTO ct.cost_centers (cost_center_id, name, gl_account, active)
VALUES (sqlc.arg(cost_center_id), sqlc.arg(name), sqlc.arg(gl_account), sqlc.arg(active))
ON CONFLICT (tenant_id, cost_center_id) DO UPDATE
SET name = EXCLUDED.name, gl_account = EXCLUDED.gl_account, active = EXCLUDED.active, updated_at = now()
RETURNING *;

-- name: ListCostCenterMappings :many
SELECT value, cost_center_id FROM ct.cost_center_mappings ORDER BY value;

-- name: DeleteCostCenterMappings :exec
DELETE FROM ct.cost_center_mappings WHERE true;

-- name: InsertCostCenterMapping :exec
INSERT INTO ct.cost_center_mappings (value, cost_center_id) VALUES (sqlc.arg(value), sqlc.arg(cost_center_id));

-- name: UpsertInvoice :exec
INSERT INTO ct.invoices (source_id, billing_period, invoice_ref, currency, amount, entered_by)
VALUES (sqlc.arg(source_id), sqlc.arg(billing_period), sqlc.arg(invoice_ref), sqlc.arg(currency), sqlc.arg(amount), sqlc.arg(entered_by))
ON CONFLICT (tenant_id, source_id, billing_period, invoice_ref) DO UPDATE
SET currency = EXCLUDED.currency, amount = EXCLUDED.amount, entered_by = EXCLUDED.entered_by, entered_at = now();

-- name: ListInvoices :many
SELECT * FROM ct.invoices WHERE billing_period = sqlc.arg(billing_period) ORDER BY source_id, invoice_ref;

-- name: DeleteInvoice :execrows
DELETE FROM ct.invoices
WHERE source_id = sqlc.arg(source_id) AND billing_period = sqlc.arg(billing_period) AND invoice_ref = sqlc.arg(invoice_ref);

-- name: PeriodUsageLines :many
-- Usage of a billing period by chargeback dimension value, account and
-- service. tag_key '' uses the account.
SELECT (CASE WHEN sqlc.arg(tag_key)::text = '' THEN m.sub_account_id
             ELSE coalesce(m.allocation_tags ->> sqlc.arg(tag_key)::text, '') END)::text AS dim_value,
       m.sub_account_id, m.service_code, m.currency,
       sum(m.billed_cost)::numeric AS billed_cost, sum(m.effective_cost)::numeric AS effective_cost
FROM ct.mart_cost_daily m
WHERE m.billing_period = sqlc.arg(billing_period)::date
GROUP BY 1, 2, 3, 4
ORDER BY 1, 2, 3, 4;

-- name: PeriodSourceTotals :many
SELECT source_id, currency, sum(billed_cost)::numeric AS billed_cost, min(run_id)::text AS run_id,
       count(DISTINCT run_id)::int AS runs
FROM ct.mart_cost_daily
WHERE billing_period = sqlc.arg(billing_period)::date
GROUP BY source_id, currency
ORDER BY source_id, currency;

-- name: PeriodReconciliation :many
SELECT * FROM ct.cost_reconciliation WHERE billing_period = sqlc.arg(billing_period)::date ORDER BY source_id, currency;

-- name: InvoiceTotals :many
SELECT source_id, currency, sum(amount)::numeric AS amount, string_agg(invoice_ref, ',' ORDER BY invoice_ref)::text AS refs
FROM ct.invoices
WHERE billing_period = sqlc.arg(billing_period)
GROUP BY source_id, currency
ORDER BY source_id, currency;

-- name: EnsurePeriod :exec
INSERT INTO ct.periods (billing_period) VALUES (sqlc.arg(billing_period)) ON CONFLICT DO NOTHING;

-- name: GetPeriodForUpdate :one
SELECT * FROM ct.periods WHERE billing_period = sqlc.arg(billing_period) FOR UPDATE;

-- name: GetPeriod :one
SELECT * FROM ct.periods WHERE billing_period = sqlc.arg(billing_period);

-- name: ListPeriods :many
SELECT p.*, (SELECT count(*) FROM ct.period_versions v
             WHERE v.tenant_id = p.tenant_id AND v.billing_period = p.billing_period AND v.status = 'pending')::int AS pending
FROM ct.periods p
ORDER BY p.billing_period DESC
LIMIT 36;

-- name: SetPeriodLocked :exec
UPDATE ct.periods SET status = 'locked', current_version = sqlc.arg(version), updated_at = now()
WHERE billing_period = sqlc.arg(billing_period);

-- name: NextPeriodVersion :one
SELECT (coalesce(max(version), 0) + 1)::int FROM ct.period_versions WHERE billing_period = sqlc.arg(billing_period);

-- name: InsertPeriodVersion :one
INSERT INTO ct.period_versions (billing_period, version, kind, reason, override_reason, dimension, source_runs,
                                reconciliation, totals, cost_centers, line_count, content_hash, requested_by)
VALUES (sqlc.arg(billing_period), sqlc.arg(version), sqlc.arg(kind), sqlc.arg(reason), sqlc.arg(override_reason),
        sqlc.arg(dimension), sqlc.arg(source_runs), sqlc.arg(reconciliation), sqlc.arg(totals), sqlc.arg(cost_centers), sqlc.arg(line_count),
        sqlc.arg(content_hash), sqlc.arg(requested_by))
RETURNING *;

-- name: InsertPeriodVersionLines :exec
-- COPY is not allowed on tables with row-level security, so the lines are
-- passed as one JSON array (chargeback.Line).
INSERT INTO ct.period_version_lines (billing_period, version, line_no, kind, cost_center_id, sub_account_id, service_code,
                                     adjustment_id, description, currency, billed_cost, amount)
SELECT sqlc.arg(billing_period)::date, sqlc.arg(version)::int, l.line_no, l.kind, coalesce(l.cost_center_id, ''),
       coalesce(l.sub_account_id, ''), coalesce(l.service_code, ''), nullif(l.adjustment_id, '')::uuid,
       coalesce(l.description, ''), l.currency, coalesce(l.billed_cost, 0), l.amount
FROM jsonb_to_recordset(sqlc.arg(lines)::jsonb) AS l(line_no int, kind text, cost_center_id text, sub_account_id text,
     service_code text, adjustment_id text, description text, currency text, billed_cost numeric, amount numeric);

-- name: SetPeriodVersionApproval :exec
UPDATE ct.period_versions SET approval_request_id = sqlc.arg(approval_request_id)
WHERE billing_period = sqlc.arg(billing_period) AND version = sqlc.arg(version);

-- name: DecidePeriodVersion :exec
UPDATE ct.period_versions SET status = sqlc.arg(status), decided_by = sqlc.arg(decided_by), decided_at = now()
WHERE billing_period = sqlc.arg(billing_period) AND version = sqlc.arg(version) AND status = 'pending';

-- name: ListPeriodVersions :many
SELECT v.*, u.email AS requested_by_email
FROM ct.period_versions v
JOIN ct.users u ON u.tenant_id = v.tenant_id AND u.user_id = v.requested_by
WHERE v.billing_period = sqlc.arg(billing_period)
ORDER BY v.version;

-- name: GetPeriodVersionForUpdate :one
SELECT * FROM ct.period_versions WHERE billing_period = sqlc.arg(billing_period) AND version = sqlc.arg(version) FOR UPDATE;

-- name: GetPeriodVersion :one
SELECT * FROM ct.period_versions WHERE billing_period = sqlc.arg(billing_period) AND version = sqlc.arg(version);

-- name: ListPeriodVersionLines :many
SELECT * FROM ct.period_version_lines
WHERE billing_period = sqlc.arg(billing_period) AND version = sqlc.arg(version)
ORDER BY line_no;

-- name: ListAdjustments :many
SELECT a.*, u.email AS created_by_email,
       EXISTS (SELECT 1 FROM ct.period_version_lines l
               WHERE l.tenant_id = a.tenant_id AND l.adjustment_id = a.adjustment_id) AS used
FROM ct.adjustments a
JOIN ct.users u ON u.tenant_id = a.tenant_id AND u.user_id = a.created_by
WHERE a.billing_period = sqlc.arg(billing_period)
ORDER BY a.created_at, a.adjustment_id;

-- name: InsertAdjustment :one
INSERT INTO ct.adjustments (billing_period, cost_center_id, currency, amount, reason, created_by)
VALUES (sqlc.arg(billing_period), sqlc.arg(cost_center_id), sqlc.arg(currency), sqlc.arg(amount), sqlc.arg(reason), sqlc.arg(created_by))
RETURNING *;

-- name: DeleteUnusedAdjustment :execrows
DELETE FROM ct.adjustments a
WHERE a.adjustment_id = sqlc.arg(adjustment_id) AND a.created_by = sqlc.arg(created_by)
  AND NOT EXISTS (SELECT 1 FROM ct.period_version_lines l WHERE l.tenant_id = a.tenant_id AND l.adjustment_id = a.adjustment_id);

-- name: ListAllPeriodVersions :many
SELECT billing_period, version FROM ct.period_versions ORDER BY billing_period, version;