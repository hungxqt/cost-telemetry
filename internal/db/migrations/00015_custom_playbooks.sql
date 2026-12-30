-- Optimization Playbooks, playbooks of the tenant (ADR-0017).
--
-- A tenant registers playbooks under the custom. prefix. A definition is a
-- declaration: named built-in checks, placeholders and the name of an
-- automation in the tenant's own account. It holds no code. A version never
-- changes after it is registered; a change is a new version, and a plan
-- records the hash of the version it was built from.
--
-- Mappings choose the default playbook of a kind of recommendation.

-- +goose Up

CREATE TABLE ct.playbooks (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    playbook_id  text        NOT NULL CHECK (playbook_id ~ '^custom(\.[a-z0-9][a-z0-9-]*){1,4}$'),
    version      integer     NOT NULL CHECK (version >= 1),
    provider     text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    definition   jsonb       NOT NULL,
    content_hash text        NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    status       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),
    created_by   uuid        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    retired_at   timestamptz,
    PRIMARY KEY (tenant_id, playbook_id, version),
    FOREIGN KEY (tenant_id, created_by) REFERENCES ct.users (tenant_id, user_id)
);

-- +goose StatementBegin
CREATE FUNCTION ct.playbooks_immutable() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.definition IS DISTINCT FROM OLD.definition OR NEW.content_hash IS DISTINCT FROM OLD.content_hash
        OR NEW.playbook_id IS DISTINCT FROM OLD.playbook_id OR NEW.version IS DISTINCT FROM OLD.version
        OR NEW.provider IS DISTINCT FROM OLD.provider OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id THEN
        RAISE EXCEPTION 'a playbook version is immutable; register a new version'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER playbooks_immutable BEFORE UPDATE ON ct.playbooks
    FOR EACH ROW EXECUTE FUNCTION ct.playbooks_immutable();

CREATE TABLE ct.playbook_mappings (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    provider      text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    resource_type text        NOT NULL CHECK (length(resource_type) BETWEEN 1 AND 100),
    action_type   text        NOT NULL CHECK (length(action_type) BETWEEN 1 AND 64),
    playbook_id   text        NOT NULL CHECK (playbook_id ~ '^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*){1,4}$'),
    -- Parameter values proposed when a plan is created.
    defaults      jsonb       NOT NULL DEFAULT '{}',
    updated_by    uuid        NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, provider, resource_type, action_type),
    FOREIGN KEY (tenant_id, updated_by) REFERENCES ct.users (tenant_id, user_id)
);

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['playbooks', 'playbook_mappings']
    LOOP
        EXECUTE format('ALTER TABLE ct.%I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE ct.%I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON ct.%I USING (tenant_id = ct.current_tenant_id()) '
                       'WITH CHECK (tenant_id = ct.current_tenant_id())', t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- A playbook version is kept for the plans that name it: retired, not deleted.
GRANT SELECT, INSERT, UPDATE ON ct.playbooks TO ct_app_rw;
GRANT SELECT, INSERT, UPDATE, DELETE ON ct.playbook_mappings TO ct_app_rw;

-- +goose Down
DROP TABLE ct.playbook_mappings;
DROP TABLE ct.playbooks;
DROP FUNCTION ct.playbooks_immutable();
