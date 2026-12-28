-- Outbox ---------------------------------------------------------------------

-- name: InsertOutboxEvent :one
INSERT INTO ct.outbox_events (event_type, severity, subject_type, subject_id, payload)
VALUES (sqlc.arg(event_type), sqlc.arg(severity), sqlc.arg(subject_type), sqlc.arg(subject_id), sqlc.arg(payload))
RETURNING event_id, occurred_at;

-- name: ListPendingOutboxEvents :many
SELECT * FROM ct.outbox_events
WHERE dispatched_at IS NULL
ORDER BY occurred_at, event_id
LIMIT sqlc.arg(max_rows)::int
FOR UPDATE SKIP LOCKED;

-- name: MarkOutboxDispatched :exec
UPDATE ct.outbox_events SET dispatched_at = now() WHERE event_id = ANY (sqlc.arg(event_ids)::uuid[]);

-- name: GetOutboxEvent :one
SELECT * FROM ct.outbox_events WHERE event_id = sqlc.arg(event_id);

-- name: PruneOutboxEvents :execrows
DELETE FROM ct.outbox_events WHERE dispatched_at < now() - make_interval(days => sqlc.arg(days)::int);

-- Notification channels ---------------------------------------------------------

-- name: ListNotificationChannels :many
SELECT * FROM ct.notification_channels ORDER BY display_name, channel_id;

-- name: ListEnabledNotificationChannels :many
SELECT * FROM ct.notification_channels WHERE enabled ORDER BY channel_id;

-- name: GetNotificationChannel :one
SELECT * FROM ct.notification_channels WHERE channel_id = sqlc.arg(channel_id);

-- name: CreateNotificationChannel :one
INSERT INTO ct.notification_channels (kind, display_name, target, signing_secret, event_types, min_severity, locale, created_by)
VALUES (sqlc.arg(kind), sqlc.arg(display_name), sqlc.arg(target), sqlc.narg(signing_secret),
        sqlc.arg(event_types)::text[], sqlc.arg(min_severity), sqlc.arg(locale), sqlc.narg(created_by))
RETURNING *;

-- name: UpdateNotificationChannel :one
UPDATE ct.notification_channels
SET display_name = sqlc.arg(display_name), event_types = sqlc.arg(event_types)::text[],
    min_severity = sqlc.arg(min_severity), locale = sqlc.arg(locale), enabled = sqlc.arg(enabled), updated_at = now()
WHERE channel_id = sqlc.arg(channel_id)
RETURNING *;

-- name: DeleteNotificationChannel :execrows
DELETE FROM ct.notification_channels WHERE channel_id = sqlc.arg(channel_id);

-- name: CreateNotificationDelivery :one
-- Returns no row when the event was already routed to the channel.
INSERT INTO ct.notification_deliveries (event_id, channel_id)
VALUES (sqlc.arg(event_id), sqlc.arg(channel_id))
ON CONFLICT (tenant_id, event_id, channel_id) DO NOTHING
RETURNING delivery_id;

-- name: GetNotificationDelivery :one
SELECT d.delivery_id, d.status, d.attempts, d.event_id, d.channel_id,
       e.event_type, e.severity, e.subject_type, e.subject_id, e.payload, e.occurred_at,
       c.kind, c.display_name, c.target, c.signing_secret, c.locale, c.enabled
FROM ct.notification_deliveries d
JOIN ct.outbox_events e ON e.tenant_id = d.tenant_id AND e.event_id = d.event_id
JOIN ct.notification_channels c ON c.tenant_id = d.tenant_id AND c.channel_id = d.channel_id
WHERE d.delivery_id = sqlc.arg(delivery_id);

-- name: FinishNotificationDelivery :exec
UPDATE ct.notification_deliveries
SET status = sqlc.arg(status), attempts = attempts + 1, last_error = sqlc.narg(last_error),
    finished_at = CASE WHEN sqlc.arg(status) = 'pending' THEN NULL ELSE now() END
WHERE delivery_id = sqlc.arg(delivery_id);

-- name: ListNotificationDeliveries :many
SELECT d.delivery_id, d.status, d.attempts, d.last_error, d.created_at, d.finished_at,
       d.channel_id, c.display_name AS channel_name, c.kind, e.event_id, e.event_type, e.severity, e.subject_id
FROM ct.notification_deliveries d
JOIN ct.outbox_events e ON e.tenant_id = d.tenant_id AND e.event_id = d.event_id
JOIN ct.notification_channels c ON c.tenant_id = d.tenant_id AND c.channel_id = d.channel_id
ORDER BY d.created_at DESC, d.delivery_id
LIMIT sqlc.arg(max_rows)::int;

-- Budgets ---------------------------------------------------------------------

-- name: CreateBudgetVersion :one
INSERT INTO ct.budget_versions (version_no, name, metric, currency, source_filename, source_sha256, line_count,
                                total_amount, created_by)
SELECT coalesce(max(version_no), 0) + 1, sqlc.arg(name), sqlc.arg(metric), sqlc.arg(currency),
       sqlc.arg(source_filename), sqlc.arg(source_sha256), sqlc.arg(line_count), sqlc.arg(total_amount),
       sqlc.arg(created_by)
FROM ct.budget_versions
RETURNING *;

-- name: InsertBudgetLine :exec
INSERT INTO ct.budget_lines (version_id, line_no, scope_dimension, scope_value, period_month, amount, thresholds)
VALUES (sqlc.arg(version_id), sqlc.arg(line_no), sqlc.arg(scope_dimension), sqlc.arg(scope_value),
        sqlc.arg(period_month), sqlc.arg(amount), sqlc.arg(thresholds)::int[]);

-- name: ListBudgetVersions :many
SELECT v.*, u.email AS created_by_email
FROM ct.budget_versions v JOIN ct.users u ON u.tenant_id = v.tenant_id AND u.user_id = v.created_by
ORDER BY v.version_no DESC
LIMIT sqlc.arg(max_rows)::int;

-- name: GetBudgetVersion :one
SELECT v.*, u.email AS created_by_email
FROM ct.budget_versions v JOIN ct.users u ON u.tenant_id = v.tenant_id AND u.user_id = v.created_by
WHERE v.version_id = sqlc.arg(version_id);

-- name: GetBudgetVersionForUpdate :one
SELECT * FROM ct.budget_versions WHERE version_id = sqlc.arg(version_id) FOR UPDATE;

-- name: GetActiveBudgetVersion :one
SELECT * FROM ct.budget_versions WHERE status = 'approved';

-- name: ListBudgetLines :many
SELECT * FROM ct.budget_lines WHERE version_id = sqlc.arg(version_id) ORDER BY line_no;

-- name: ListBudgetLinesForMonths :many
SELECT * FROM ct.budget_lines
WHERE version_id = sqlc.arg(version_id) AND period_month >= sqlc.arg(from_month) AND period_month <= sqlc.arg(to_month)
ORDER BY line_no;

-- name: SetBudgetVersionSubmitted :exec
UPDATE ct.budget_versions SET status = 'pending_approval', approval_request_id = sqlc.arg(approval_request_id)
WHERE version_id = sqlc.arg(version_id);

-- name: SupersedeActiveBudgetVersion :execrows
UPDATE ct.budget_versions SET status = 'superseded' WHERE status = 'approved';

-- name: SetBudgetVersionDecided :exec
UPDATE ct.budget_versions
SET status = sqlc.arg(status), approved_at = CASE WHEN sqlc.arg(status) = 'approved' THEN now() ELSE NULL END
WHERE version_id = sqlc.arg(version_id);

-- name: InsertBudgetAlert :execrows
INSERT INTO ct.budget_alerts (version_id, line_no, threshold, actual_amount, event_id)
VALUES (sqlc.arg(version_id), sqlc.arg(line_no), sqlc.arg(threshold), sqlc.arg(actual_amount), sqlc.arg(event_id))
ON CONFLICT DO NOTHING;

-- name: ListBudgetAlerts :many
SELECT * FROM ct.budget_alerts WHERE version_id = sqlc.arg(version_id);

-- Anomalies -------------------------------------------------------------------

-- name: ListAnomalyRules :many
SELECT * FROM ct.anomaly_rules ORDER BY rule_id;

-- name: DeleteAnomalyRules :exec
DELETE FROM ct.anomaly_rules;

-- name: InsertAnomalyRule :exec
INSERT INTO ct.anomaly_rules (rule_id, dimension, metric, baseline_days, min_increase_percent, min_increase_amount,
                              critical_amount, enabled)
VALUES (sqlc.arg(rule_id), sqlc.arg(dimension), sqlc.arg(metric), sqlc.arg(baseline_days),
        sqlc.arg(min_increase_percent), sqlc.arg(min_increase_amount), sqlc.arg(critical_amount), sqlc.arg(enabled));

-- name: GetAnomalyByKey :one
SELECT * FROM ct.anomalies
WHERE source = sqlc.arg(source) AND source_key = sqlc.arg(source_key) AND provider = sqlc.arg(provider)
  AND dimension_value = sqlc.arg(dimension_value) AND usage_date = sqlc.arg(usage_date) AND currency = sqlc.arg(currency)
FOR UPDATE;

-- name: FindSameAnomaly :one
-- An anomaly that another detector already reported: same provider, value,
-- day and currency, from another source or rule.
SELECT anomaly_id FROM ct.anomalies
WHERE provider = sqlc.arg(provider) AND usage_date = sqlc.arg(usage_date) AND currency = sqlc.arg(currency)
  AND lower(dimension_value) = lower(sqlc.arg(dimension_value)) AND duplicate_of IS NULL
  AND NOT (source = sqlc.arg(source) AND source_key = sqlc.arg(source_key))
ORDER BY first_detected_at
LIMIT 1;

-- name: InsertAnomaly :one
INSERT INTO ct.anomalies (source, source_key, provider, dimension, dimension_value, usage_date, currency, metric,
                          expected_amount, actual_amount, impact_amount, impact_percent, severity, contributors, duplicate_of)
VALUES (sqlc.arg(source), sqlc.arg(source_key), sqlc.arg(provider), sqlc.arg(dimension), sqlc.arg(dimension_value),
        sqlc.arg(usage_date), sqlc.arg(currency), sqlc.arg(metric), sqlc.arg(expected_amount), sqlc.arg(actual_amount),
        sqlc.arg(impact_amount), sqlc.narg(impact_percent), sqlc.arg(severity), sqlc.arg(contributors), sqlc.narg(duplicate_of))
RETURNING anomaly_id;

-- name: UpdateAnomalyMeasure :exec
UPDATE ct.anomalies
SET expected_amount = sqlc.arg(expected_amount), actual_amount = sqlc.arg(actual_amount),
    impact_amount = sqlc.arg(impact_amount), impact_percent = sqlc.narg(impact_percent),
    severity = sqlc.arg(severity), contributors = sqlc.arg(contributors), last_detected_at = now()
WHERE anomaly_id = sqlc.arg(anomaly_id);

-- name: ListAnomalies :many
SELECT * FROM ct.anomalies
WHERE usage_date >= sqlc.arg(from_date) AND usage_date < sqlc.arg(to_date)
  AND status = ANY (sqlc.arg(statuses)::text[])
ORDER BY usage_date DESC, impact_amount DESC, anomaly_id
LIMIT sqlc.arg(max_rows)::int;

-- name: SetAnomalyStatus :one
UPDATE ct.anomalies
SET status = sqlc.arg(status), status_note = sqlc.narg(status_note), status_by = sqlc.narg(status_by), status_at = now()
WHERE anomaly_id = sqlc.arg(anomaly_id)
RETURNING *;

-- Break-glass and maintenance ----------------------------------------------------

-- name: UpsertBreakglassCredential :exec
INSERT INTO ct.breakglass_credentials (user_id, password_hash, totp_secret, expires_at, issued_by)
VALUES (sqlc.arg(user_id), sqlc.arg(password_hash), sqlc.arg(totp_secret), sqlc.arg(expires_at), sqlc.arg(issued_by))
ON CONFLICT (tenant_id, user_id) DO UPDATE
SET password_hash = EXCLUDED.password_hash, totp_secret = EXCLUDED.totp_secret, expires_at = EXCLUDED.expires_at,
    issued_by = EXCLUDED.issued_by, issued_at = now(), last_totp_step = 0, failed_attempts = 0,
    locked_until = NULL, last_used_at = NULL;

-- name: GetBreakglassCredentialForUpdate :one
SELECT c.*, u.status AS user_status
FROM ct.breakglass_credentials c JOIN ct.users u ON u.tenant_id = c.tenant_id AND u.user_id = c.user_id
WHERE u.email = lower(sqlc.arg(email))
FOR UPDATE OF c;

-- name: RecordBreakglassFailure :exec
UPDATE ct.breakglass_credentials
SET failed_attempts = CASE WHEN failed_attempts + 1 >= sqlc.arg(max_failures)::int THEN 0 ELSE failed_attempts + 1 END,
    locked_until = CASE WHEN failed_attempts + 1 >= sqlc.arg(max_failures)::int
                        THEN now() + make_interval(secs => sqlc.arg(lock_seconds)::int) ELSE locked_until END
WHERE user_id = sqlc.arg(user_id);

-- name: RecordBreakglassSuccess :exec
UPDATE ct.breakglass_credentials
SET failed_attempts = 0, locked_until = NULL, last_totp_step = sqlc.arg(totp_step), last_used_at = now()
WHERE user_id = sqlc.arg(user_id);

-- name: DeleteBreakglassCredential :execrows
DELETE FROM ct.breakglass_credentials WHERE user_id = sqlc.arg(user_id);

-- name: DeleteExpiredBreakglassCredentials :execrows
DELETE FROM ct.breakglass_credentials WHERE expires_at < now() - interval '1 day';

-- name: DeleteStaleSessions :execrows
DELETE FROM ct.sessions
WHERE expires_at < now() - interval '1 day'
   OR revoked_at < now() - interval '1 day'
   OR last_seen_at + make_interval(secs => idle_seconds) < now() - interval '1 day';
