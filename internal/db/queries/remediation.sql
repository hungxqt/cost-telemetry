-- Optimization Playbooks (ADR-0017): plans, executions, the execution policy,
-- remediation connections and the tenant's own playbooks.

-- Plans -----------------------------------------------------------------------

-- name: GetActionContext :one
-- An action with the finding it acts on: what a plan is built from.
SELECT a.action_id, a.status AS action_status, a.summary, a.proposed_by, a.plan_id, a.approval_request_id,
       a.approved_plan_hash, a.approved_until, a.change_ref,
       f.finding_id, f.source_id, f.provider, f.account_id, f.region, f.resource_id, f.resource_arn, f.resource_type,
       f.action_type, f.recommended_resource_type, f.monthly_savings, f.currency, f.active AS finding_active,
       f.classification, f.verification, f.evidence_at, f.lookback_days, f.status AS finding_status
FROM ct.actions a
JOIN ct.findings f ON f.tenant_id = a.tenant_id AND f.finding_id = a.finding_id
WHERE a.action_id = sqlc.arg(action_id);

-- name: InsertPlan :one
-- The caller holds the action's row lock, so seq cannot collide.
INSERT INTO ct.action_plans (action_id, seq, playbook_id, playbook_version, playbook_hash, playbook_origin, provider, account_id,
                             region, resource_type, resource_id, resource_key, parameters, attestations, risk, reversibility,
                             created_by)
VALUES (sqlc.arg(action_id),
        (SELECT coalesce(max(p.seq), 0) + 1 FROM ct.action_plans p WHERE p.action_id = sqlc.arg(action_id)),
        sqlc.arg(playbook_id), sqlc.arg(playbook_version), sqlc.arg(playbook_hash), sqlc.arg(playbook_origin),
        sqlc.arg(provider), sqlc.arg(account_id), sqlc.arg(region), sqlc.arg(resource_type), sqlc.arg(resource_id),
        sqlc.arg(resource_key), sqlc.arg(parameters), sqlc.arg(attestations), sqlc.arg(risk), sqlc.arg(reversibility),
        sqlc.arg(created_by))
RETURNING *;

-- name: SupersedePlans :exec
UPDATE ct.action_plans SET status = 'superseded'
WHERE action_id = sqlc.arg(action_id) AND status <> 'superseded';

-- name: GetPlan :one
SELECT * FROM ct.action_plans WHERE plan_id = sqlc.arg(plan_id);

-- name: GetPlanForUpdate :one
SELECT * FROM ct.action_plans WHERE plan_id = sqlc.arg(plan_id) FOR UPDATE;

-- name: GetCurrentPlanOfAction :one
SELECT p.* FROM ct.actions a
JOIN ct.action_plans p ON p.tenant_id = a.tenant_id AND p.plan_id = a.plan_id
WHERE a.action_id = sqlc.arg(action_id);

-- name: ListPlans :many
SELECT plan_id, seq, playbook_id, playbook_version, status, plan_hash, risk, reversibility, error, inspected_at, created_by,
       created_at
FROM ct.action_plans
WHERE action_id = sqlc.arg(action_id)
ORDER BY seq DESC
LIMIT 50;

-- name: SetPlanInspected :execrows
-- Only a plan still being inspected takes a result: a superseded plan stays as it is.
UPDATE ct.action_plans
SET status = sqlc.arg(status), parameters = sqlc.arg(parameters), change = sqlc.arg(change), facts = sqlc.arg(facts),
    checks = sqlc.arg(checks), rendered = sqlc.arg(rendered), savings = sqlc.arg(savings),
    plan_hash = sqlc.narg(plan_hash), error = sqlc.narg(error), inspected_at = now()
WHERE plan_id = sqlc.arg(plan_id) AND status = 'inspecting';

-- name: FailStalePlans :many
UPDATE ct.action_plans
SET status = 'failed', error = 'the resource was not inspected in time', inspected_at = now()
WHERE status = 'inspecting' AND created_at < sqlc.arg(before)
RETURNING plan_id, action_id;

-- name: SetActionPlan :exec
UPDATE ct.actions SET plan_id = sqlc.arg(plan_id) WHERE action_id = sqlc.arg(action_id);

-- name: ResetActionApproval :exec
-- A new plan on an approved action: the approval covered the earlier plan.
UPDATE ct.actions
SET status = 'proposed', approval_request_id = NULL, approved_plan_hash = NULL, approved_until = NULL
WHERE action_id = sqlc.arg(action_id);

-- name: SetActionApproval :exec
UPDATE ct.actions
SET approved_plan_hash = sqlc.arg(approved_plan_hash), approved_until = sqlc.arg(approved_until)
WHERE action_id = sqlc.arg(action_id);

-- Executions --------------------------------------------------------------------

-- name: InsertExecution :one
-- client_token is the execution's own ID. The unique index on the resource
-- key refuses a second managed execution in flight on the same resource.
INSERT INTO ct.executions (execution_id, client_token, action_id, plan_id, plan_hash, kind, mode, attempt, status, verification,
                           resource_key, connection_id, mechanism, parent_id, change_ref, requested_by, started_at,
                           finished_at, evidence)
SELECT g.id, g.id, sqlc.arg(action_id), sqlc.arg(plan_id), sqlc.arg(plan_hash), sqlc.arg(kind), sqlc.arg(mode),
       (SELECT coalesce(max(e.attempt), 0) + 1 FROM ct.executions e
        WHERE e.plan_id = sqlc.arg(plan_id) AND e.kind = sqlc.arg(kind)),
       sqlc.arg(status), sqlc.arg(verification), sqlc.arg(resource_key), sqlc.narg(connection_id), sqlc.arg(mechanism),
       sqlc.narg(parent_id), sqlc.narg(change_ref), sqlc.arg(requested_by), sqlc.narg(started_at), sqlc.narg(finished_at),
       sqlc.arg(evidence)
FROM (SELECT gen_random_uuid() AS id) g
RETURNING *;

-- name: GetExecution :one
SELECT * FROM ct.executions WHERE execution_id = sqlc.arg(execution_id);

-- name: GetExecutionForUpdate :one
SELECT * FROM ct.executions WHERE execution_id = sqlc.arg(execution_id) FOR UPDATE;

-- name: ListExecutions :many
SELECT e.*, coalesce(u.email, '')::text AS requested_by_email
FROM ct.executions e
LEFT JOIN ct.users u ON u.tenant_id = e.tenant_id AND u.user_id = e.requested_by
WHERE e.action_id = sqlc.arg(action_id)
ORDER BY e.requested_at DESC, e.execution_id
LIMIT 100;

-- name: LatestSucceededExecution :one
SELECT * FROM ct.executions
WHERE plan_id = sqlc.arg(plan_id) AND kind = sqlc.arg(kind) AND status = 'succeeded'
ORDER BY finished_at DESC
LIMIT 1;

-- name: MoveExecution :execrows
-- A transition of the state machine. It applies only from the expected
-- status, so of two processes handling one execution only one wins.
UPDATE ct.executions
SET status = sqlc.arg(to_status)::text, checks = 0, heartbeat_at = now(),
    reason_code = coalesce(sqlc.narg(reason_code), reason_code),
    status_reason = coalesce(sqlc.narg(status_reason), status_reason),
    external_id = coalesce(sqlc.narg(external_id), external_id),
    started_at = coalesce(started_at, sqlc.narg(started_at)),
    finished_at = CASE WHEN sqlc.arg(to_status)::text IN ('succeeded', 'failed', 'blocked', 'timed_out', 'cancelled', 'unknown')
                       THEN now() ELSE finished_at END,
    next_check_at = sqlc.narg(next_check_at),
    verification = coalesce(sqlc.narg(verification), verification),
    resolved_by = coalesce(sqlc.narg(resolved_by), resolved_by),
    evidence = evidence || sqlc.arg(evidence)::jsonb
WHERE execution_id = sqlc.arg(execution_id) AND status = sqlc.arg(from_status)::text;

-- name: TouchExecution :execrows
-- A heartbeat in the current status: one more look at the provider.
UPDATE ct.executions
SET heartbeat_at = now(), checks = checks + sqlc.arg(looks)::int, next_check_at = sqlc.narg(next_check_at),
    status_reason = coalesce(sqlc.narg(status_reason), status_reason),
    evidence = evidence || sqlc.arg(evidence)::jsonb
WHERE execution_id = sqlc.arg(execution_id) AND status = sqlc.arg(status)::text;

-- name: SetExecutionVerification :execrows
UPDATE ct.executions
SET verification = sqlc.arg(verification), verify_attempts = verify_attempts + 1, heartbeat_at = now(),
    evidence = evidence || sqlc.arg(evidence)::jsonb
WHERE execution_id = sqlc.arg(execution_id) AND verification = 'pending';

-- name: RequestExecutionCancel :execrows
UPDATE ct.executions SET cancel_requested = true
WHERE execution_id = sqlc.arg(execution_id) AND mode = 'managed' AND status IN ('prechecking', 'starting', 'running');

-- name: ExecutionUsage :one
-- What the policy's limits count. Executions the gates blocked started nothing.
SELECT count(*) FILTER (WHERE e.status IN ('pending', 'prechecking', 'starting', 'running'))::int AS concurrent,
       count(*) FILTER (WHERE e.requested_at > sqlc.arg(since) AND e.status <> 'blocked')::int AS last_day,
       count(*) FILTER (WHERE e.requested_at > sqlc.arg(since) AND e.status <> 'blocked'
                              AND p.account_id = sqlc.arg(account_id)::text)::int AS account_last_day
FROM ct.executions e
JOIN ct.action_plans p ON p.tenant_id = e.tenant_id AND p.plan_id = e.plan_id
WHERE e.mode = 'managed' AND (sqlc.narg(exclude_id)::uuid IS NULL OR e.execution_id <> sqlc.narg(exclude_id)::uuid);

-- name: ListDueExecutions :many
-- Executions the engine must look at again: the time it set has come, or
-- the task that held them stopped reporting.
SELECT execution_id FROM ct.executions
WHERE mode = 'managed' AND status IN ('pending', 'prechecking', 'starting', 'running')
  AND ((next_check_at IS NOT NULL AND next_check_at <= sqlc.arg(now))
       OR (next_check_at IS NULL AND coalesce(heartbeat_at, requested_at) < sqlc.arg(stale_before)))
ORDER BY requested_at
LIMIT 100;

-- name: ListStaleVerifications :many
SELECT execution_id, verify_attempts FROM ct.executions
WHERE verification = 'pending' AND status = 'succeeded'
  AND coalesce(heartbeat_at, finished_at, requested_at) < sqlc.arg(before)
ORDER BY requested_at
LIMIT 100;

-- name: GetTicketOfAction :one
-- The ticket an execution writes its timeline to: the action's newest one.
SELECT * FROM ct.tickets WHERE action_id = sqlc.arg(action_id) ORDER BY created_at DESC LIMIT 1 FOR UPDATE;

-- name: AccountUsageDailyCost :many
-- Daily cost of the usage types a playbook's change moves, for follow-ups.
SELECT usage_date, sum(effective_cost)::numeric AS effective_cost
FROM ct.mart_cost_daily
WHERE sub_account_id = sqlc.arg(sub_account_id) AND service_code = sqlc.arg(service_code)
  AND (sqlc.arg(region_id)::text = '' OR region_id = sqlc.arg(region_id)::text)
  AND usage_type LIKE ANY (sqlc.arg(patterns)::text[])
  AND usage_date >= sqlc.arg(start_date)::date AND usage_date < sqlc.arg(end_date)::date
GROUP BY usage_date
ORDER BY usage_date;

-- Execution policy --------------------------------------------------------------

-- name: GetActiveExecutionPolicy :one
SELECT * FROM ct.execution_policies WHERE status = 'active';

-- name: GetPendingExecutionPolicy :one
SELECT * FROM ct.execution_policies WHERE status = 'pending';

-- name: GetExecutionPolicyForUpdate :one
SELECT * FROM ct.execution_policies WHERE version = sqlc.arg(version) FOR UPDATE;

-- name: NextExecutionPolicyVersion :one
SELECT (coalesce(max(version), 0) + 1)::int FROM ct.execution_policies;

-- name: InsertExecutionPolicy :one
INSERT INTO ct.execution_policies (version, policy, mode, status, reason, created_by, approval_request_id, activated_at)
VALUES (sqlc.arg(version), sqlc.arg(policy), sqlc.arg(mode), sqlc.arg(status), sqlc.arg(reason), sqlc.arg(created_by),
        sqlc.narg(approval_request_id), CASE WHEN sqlc.arg(status)::text = 'active' THEN now() END)
RETURNING *;

-- name: SupersedeActiveExecutionPolicy :exec
UPDATE ct.execution_policies SET status = 'superseded' WHERE status = 'active';

-- name: SetExecutionPolicyStatus :execrows
UPDATE ct.execution_policies
SET status = sqlc.arg(status), activated_at = CASE WHEN sqlc.arg(status)::text = 'active' THEN now() ELSE activated_at END
WHERE version = sqlc.arg(version) AND status = 'pending';

-- Remediation connections ---------------------------------------------------------

-- name: InsertRemediationConnection :one
INSERT INTO ct.remediation_connections (provider, account_id, source_id, mechanism, regions, external_id, config, created_by)
VALUES (sqlc.arg(provider), sqlc.arg(account_id), sqlc.arg(source_id), sqlc.arg(mechanism), sqlc.arg(regions),
        sqlc.narg(external_id), sqlc.arg(config), sqlc.arg(created_by))
RETURNING *;

-- name: ListRemediationConnections :many
SELECT * FROM ct.remediation_connections ORDER BY provider, account_id;

-- name: GetRemediationConnection :one
SELECT * FROM ct.remediation_connections WHERE connection_id = sqlc.arg(connection_id);

-- name: GetRemediationConnectionForAccount :one
SELECT * FROM ct.remediation_connections WHERE provider = sqlc.arg(provider) AND account_id = sqlc.arg(account_id);

-- name: UpdateRemediationConnection :one
UPDATE ct.remediation_connections
SET regions = sqlc.arg(regions), config = sqlc.arg(config), enabled = sqlc.arg(enabled), updated_at = now()
WHERE connection_id = sqlc.arg(connection_id)
RETURNING *;

-- Playbooks of the tenant ---------------------------------------------------------

-- name: InsertPlaybook :one
INSERT INTO ct.playbooks (playbook_id, version, provider, definition, content_hash, created_by)
VALUES (sqlc.arg(playbook_id), sqlc.arg(version), sqlc.arg(provider), sqlc.arg(definition), sqlc.arg(content_hash),
        sqlc.arg(created_by))
RETURNING *;

-- name: GetPlaybookVersion :one
SELECT * FROM ct.playbooks WHERE playbook_id = sqlc.arg(playbook_id) AND version = sqlc.arg(version);

-- name: LatestPlaybookVersion :one
SELECT coalesce(max(version), 0)::int FROM ct.playbooks WHERE playbook_id = sqlc.arg(playbook_id);

-- name: ListPlaybookVersions :many
SELECT * FROM ct.playbooks ORDER BY playbook_id, version DESC LIMIT 1000;

-- name: RetirePlaybook :execrows
UPDATE ct.playbooks SET status = 'retired', retired_at = now()
WHERE playbook_id = sqlc.arg(playbook_id) AND status = 'active';

-- name: ListPlaybookMappings :many
SELECT * FROM ct.playbook_mappings ORDER BY provider, resource_type, action_type;

-- name: GetPlaybookMapping :one
SELECT * FROM ct.playbook_mappings
WHERE provider = sqlc.arg(provider) AND resource_type = sqlc.arg(resource_type) AND action_type = sqlc.arg(action_type);

-- name: DeletePlaybookMappings :exec
DELETE FROM ct.playbook_mappings;

-- name: InsertPlaybookMapping :exec
INSERT INTO ct.playbook_mappings (provider, resource_type, action_type, playbook_id, defaults, updated_by)
VALUES (sqlc.arg(provider), sqlc.arg(resource_type), sqlc.arg(action_type), sqlc.arg(playbook_id), sqlc.arg(defaults),
        sqlc.arg(updated_by));
