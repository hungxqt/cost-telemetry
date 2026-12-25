//go:build integration

// Package dbtest starts PostgreSQL in a container for integration tests and
// sets it up like production: migrations run as a non-superuser owner, and
// the application connects as a role with DML privileges only.
//
//	go test -tags=integration ./...
package dbtest

import (
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Image matches docker-compose.yml so that tests and local development use
// the same engine version.
const Image = "pgvector/pgvector:pg18"

// Env holds a migrated database and pools for the owner and application roles.
type Env struct {
	Owner    *pgxpool.Pool
	App      *pgxpool.Pool
	AdminURL string // superuser, for tests that must bypass the schema's rules
}

// New starts a database, runs every migration and creates the application role.
func New(t *testing.T) Env {
	t.Helper()
	adminURL := Start(t)
	admin := Open(t, adminURL)
	Exec(t, admin,
		`CREATE ROLE ct_owner LOGIN CREATEROLE PASSWORD 'owner-test-only'`,
		`ALTER DATABASE ct OWNER TO ct_owner`,
		`ALTER SCHEMA public OWNER TO ct_owner`,
	)
	owner := Open(t, WithUser(t, adminURL, "ct_owner", "owner-test-only"))
	MigrateUp(t, owner)
	// Production bootstrap creates the application login role the same way.
	Exec(t, owner, `CREATE ROLE ct_app LOGIN PASSWORD 'app-test-only' IN ROLE ct_app_rw`)
	app := Open(t, WithUser(t, adminURL, "ct_app", "app-test-only"))
	return Env{Owner: owner, App: app, AdminURL: adminURL}
}

// Start starts an empty database and returns the URL of its superuser.
func Start(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, Image,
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
	return adminURL
}

// Tenant registers a tenant with the owner role and returns its ID.
func (e Env) Tenant(t *testing.T, id string) tenancy.ID {
	t.Helper()
	if _, err := dbgen.New(e.Owner).UpsertTenant(context.Background(), dbgen.UpsertTenantParams{TenantID: id, DisplayName: id}); err != nil {
		t.Fatal(err)
	}
	return tenancy.ID(id)
}

// Open connects to rawURL and closes the pool when the test ends.
func Open(t *testing.T, rawURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Open(context.Background(), config.Database{URL: rawURL, MaxConns: 8}, "ct-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Exec runs statements and fails the test on the first error.
func Exec(t *testing.T, pool *pgxpool.Pool, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := pool.Exec(context.Background(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// ExecInTenant runs statements in one transaction bound to tenant. Forced row
// level security also applies to the table owner, so test fixtures that touch
// tenant rows must set the tenant like the application does.
func ExecInTenant(t *testing.T, pool *pgxpool.Pool, tenant tenancy.ID, statements ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('ct.tenant_id', $1, true)", tenant.String()); err != nil {
		t.Fatal(err)
	}
	for _, s := range statements {
		if _, err := tx.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// MigrateUp applies every migration with the owner pool.
func MigrateUp(t *testing.T, owner *pgxpool.Pool) {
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

// WithUser returns rawURL with other credentials.
func WithUser(t *testing.T, rawURL, user, password string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}
