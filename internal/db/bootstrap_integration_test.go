//go:build integration

package db_test

import (
	"context"
	"net/url"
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

// TestBootstrapEntraRolesWithoutSuperuser follows the Azure path (ADR-0015)
// with an administrator that, like the Microsoft Entra administrator of a
// flexible server, has CREATEROLE and CREATEDB but is not a superuser. The
// roles are created here with passwords; on Azure the Entra extension
// creates them (PrepareEntra), which a local server cannot do.
func TestBootstrapEntraRolesWithoutSuperuser(t *testing.T) {
	ctx := context.Background()
	adminURL := dbtest.Start(t)
	super := dbtest.Open(t, adminURL)
	dbtest.Exec(t, super, `CREATE ROLE entra_admin LOGIN CREATEROLE CREATEDB PASSWORD 'admin-test-only'`)
	admin := dbtest.Open(t, dbtest.WithUser(t, adminURL, "entra_admin", "admin-test-only"))
	dbtest.Exec(t, admin,
		`CREATE ROLE ct_owner LOGIN PASSWORD 'owner-test-only'`,
		`CREATE ROLE ct_app_api LOGIN PASSWORD 'api-test-only'`,
		`CREATE ROLE ct_app_ingest LOGIN PASSWORD 'ingest-test-only'`,
		`CREATE ROLE ct_app_rw NOLOGIN`,
		`GRANT ct_owner TO CURRENT_USER`,
		`CREATE DATABASE ctapp OWNER ct_owner`,
	)
	appDB := func(user, password string) string {
		u, err := url.Parse(dbtest.WithUser(t, adminURL, user, password))
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/ctapp"
		return u.String()
	}
	adminApp := dbtest.Open(t, appDB("entra_admin", "admin-test-only"))
	for range 2 { // idempotent
		if err := db.BootstrapEntraRoles(ctx, adminApp, "ct_owner", []string{"ct_app_api", "ct_app_ingest"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.BootstrapEntraRoles(ctx, adminApp, "ct_owner", []string{"ct_app_rw"}); err == nil {
		t.Error("the group role was accepted as a login")
	}
	owner := dbtest.Open(t, appDB("ct_owner", "owner-test-only"))
	dbtest.MigrateUp(t, owner)
	if err := db.VerifyTenantIsolation(ctx, owner); err != nil {
		t.Fatal(err)
	}
	for _, login := range [][2]string{{"ct_app_api", "api-test-only"}, {"ct_app_ingest", "ingest-test-only"}} {
		app := dbtest.Open(t, appDB(login[0], login[1]))
		var n int
		if err := app.QueryRow(ctx, `SELECT count(*) FROM ct.tenants`).Scan(&n); err != nil {
			t.Fatalf("%s must read the tenant registry through ct_app_rw: %v", login[0], err)
		}
	}
}
