-- name: CreateConversation :one
INSERT INTO ct.assistant_conversations (user_id, title) VALUES (sqlc.arg(user_id), sqlc.arg(title))
RETURNING *;

-- name: GetConversation :one
SELECT * FROM ct.assistant_conversations WHERE conversation_id = sqlc.arg(conversation_id) AND user_id = sqlc.arg(user_id);

-- name: ListConversations :many
SELECT * FROM ct.assistant_conversations WHERE user_id = sqlc.arg(user_id)
ORDER BY updated_at DESC LIMIT sqlc.arg(max_rows)::int;

-- name: TouchConversation :exec
UPDATE ct.assistant_conversations SET updated_at = now() WHERE conversation_id = sqlc.arg(conversation_id);

-- name: InsertAssistantMessage :one
INSERT INTO ct.assistant_messages (conversation_id, role, content, status, permissions)
VALUES (sqlc.arg(conversation_id), sqlc.arg(role), sqlc.arg(content), sqlc.arg(status), sqlc.arg(permissions)::text[])
RETURNING *;

-- name: ListAssistantMessages :many
SELECT * FROM ct.assistant_messages WHERE conversation_id = sqlc.arg(conversation_id)
ORDER BY created_at, message_id;

-- name: GetPendingAssistantMessage :one
SELECT m.*, c.user_id FROM ct.assistant_messages m
JOIN ct.assistant_conversations c ON c.tenant_id = m.tenant_id AND c.conversation_id = m.conversation_id
WHERE m.message_id = sqlc.arg(message_id) AND m.status = 'pending'
FOR UPDATE OF m;

-- name: FinishAssistantMessage :exec
UPDATE ct.assistant_messages
SET content = sqlc.arg(content), status = sqlc.arg(status), citations = sqlc.arg(citations), answered_at = now()
WHERE message_id = sqlc.arg(message_id);

-- name: InsertAssistantUsage :exec
INSERT INTO ct.assistant_usage (message_id, user_id, model_id, region, prompt_version, input_tokens, output_tokens, cost,
                                latency_ms, tool_rounds, tools, outcome, reason)
VALUES (sqlc.arg(message_id), sqlc.arg(user_id), sqlc.arg(model_id), sqlc.arg(region), sqlc.arg(prompt_version),
        sqlc.arg(input_tokens), sqlc.arg(output_tokens), sqlc.narg(cost), sqlc.arg(latency_ms), sqlc.arg(tool_rounds),
        sqlc.arg(tools)::text[], sqlc.arg(outcome), sqlc.arg(reason));

-- name: CountUserQuestionsSince :one
SELECT count(*) FROM ct.assistant_messages m
JOIN ct.assistant_conversations c ON c.tenant_id = m.tenant_id AND c.conversation_id = m.conversation_id
WHERE c.user_id = sqlc.arg(user_id) AND m.role = 'user' AND m.created_at >= sqlc.arg(since);

-- name: SumAssistantCostSince :one
SELECT coalesce(sum(cost), 0)::numeric FROM ct.assistant_usage WHERE created_at >= sqlc.arg(since);

-- name: SummarizeAssistantUsage :many
SELECT u.user_id, coalesce(us.email, '') AS email, u.outcome, count(*) AS questions,
       coalesce(sum(u.input_tokens), 0)::bigint AS input_tokens, coalesce(sum(u.output_tokens), 0)::bigint AS output_tokens,
       coalesce(sum(u.cost), 0)::numeric AS cost
FROM ct.assistant_usage u LEFT JOIN ct.users us ON us.tenant_id = u.tenant_id AND us.user_id = u.user_id
WHERE u.created_at >= sqlc.arg(since)
GROUP BY u.user_id, us.email, u.outcome
ORDER BY cost DESC, questions DESC;
