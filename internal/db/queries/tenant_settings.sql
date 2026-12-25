-- Tenant-scoped queries never take a tenant_id argument: row level security
-- limits every statement to the tenant set by db.InTenant.

-- name: GetTenantSetting :one
-- GetTenantSetting reads one setting of the current tenant.
SELECT key, value, updated_at
FROM ct.tenant_settings
WHERE key = $1;

-- name: ListTenantSettings :many
-- ListTenantSettings lists the settings of the current tenant.
SELECT key, value, updated_at
FROM ct.tenant_settings
ORDER BY key;

-- name: UpsertTenantSetting :one
-- UpsertTenantSetting writes a setting of the current tenant.
INSERT INTO ct.tenant_settings (key, value)
VALUES ($1, $2)
ON CONFLICT (tenant_id, key) DO UPDATE
    SET value      = EXCLUDED.value,
        updated_at = now()
RETURNING key, value, updated_at;
