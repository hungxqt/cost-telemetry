package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// controlPlaneTables lists tables in schema ct that have a tenant_id column but
// are deliberately not tenant-scoped. Adding a table here needs a design review.
var controlPlaneTables = map[string]bool{
	"tenants": true,
}

// VerifyTenantIsolation checks that every table in schema ct with a tenant_id
// column, other than the control-plane tables, enables and forces row level
// security and has at least one policy. It runs after every migration so that
// a deployment fails before an unprotected table can receive data.
func VerifyTenantIsolation(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `
SELECT c.relname,
       c.relrowsecurity,
       c.relforcerowsecurity,
       EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid) AS has_policy
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'ct'
  AND c.relkind IN ('r', 'p')
  AND EXISTS (
      SELECT 1 FROM pg_attribute a
      WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped
  )
ORDER BY c.relname`)
	if err != nil {
		return fmt.Errorf("query table catalog: %w", err)
	}
	defer rows.Close()

	var problems []string
	for rows.Next() {
		var (
			name                          string
			rowSecurity, force, hasPolicy bool
		)
		if err := rows.Scan(&name, &rowSecurity, &force, &hasPolicy); err != nil {
			return fmt.Errorf("scan table catalog: %w", err)
		}
		if controlPlaneTables[name] {
			continue
		}
		var missing []string
		if !rowSecurity {
			missing = append(missing, "ENABLE ROW LEVEL SECURITY")
		}
		if !force {
			missing = append(missing, "FORCE ROW LEVEL SECURITY")
		}
		if !hasPolicy {
			missing = append(missing, "a policy")
		}
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("ct.%s lacks %s", name, strings.Join(missing, ", ")))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read table catalog: %w", err)
	}
	if len(problems) > 0 {
		return errors.New("tenant isolation check failed: " + strings.Join(problems, "; "))
	}
	return nil
}
