-- Findings --------------------------------------------------------------------

-- name: UpsertFinding :one
-- Refreshes a recommendation. Workflow fields (status, owner response) are
-- kept; xmax = 0 tells a new row from an update.
INSERT INTO ct.findings (source, provider, source_id, recommendation_id, resource_key, category, account_id, region, resource_id,
                         resource_arn, resource_type, action_type, current_summary, recommended_summary,
                         recommended_resource_type, currency, monthly_cost, monthly_savings, savings_percent,
                         implementation_effort, restart_needed, rollback_possible, lookback_days, tags, origin,
                         source_refreshed_at, owner_value, owner_user_id)
VALUES (sqlc.arg(source), sqlc.arg(provider), sqlc.arg(source_id), sqlc.arg(recommendation_id), sqlc.arg(resource_key), sqlc.arg(category),
        sqlc.arg(account_id), sqlc.arg(region), sqlc.arg(resource_id), sqlc.arg(resource_arn), sqlc.arg(resource_type),
        sqlc.arg(action_type), sqlc.arg(current_summary), sqlc.arg(recommended_summary),
        sqlc.arg(recommended_resource_type), sqlc.arg(currency), sqlc.arg(monthly_cost), sqlc.arg(monthly_savings),
        sqlc.narg(savings_percent), sqlc.arg(implementation_effort), sqlc.arg(restart_needed), sqlc.arg(rollback_possible),
        sqlc.narg(lookback_days), sqlc.arg(tags), sqlc.arg(origin), sqlc.narg(source_refreshed_at), sqlc.arg(owner_value),
        sqlc.narg(owner_user_id))
ON CONFLICT (tenant_id, source, recommendation_id) DO UPDATE
SET resource_key = EXCLUDED.resource_key, category = EXCLUDED.category, resource_arn = EXCLUDED.resource_arn,
    action_type = EXCLUDED.action_type, current_summary = EXCLUDED.current_summary,
    recommended_summary = EXCLUDED.recommended_summary, recommended_resource_type = EXCLUDED.recommended_resource_type,
    currency = EXCLUDED.currency, monthly_cost = EXCLUDED.monthly_cost, monthly_savings = EXCLUDED.monthly_savings,
    savings_percent = EXCLUDED.savings_percent, implementation_effort = EXCLUDED.implementation_effort,
    restart_needed = EXCLUDED.restart_needed, rollback_possible = EXCLUDED.rollback_possible,
    lookback_days = EXCLUDED.lookback_days, tags = EXCLUDED.tags, origin = EXCLUDED.origin,
    source_refreshed_at = EXCLUDED.source_refreshed_at, owner_value = EXCLUDED.owner_value,
    owner_user_id = EXCLUDED.owner_user_id, active = true, last_seen_at = now(),
    status = CASE WHEN ct.findings.status = 'resolved' AND NOT ct.findings.active THEN 'open' ELSE ct.findings.status END
RETURNING finding_id, (xmax = 0) AS inserted;

-- name: DeactivateMissingFindings :execrows
-- Recommendations the source no longer returns (the resource changed or is gone).
UPDATE ct.findings
SET active = false, counted = false,
    status = CASE WHEN status IN ('open', 'awaiting_owner') THEN 'resolved' ELSE status END
WHERE source_id = sqlc.arg(source_id) AND active AND NOT (recommendation_id = ANY (sqlc.arg(seen)::text[]));

-- name: ListActiveFindingsForDedupe :many
SELECT finding_id, resource_key, category, monthly_savings, status, recommendation_id
FROM ct.findings WHERE active;

-- name: SetFindingCounted :exec
UPDATE ct.findings SET counted = sqlc.arg(counted) WHERE finding_id = ANY (sqlc.arg(finding_ids)::uuid[]);

-- name: ListFindingsNeedingEvidence :many
SELECT * FROM ct.findings
WHERE active AND counted AND category = 'resource'
  AND (evidence_at IS NULL OR evidence_at < sqlc.arg(fresh_after))
ORDER BY monthly_savings DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: SetFindingEvidence :exec
UPDATE ct.findings
SET classification = sqlc.arg(classification), verification = sqlc.arg(verification), evidence = sqlc.arg(evidence),
    evidence_at = now()
WHERE finding_id = sqlc.arg(finding_id);

-- name: ListFindings :many
SELECT f.*, u.email AS owner_email
FROM ct.findings f LEFT JOIN ct.users u ON u.tenant_id = f.tenant_id AND u.user_id = f.owner_user_id
WHERE f.active = true
  AND (sqlc.arg(include_alternatives)::boolean OR f.counted)
  AND (cardinality(sqlc.arg(statuses)::text[]) = 0 OR f.status = ANY (sqlc.arg(statuses)::text[]))
  AND (sqlc.narg(owner_user_id)::uuid IS NULL OR f.owner_user_id = sqlc.narg(owner_user_id)::uuid)
  AND (sqlc.arg(account_id)::text = '' OR f.account_id = sqlc.arg(account_id)::text)
ORDER BY f.monthly_savings DESC, f.finding_id
LIMIT sqlc.arg(max_rows)::int;

-- name: GetFinding :one
SELECT f.*, u.email AS owner_email
FROM ct.findings f LEFT JOIN ct.users u ON u.tenant_id = f.tenant_id AND u.user_id = f.owner_user_id
WHERE f.finding_id = sqlc.arg(finding_id);

-- name: GetFindingForUpdate :one
SELECT * FROM ct.findings WHERE finding_id = sqlc.arg(finding_id) FOR UPDATE;

-- name: ListFindingsByResource :many
SELECT finding_id, recommendation_id, action_type, monthly_savings, counted, recommended_summary
FROM ct.findings WHERE resource_key = sqlc.arg(resource_key) AND active
ORDER BY monthly_savings DESC;

-- name: SetFindingStatus :exec
UPDATE ct.findings
SET status = sqlc.arg(status), status_note = sqlc.narg(status_note), status_by = sqlc.narg(status_by), status_at = now(),
    exception_until = sqlc.narg(exception_until)
WHERE finding_id = sqlc.arg(finding_id);

-- name: ReopenExpiredExceptions :execrows
UPDATE ct.findings SET status = 'open', exception_until = NULL, status_at = now(), status_note = 'exception expired'
WHERE status = 'excepted' AND exception_until < current_date;

-- name: SummarizeFindings :many
-- Counted, active findings only: each resource contributes its best saving once.
SELECT category, status, currency, count(*) AS findings, coalesce(sum(monthly_savings), 0)::numeric AS monthly_savings
FROM ct.findings WHERE active AND counted
GROUP BY category, status, currency
ORDER BY category, status, currency;

-- Owners ------------------------------------------------------------------------

-- name: ListOwnerMappings :many
SELECT m.tag_value, m.user_id, u.email FROM ct.owner_mappings m
JOIN ct.users u ON u.tenant_id = m.tenant_id AND u.user_id = m.user_id
ORDER BY m.tag_value;

-- name: DeleteOwnerMappings :exec
DELETE FROM ct.owner_mappings;

-- name: InsertOwnerMapping :exec
INSERT INTO ct.owner_mappings (tag_value, user_id) VALUES (sqlc.arg(tag_value), sqlc.arg(user_id));

-- name: ListUserEmails :many
SELECT user_id, email FROM ct.users WHERE status = 'active';

-- Actions -------------------------------------------------------------------------

-- name: CreateAction :one
INSERT INTO ct.actions (finding_id, summary, risk, reversible, planned_date, proposed_by)
VALUES (sqlc.arg(finding_id), sqlc.arg(summary), sqlc.arg(risk), sqlc.arg(reversible), sqlc.narg(planned_date),
        sqlc.arg(proposed_by))
RETURNING *;

-- name: GetActionForUpdate :one
SELECT * FROM ct.actions WHERE action_id = sqlc.arg(action_id) FOR UPDATE;

-- name: SetActionSubmitted :exec
UPDATE ct.actions SET status = 'pending_approval', approval_request_id = sqlc.arg(approval_request_id)
WHERE action_id = sqlc.arg(action_id);

-- name: SetActionStatus :exec
UPDATE ct.actions SET status = sqlc.arg(status) WHERE action_id = sqlc.arg(action_id);

-- name: SetActionOutcome :exec
UPDATE ct.actions
SET status = sqlc.arg(status), change_ref = sqlc.narg(change_ref), outcome_note = sqlc.narg(outcome_note),
    outcome_by = sqlc.arg(outcome_by), outcome_at = now()
WHERE action_id = sqlc.arg(action_id);

-- name: ListActions :many
SELECT a.*, f.resource_id, f.resource_type, f.account_id, f.region, f.action_type, f.monthly_savings, f.currency,
       f.recommended_summary, u.email AS proposed_by_email
FROM ct.actions a
JOIN ct.findings f ON f.tenant_id = a.tenant_id AND f.finding_id = a.finding_id
JOIN ct.users u ON u.tenant_id = a.tenant_id AND u.user_id = a.proposed_by
WHERE cardinality(sqlc.arg(statuses)::text[]) = 0 OR a.status = ANY (sqlc.arg(statuses)::text[])
ORDER BY a.proposed_at DESC, a.action_id
LIMIT sqlc.arg(max_rows)::int;

-- name: SetDataSourceTelemetryRole :execrows
UPDATE ct.data_sources SET telemetry_role_name = sqlc.narg(telemetry_role_name), updated_at = now()
WHERE source_id = sqlc.arg(source_id);

-- name: ResolveFindingOwners :execrows
-- Owner of each finding: the value of the tenant's owner tag, mapped to a user
-- by ct.owner_mappings, or a user whose e-mail is the value itself.
UPDATE ct.findings f
SET owner_value = coalesce(f.tags ->> sqlc.arg(tag_key)::text, ''),
    owner_user_id = coalesce(
        (SELECT m.user_id FROM ct.owner_mappings m WHERE m.tag_value = f.tags ->> sqlc.arg(tag_key)::text),
        (SELECT u.user_id FROM ct.users u WHERE u.email = lower(f.tags ->> sqlc.arg(tag_key)::text) AND u.status = 'active'))
WHERE f.active;