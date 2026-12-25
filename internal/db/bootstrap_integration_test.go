//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
)

// TestBootstrapRolesPreparesAFreshDatabase follows the AWS path: the master
// user creates the roles, then migrations run as ct_owner.
func TestBootstrapRolesPreparesAFreshDatabase(t *testing.T) {
	ctx := context.Background()
	adminURL := dbtest.Start(t)
	admin := dbtest.Open(t, adminURL)
	for range 2 { // idempotent
		iam, err := db.BootstrapRoles(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		if iam {
			t.Error("rds_iam does not exist outside RDS")
		}
	}
	// Locally the logins get passwords; on RDS they use IAM tokens.
	dbtest.Exec(t, admin, `ALTER ROLE ct_owner PASSWORD 'owner-test-only'`, `ALTER ROLE ct_app PASSWORD 'app-test-only'`)
	owner := dbtest.Open(t, dbtest.WithUser(t, adminURL, "ct_owner", "owner-test-only"))
	dbtest.MigrateUp(t, owner)
	if err := db.VerifyTenantIsolation(ctx, owner); err != nil {
		t.Fatal(err)
	}
	app := dbtest.Open(t, dbtest.WithUser(t, adminURL, "ct_app", "app-test-only"))
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM ct.tenants`).Scan(&n); err != nil {
		t.Fatalf("ct_app must read the tenant registry through ct_app_rw: %v", err)
	}
}
