//go:build integration

package db_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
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

// TestBootstrapGroupRolesForServiceAccountLogins follows the GCP path
// (ADR-0016): Cloud SQL creates the service account logins; an administrator
// with CREATEROLE (like cloudsqlsuperuser) grants the group roles, and the
// migrate login runs migrations after SET ROLE ct_owner, so ct_owner owns
// every object.
func TestBootstrapGroupRolesForServiceAccountLogins(t *testing.T) {
	ctx := context.Background()
	adminURL := dbtest.Start(t)
	super := dbtest.Open(t, adminURL)
	const migrate, api = "ct-a-dev-migrate@contoso-costs.iam", "ct-a-dev-api@contoso-costs.iam"
	dbtest.Exec(t, super,
		`CREATE ROLE cloudsql_admin LOGIN CREATEROLE CREATEDB PASSWORD 'admin-test-only'`,
		`CREATE ROLE "`+migrate+`" LOGIN PASSWORD 'migrate-test-only'`,
		`CREATE ROLE "`+api+`" LOGIN PASSWORD 'api-test-only'`,
		`ALTER DATABASE ct OWNER TO cloudsql_admin`,
		`ALTER SCHEMA public OWNER TO cloudsql_admin`,
	)
	admin := dbtest.Open(t, dbtest.WithUser(t, adminURL, "cloudsql_admin", "admin-test-only"))
	for range 2 { // idempotent
		if err := db.BootstrapGroupRoles(ctx, admin, []string{migrate}, []string{api}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.BootstrapGroupRoles(ctx, admin, []string{"ct_owner"}, []string{api}); err == nil {
		t.Error("a non-service-account login was accepted")
	}
	owner, err := db.Open(ctx, config.Database{URL: dbtest.WithUser(t, adminURL, migrate, "migrate-test-only"), MaxConns: 2, Role: "ct_owner"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	dbtest.MigrateUp(t, owner)
	var tableOwner string
	if err := super.QueryRow(ctx, `SELECT tableowner FROM pg_tables WHERE schemaname = 'ct' AND tablename = 'tenants'`).Scan(&tableOwner); err != nil || tableOwner != "ct_owner" {
		t.Fatalf("ct.tenants is owned by %q (%v), want ct_owner", tableOwner, err)
	}
	app := dbtest.Open(t, dbtest.WithUser(t, adminURL, api, "api-test-only"))
	var n int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM ct.tenants`).Scan(&n); err != nil {
		t.Fatalf("the api login must read the tenant registry through ct_app_rw: %v", err)
	}
}
