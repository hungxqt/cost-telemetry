//go:build integration

// Integration tests run against a real PostgreSQL in a container:
//
//	go test -tags=integration ./internal/db/...
//
// They model production roles: migrations run as a non-superuser owner and
// the application connects as a role that only has DML privileges.
package db_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func TestMigrationsAreIdempotentAndReversible(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()

	dbtest.MigrateUp(t, e.Owner) // second run must be a no-op
	if err := db.VerifyTenantIsolation(ctx, e.Owner); err != nil {
		t.Fatal(err)
	}

	sqlDB := stdlib.OpenDBFromPool(e.Owner)
	defer func() { _ = sqlDB.Close() }()
	p, err := db.NewMigrator(sqlDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

func TestRowLevelSecurityIsolatesTenants(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	owner := dbgen.New(e.Owner)
	for _, id := range []string{"tenant-a", "tenant-b"} {
		if _, err := owner.UpsertTenant(ctx, dbgen.UpsertTenantParams{TenantID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := tenancy.ID("tenant-a"), tenancy.ID("tenant-b")

	err := db.InTenant(ctx, e.App, a, func(q *dbgen.Queries) error {
		_, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: "ai.enabled", Value: json.RawMessage(`false`)})
		return err
	})
	if err != nil {
		t.Fatalf("tenant A write: %v", err)
	}

	count := func(id tenancy.ID) int {
		var n int
		if err := db.InTenant(ctx, e.App, id, func(q *dbgen.Queries) error {
			rows, err := q.ListTenantSettings(ctx)
			n = len(rows)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(a); got != 1 {
		t.Errorf("tenant A sees %d settings, want 1", got)
	}
	if got := count(b); got != 0 {
		t.Errorf("tenant B sees %d settings of tenant A", got)
	}

	// Without a tenant context the application role sees nothing.
	var n int
	if err := e.App.QueryRow(ctx, `SELECT count(*) FROM ct.tenant_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("no-context read returned %d rows (err %v)", n, err)
	}

	// Writing a row for another tenant is rejected by the policy's WITH CHECK.
	tx, err := e.App.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('ct.tenant_id', 'tenant-a', true)`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO ct.tenant_settings (tenant_id, key, value) VALUES ('tenant-b', 'x', '1')`)
	_ = tx.Rollback(ctx)
	if err == nil {
		t.Error("cross-tenant insert must fail")
	}

	// The application role can neither disable RLS nor write the tenant registry.
	for _, stmt := range []string{
		`ALTER TABLE ct.tenant_settings DISABLE ROW LEVEL SECURITY`,
		`INSERT INTO ct.tenants (tenant_id, display_name) VALUES ('tenant-c', 'c')`,
	} {
		if _, err := e.App.Exec(ctx, stmt); err == nil {
			t.Errorf("application role must not be allowed to run: %s", stmt)
		}
	}

	// The tenant setting does not leak to the next user of a pooled connection.
	var leaked *string
	if err := e.App.QueryRow(ctx, `SELECT ct.current_tenant_id()`).Scan(&leaked); err != nil || leaked != nil {
		t.Errorf("tenant context leaked outside the transaction: %v (err %v)", leaked, err)
	}
}

func TestVerifyTenantIsolationDetectsUnprotectedTable(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	dbtest.Exec(t, e.Owner, `CREATE TABLE ct.unprotected (tenant_id text NOT NULL, note text)`)
	if err := db.VerifyTenantIsolation(ctx, e.Owner); err == nil {
		t.Fatal("expected the unprotected table to be reported")
	}
}

func TestNumericRoundTripIsExact(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	want, err := money.Parse("12345678901234567890123456.0123456789")
	if err != nil {
		t.Fatal(err)
	}
	var got money.Decimal
	if err := e.App.QueryRow(ctx, `SELECT $1::numeric(38,10)`, want).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("round trip changed the value: %s != %s", got, want)
	}
}
