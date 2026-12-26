-- Phase 5: the AI assistant (F14, ADR-0006). Conversations belong to one
-- user; each answer records the model, tokens, estimated cost and tools used.
-- The asker's permissions are kept on the pending answer, because the agent
-- runs the tools later, outside the request.

-- +goose Up

CREATE TABLE ct.assistant_conversations (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    conversation_id uuid        NOT NULL DEFAULT gen_random_uuid(),
    user_id         uuid        NOT NULL,
    title           text        NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, conversation_id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES ct.users (tenant_id, user_id) ON DELETE CASCADE
);
CREATE INDEX assistant_conversations_user ON ct.assistant_conversations (tenant_id, user_id, updated_at DESC);

CREATE TABLE ct.assistant_messages (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id(),
    message_id      uuid        NOT NULL DEFAULT gen_random_uuid(),
    conversation_id uuid        NOT NULL,
    role            text        NOT NULL CHECK (role IN ('user', 'assistant')),
    content         text        NOT NULL DEFAULT '' CHECK (length(content) <= 20000),
    status          text        NOT NULL DEFAULT 'done' CHECK (status IN ('pending', 'done', 'refused', 'failed')),
    citations       jsonb       NOT NULL DEFAULT '[]',
    permissions     text[]      NOT NULL DEFAULT '{}',
    -- clock_timestamp: a question and its pending answer are written in one
    -- transaction and must keep their order.
    created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    answered_at     timestamptz,
    PRIMARY KEY (tenant_id, message_id),
    FOREIGN KEY (tenant_id, conversation_id) REFERENCES ct.assistant_conversations (tenant_id, conversation_id) ON DELETE CASCADE
);
CREATE INDEX assistant_messages_conversation ON ct.assistant_messages (tenant_id, conversation_id, created_at);

-- One row per answered, refused, blocked or failed question.
CREATE TABLE ct.assistant_usage (
    tenant_id      text           NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    usage_id       uuid           NOT NULL DEFAULT gen_random_uuid(),
    message_id     uuid           NOT NULL,
    user_id        uuid           NOT NULL,
    model_id       text           NOT NULL DEFAULT '' CHECK (length(model_id) <= 300),
    region         text           NOT NULL DEFAULT '' CHECK (length(region) <= 32),
    prompt_version text           NOT NULL DEFAULT '' CHECK (length(prompt_version) <= 32),
    input_tokens   integer        NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens  integer        NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cost           numeric(38,10), -- NULL when no price is configured
    latency_ms     integer        NOT NULL DEFAULT 0 CHECK (latency_ms >= 0),
    tool_rounds    integer        NOT NULL DEFAULT 0 CHECK (tool_rounds >= 0),
    tools          text[]         NOT NULL DEFAULT '{}',
    outcome        text           NOT NULL CHECK (outcome IN ('answered', 'refused', 'blocked', 'failed')),
    reason         text           NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    created_at     timestamptz    NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, usage_id)
);
CREATE INDEX assistant_usage_time ON ct.assistant_usage (tenant_id, created_at);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['assistant_conversations', 'assistant_messages', 'assistant_usage']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON ct.%I TO ct_app_rw', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE ct.assistant_usage;
DROP TABLE ct.assistant_messages;
DROP TABLE ct.assistant_conversations;
