-- name: GetTenant :one
-- GetTenant reads the control-plane tenant registry (not tenant-scoped).
SELECT tenant_id, display_name, status, created_at, updated_at
FROM ct.tenants
WHERE tenant_id = $1;

-- name: UpsertTenant :one
-- UpsertTenant creates or renames a tenant. Only the migration role may write ct.tenants.
INSERT INTO ct.tenants (tenant_id, display_name)
VALUES ($1, $2)
ON CONFLICT (tenant_id) DO UPDATE
    SET display_name = EXCLUDED.display_name,
        updated_at   = now()
RETURNING tenant_id, display_name, status, created_at, updated_at;

-- name: ListActiveTenantIDs :many
-- ListActiveTenantIDs is used by background workers, which serve every tenant of the cell.
SELECT tenant_id FROM ct.tenants WHERE status = 'active' ORDER BY tenant_id;
