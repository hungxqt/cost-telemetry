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
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// postgresImage matches docker-compose.yml so that tests and local development
// use the same engine version.
const postgresImage = "pgvector/pgvector:pg18"

type env struct {
	owner *pgxpool.Pool
	app   *pgxpool.Pool
}

func setup(t *testing.T) env {
	t.Helper()
	ctx := context.Background()

	ctr, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("ct"),
		tcpostgres.WithUsername("ct_admin"),
		tcpostgres.WithPassword("admin-test-only"),
		tcpostgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	adminURL, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	admin := open(t, adminURL)
	exec(t, admin,
		`CREATE ROLE ct_owner LOGIN CREATEROLE PASSWORD 'owner-test-only'`,
		`ALTER DATABASE ct OWNER TO ct_owner`,
		`ALTER SCHEMA public OWNER TO ct_owner`,
	)

	owner := open(t, withUser(t, adminURL, "ct_owner", "owner-test-only"))
	migrateUp(t, owner)
	// Production bootstrap creates the application login role the same way.
	exec(t, owner, `CREATE ROLE ct_app LOGIN PASSWORD 'app-test-only' IN ROLE ct_app_rw`)

	app := open(t, withUser(t, adminURL, "ct_app", "app-test-only"))
	return env{owner: owner, app: app}
}

func open(t *testing.T, rawURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Open(context.Background(), config.Database{URL: rawURL, MaxConns: 4}, "ct-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func withUser(t *testing.T, rawURL, user, password string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}

func exec(t *testing.T, pool *pgxpool.Pool, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := pool.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func migrateUp(t *testing.T, owner *pgxpool.Pool) {
	t.Helper()
	sqlDB := stdlib.OpenDBFromPool(owner)
	defer func() { _ = sqlDB.Close() }()
	p, err := db.NewMigrator(sqlDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(context.Background()); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
}

func TestMigrationsAreIdempotentAndReversible(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	migrateUp(t, e.owner) // second run must be a no-op
	if err := db.VerifyTenantIsolation(ctx, e.owner); err != nil {
		t.Fatal(err)
	}

	sqlDB := stdlib.OpenDBFromPool(e.owner)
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
	e := setup(t)
	ctx := context.Background()
	owner := dbgen.New(e.owner)
	for _, id := range []string{"tenant-a", "tenant-b"} {
		if _, err := owner.UpsertTenant(ctx, dbgen.UpsertTenantParams{TenantID: id, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := tenancy.ID("tenant-a"), tenancy.ID("tenant-b")

	err := db.InTenant(ctx, e.app, a, func(q *dbgen.Queries) error {
		_, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: "ai.enabled", Value: json.RawMessage(`false`)})
		return err
	})
	if err != nil {
		t.Fatalf("tenant A write: %v", err)
	}

	count := func(id tenancy.ID) int {
		var n int
		if err := db.InTenant(ctx, e.app, id, func(q *dbgen.Queries) error {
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
	if err := e.app.QueryRow(ctx, `SELECT count(*) FROM ct.tenant_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("no-context read returned %d rows (err %v)", n, err)
	}

	// Writing a row for another tenant is rejected by the policy's WITH CHECK.
	tx, err := e.app.Begin(ctx)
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
		if _, err := e.app.Exec(ctx, stmt); err == nil {
			t.Errorf("application role must not be allowed to run: %s", stmt)
		}
	}

	// The tenant setting does not leak to the next user of a pooled connection.
	var leaked *string
	if err := e.app.QueryRow(ctx, `SELECT ct.current_tenant_id()`).Scan(&leaked); err != nil || leaked != nil {
		t.Errorf("tenant context leaked outside the transaction: %v (err %v)", leaked, err)
	}
}

func TestVerifyTenantIsolationDetectsUnprotectedTable(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	exec(t, e.owner, `CREATE TABLE ct.unprotected (tenant_id text NOT NULL, note text)`)
	if err := db.VerifyTenantIsolation(ctx, e.owner); err == nil {
		t.Fatal("expected the unprotected table to be reported")
	}
}

func TestNumericRoundTripIsExact(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	want, err := money.Parse("12345678901234567890123456.0123456789")
	if err != nil {
		t.Fatal(err)
	}
	var got money.Decimal
	if err := e.app.QueryRow(ctx, `SELECT $1::numeric(38,10)`, want).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("round trip changed the value: %s != %s", got, want)
	}
}
