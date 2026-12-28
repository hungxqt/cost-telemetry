-- name: InsertReport :one
INSERT INTO ct.reports (kind, billing_period, version, locale, requested_by)
VALUES (sqlc.arg(kind), sqlc.arg(billing_period), sqlc.narg(version), sqlc.arg(locale), sqlc.narg(requested_by))
RETURNING *;

-- name: InsertScheduledReport :one
INSERT INTO ct.reports (kind, billing_period, locale)
VALUES ('monthly', sqlc.arg(billing_period), sqlc.arg(locale))
ON CONFLICT (tenant_id, billing_period) WHERE requested_by IS NULL AND kind = 'monthly' DO NOTHING
RETURNING *;

-- name: GetReport :one
SELECT * FROM ct.reports WHERE report_id = sqlc.arg(report_id);

-- name: ListReports :many
SELECT * FROM ct.reports ORDER BY created_at DESC, report_id LIMIT sqlc.arg(max_rows)::int;

-- name: SetReportReady :exec
UPDATE ct.reports SET status = 'ready', ready_at = now(), error = '' WHERE report_id = sqlc.arg(report_id);

-- name: SetReportFailed :exec
UPDATE ct.reports SET status = 'failed', error = sqlc.arg(error) WHERE report_id = sqlc.arg(report_id);

-- name: DeleteReportFiles :exec
DELETE FROM ct.report_files WHERE report_id = sqlc.arg(report_id);

-- name: InsertReportFile :exec
INSERT INTO ct.report_files (report_id, name, content_type, sha256, size_bytes, content)
VALUES (sqlc.arg(report_id), sqlc.arg(name), sqlc.arg(content_type), sqlc.arg(sha256), sqlc.arg(size_bytes), sqlc.arg(content));

-- name: ListReportFiles :many
SELECT name, content_type, sha256, size_bytes FROM ct.report_files WHERE report_id = sqlc.arg(report_id) ORDER BY name;

-- name: GetReportFile :one
SELECT * FROM ct.report_files WHERE report_id = sqlc.arg(report_id) AND name = sqlc.arg(name);

-- name: ListReadyReportIDs :many
SELECT report_id FROM ct.reports WHERE status = 'ready' ORDER BY created_at, report_id;

-- name: LatestAuditEventTime :one
SELECT coalesce(max(occurred_at), 'epoch')::timestamptz FROM ct.audit_events;

-- name: PeriodServiceTotals :many
SELECT service_code, max(service_name)::text AS service_name, currency,
       sum(billed_cost)::numeric AS billed_cost, sum(effective_cost)::numeric AS effective_cost, sum(list_cost)::numeric AS list_cost
FROM ct.mart_cost_daily
WHERE billing_period = sqlc.arg(billing_period)::date
GROUP BY service_code, currency
ORDER BY sum(effective_cost) DESC, service_code;

-- name: PeriodAccountTotals :many
SELECT sub_account_id, max(sub_account_name)::text AS sub_account_name, currency,
       sum(billed_cost)::numeric AS billed_cost, sum(effective_cost)::numeric AS effective_cost
FROM ct.mart_cost_daily
WHERE billing_period = sqlc.arg(billing_period)::date
GROUP BY sub_account_id, currency
ORDER BY sum(effective_cost) DESC, sub_account_id;

-- name: AuditHead :one
SELECT coalesce(max(seq), 0)::bigint AS seq,
       coalesce((SELECT encode(e.hash, 'hex') FROM ct.audit_events e ORDER BY e.seq DESC LIMIT 1), '')::text AS hash
FROM ct.audit_events;

-- ---------------------------------------------------------------- tickets

-- name: InsertTicket :one
INSERT INTO ct.tickets (title, description, kind, priority, assignee_id, action_id, anomaly_id, created_by,
                        response_due_at, resolve_due_at)
VALUES (sqlc.arg(title), sqlc.arg(description), sqlc.arg(kind), sqlc.arg(priority), sqlc.narg(assignee_id),
        sqlc.narg(action_id), sqlc.narg(anomaly_id), sqlc.arg(created_by), sqlc.arg(response_due_at), sqlc.arg(resolve_due_at))
RETURNING *;

-- name: GetTicketForUpdate :one
SELECT * FROM ct.tickets WHERE ticket_id = sqlc.arg(ticket_id) FOR UPDATE;

-- name: ListTickets :many
SELECT t.*, coalesce(u.email, '')::text AS assignee_email
FROM ct.tickets t
LEFT JOIN ct.users u ON u.tenant_id = t.tenant_id AND u.user_id = t.assignee_id
WHERE (cardinality(sqlc.arg(statuses)::text[]) = 0 OR t.status = ANY (sqlc.arg(statuses)::text[]))
  AND (sqlc.narg(assignee_id)::uuid IS NULL OR t.assignee_id = sqlc.narg(assignee_id)::uuid)
  AND (sqlc.narg(ticket_id)::uuid IS NULL OR t.ticket_id = sqlc.narg(ticket_id)::uuid)
ORDER BY t.created_at DESC, t.ticket_id
LIMIT sqlc.arg(max_rows)::int;

-- name: SetTicketStatus :exec
UPDATE ct.tickets
SET status = sqlc.arg(status), updated_at = now(),
    first_response_at = CASE WHEN sqlc.arg(status)::text <> 'open' THEN coalesce(first_response_at, now()) ELSE first_response_at END,
    resolved_at = CASE WHEN sqlc.arg(status)::text = 'resolved' THEN now()
                       WHEN sqlc.arg(status)::text IN ('open', 'in_progress') THEN NULL ELSE resolved_at END,
    closed_at = CASE WHEN sqlc.arg(status)::text IN ('closed', 'cancelled', 'rolled_back') THEN now() ELSE NULL END
WHERE ticket_id = sqlc.arg(ticket_id);

-- name: SetTicketAssignee :exec
UPDATE ct.tickets SET assignee_id = sqlc.narg(assignee_id), updated_at = now() WHERE ticket_id = sqlc.arg(ticket_id);

-- name: SetTicketResponded :exec
UPDATE ct.tickets SET first_response_at = coalesce(first_response_at, now()), updated_at = now()
WHERE ticket_id = sqlc.arg(ticket_id);

-- name: InsertTicketEvent :exec
INSERT INTO ct.ticket_events (ticket_id, kind, actor_id, body, data)
VALUES (sqlc.arg(ticket_id), sqlc.arg(kind), sqlc.narg(actor_id), sqlc.arg(body), sqlc.arg(data));

-- name: ListTicketEvents :many
SELECT e.*, coalesce(u.email, '')::text AS actor_email
FROM ct.ticket_events e
LEFT JOIN ct.users u ON u.tenant_id = e.tenant_id AND u.user_id = e.actor_id
WHERE e.ticket_id = sqlc.arg(ticket_id)
ORDER BY e.created_at, e.event_id;

-- name: InsertChecklistItem :exec
INSERT INTO ct.ticket_checklist (ticket_id, item_no, text) VALUES (sqlc.arg(ticket_id), sqlc.arg(item_no), sqlc.arg(text));

-- name: ListChecklist :many
SELECT * FROM ct.ticket_checklist WHERE ticket_id = sqlc.arg(ticket_id) ORDER BY item_no;

-- name: SetChecklistItem :execrows
UPDATE ct.ticket_checklist
SET done_by = sqlc.narg(done_by), done_at = CASE WHEN sqlc.narg(done_by)::uuid IS NULL THEN NULL ELSE now() END
WHERE ticket_id = sqlc.arg(ticket_id) AND item_no = sqlc.arg(item_no);

-- name: CountOpenChecklist :one
SELECT count(*)::int FROM ct.ticket_checklist WHERE ticket_id = sqlc.arg(ticket_id) AND done_at IS NULL;

-- name: InsertFollowup :exec
INSERT INTO ct.ticket_followups (ticket_id, day, due_at) VALUES (sqlc.arg(ticket_id), sqlc.arg(day), sqlc.arg(due_at))
ON CONFLICT (tenant_id, ticket_id, day) DO UPDATE SET due_at = EXCLUDED.due_at, status = 'pending', observed = '{}', checked_at = NULL;

-- name: ListFollowups :many
SELECT * FROM ct.ticket_followups WHERE ticket_id = sqlc.arg(ticket_id) ORDER BY day;

-- name: ListDueFollowups :many
SELECT f.*, t.action_id
FROM ct.ticket_followups f
JOIN ct.tickets t ON t.tenant_id = f.tenant_id AND t.ticket_id = f.ticket_id
WHERE f.status = 'pending' AND f.due_at <= sqlc.arg(now)
ORDER BY f.due_at
LIMIT 100;

-- name: SetFollowupDone :exec
UPDATE ct.ticket_followups SET status = 'done', observed = sqlc.arg(observed), checked_at = now()
WHERE ticket_id = sqlc.arg(ticket_id) AND day = sqlc.arg(day);

-- name: CancelFollowups :exec
UPDATE ct.ticket_followups SET status = 'cancelled' WHERE ticket_id = sqlc.arg(ticket_id) AND status = 'pending';

-- name: ListSLABreaches :many
SELECT * FROM ct.tickets
WHERE status IN ('open', 'in_progress')
  AND ((first_response_at IS NULL AND response_due_at <= sqlc.arg(now) AND NOT response_breached)
       OR (resolve_due_at <= sqlc.arg(now) AND NOT resolve_breached))
ORDER BY resolve_due_at
LIMIT 200;

-- name: MarkTicketBreached :exec
UPDATE ct.tickets
SET response_breached = response_breached OR sqlc.arg(response)::boolean,
    resolve_breached = resolve_breached OR sqlc.arg(resolve)::boolean
WHERE ticket_id = sqlc.arg(ticket_id);

-- name: TicketActionInfo :one
SELECT a.action_id, a.status AS action_status, a.outcome_at, f.finding_id, f.account_id, f.resource_type, f.resource_id,
       f.action_type, f.monthly_savings, f.currency, f.active AS finding_active, f.status AS finding_status
FROM ct.actions a
JOIN ct.findings f ON f.tenant_id = a.tenant_id AND f.finding_id = a.finding_id
WHERE a.action_id = sqlc.arg(action_id);

-- name: AccountServiceDailyCost :many
SELECT usage_date, sum(effective_cost)::numeric AS effective_cost
FROM ct.mart_cost_daily
WHERE sub_account_id = sqlc.arg(sub_account_id) AND service_code = sqlc.arg(service_code)
  AND usage_date >= sqlc.arg(start_date)::date AND usage_date < sqlc.arg(end_date)::date
GROUP BY usage_date
ORDER BY usage_date;
