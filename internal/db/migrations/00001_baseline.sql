-- Baseline schema: tenant registry (control plane), tenant-scoped settings and
-- the row level security primitives every tenant-scoped table must use.
--
-- Rules for every later migration (checked by `migrate verify`):
--   * A table with a tenant_id column is tenant-scoped unless it is listed as a
--     control-plane table in internal/db/isolation.go.
--   * Tenant-scoped tables ENABLE and FORCE row level security and have a
--     policy based on ct.current_tenant_id().
--   * Privileges are granted explicitly to ct_app_rw; there are no default
--     privileges.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_app_rw') THEN
        CREATE ROLE ct_app_rw NOLOGIN;
    END IF;
END
$$;
-- +goose StatementEnd

CREATE SCHEMA ct;
REVOKE ALL ON SCHEMA ct FROM PUBLIC;
GRANT USAGE ON SCHEMA ct TO ct_app_rw;

-- Tenant of the current transaction, set with set_config('ct.tenant_id', ..., true).
-- Returns NULL when no tenant is set, so policies match no rows.
CREATE FUNCTION ct.current_tenant_id() RETURNS text
    LANGUAGE sql
    STABLE
    PARALLEL SAFE
AS $$
    SELECT nullif(current_setting('ct.tenant_id', true), '')
$$;

CREATE TABLE ct.tenants (
    tenant_id    text        PRIMARY KEY
        CHECK (tenant_id ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
    display_name text        NOT NULL CHECK (length(display_name) BETWEEN 1 AND 200),
    status       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE ct.tenants IS 'Control plane: tenant registry. Not subject to RLS; the application role can only read it.';
GRANT SELECT ON ct.tenants TO ct_app_rw;

CREATE TABLE ct.tenant_settings (
    tenant_id  text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    key        text        NOT NULL CHECK (key ~ '^[a-z][a-z0-9_.]{0,127}$'),
    value      jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, key)
);
COMMENT ON TABLE ct.tenant_settings IS 'Tenant-scoped feature and configuration values.';
ALTER TABLE ct.tenant_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE ct.tenant_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ct.tenant_settings
    USING (tenant_id = ct.current_tenant_id())
    WITH CHECK (tenant_id = ct.current_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON ct.tenant_settings TO ct_app_rw;

-- +goose Down
DROP TABLE ct.tenant_settings;
DROP TABLE ct.tenants;
DROP FUNCTION ct.current_tenant_id();
DROP SCHEMA ct;
-- The ct_app_rw role is cluster-wide and may be shared by other databases, so it is not dropped.
