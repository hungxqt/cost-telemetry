// Command migrate manages the database schema and bootstrap data. It connects
// with the owner role (CT_MIGRATION_DATABASE_*) and runs as a one-off job
// before every deployment (ADR-0010).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/demo"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

const usage = `usage: migrate <command> [flags]

commands:
  up                                   apply pending migrations, then verify tenant isolation
  status                               list applied and pending migrations
  verify                               verify tenant isolation invariants only
  verify-integrity [-tenant T]         verify tenant isolation, every audit chain, the content hash of every
                                       chargeback version and the SHA-256 of every report file; prints the
                                       latest audit event per tenant (RPO of a restore drill)
  down-to -version N -confirm          roll back to version N (refused in stg and prod)
  bootstrap-tenant -id ID -name NAME   create or rename a tenant (idempotent)
  bootstrap-roles                      create ct_owner, ct_app_rw and ct_app with the RDS master
                                       user (CT_BOOTSTRAP_DATABASE_*); run once per cell
  bootstrap-admin -tenant T -email E [-name N]
                                       make a user tenant_admin without approval (first admin)
  configure-sso -tenant T -issuer URL -client-id ID [-client-secret-ref env:VAR|aws-sm:ARN]
                [-domains a.com,b.com] [-roles-claim groups -role-map value=role,...]
                                       set the tenant's OIDC provider
  breakglass-issue -tenant T -email E [-name N] [-roles tenant_admin] [-hours 4] [-secret-arn ARN]
                                       issue time-limited password + TOTP credentials (ADR-0008);
                                       outside local they are written to the Secrets Manager secret
  breakglass-revoke -tenant T -email E revoke break-glass credentials and end the user's sessions
  seed-demo -tenant T [-period YYYY-MM]
                                       fill a tenant that has cost data with demo users, cost centers, a
                                       closed and approved period, a budget, tickets and reports (local
                                       and dev only; the default period is last month)
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, out, errOut io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(errOut, usage)
		return errors.New("missing command")
	}
	cmd, cmdArgs := args[0], args[1:]
	switch cmd {
	case "up", "status", "verify", "verify-integrity", "down-to", "bootstrap-tenant", "bootstrap-roles", "bootstrap-admin", "configure-sso",
		"breakglass-issue", "breakglass-revoke", "seed-demo":
	default:
		_, _ = fmt.Fprint(errOut, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}

	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "migrate", lookup, out)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	prefix := "CT_MIGRATION_DATABASE"
	if cmd == "bootstrap-roles" {
		prefix = "CT_BOOTSTRAP_DATABASE"
	}
	dbCfg, err := config.LoadDatabase(lookup, prefix)
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-migrate")
	if err != nil {
		return err
	}
	defer pool.Close()

	switch cmd {
	case "up":
		return up(ctx, rt, pool)
	case "status":
		return status(ctx, pool, out)
	case "verify":
		if err := db.VerifyTenantIsolation(ctx, pool); err != nil {
			return err
		}
		rt.Logger.InfoContext(ctx, "tenant isolation verified")
		return nil
	case "verify-integrity":
		return verifyIntegrity(ctx, rt, pool, cmdArgs, out, errOut)
	case "down-to":
		return downTo(ctx, rt, pool, cmdArgs, errOut)
	case "bootstrap-admin", "configure-sso":
		return tenantAdminCommand(ctx, rt, pool, cmd, cmdArgs, errOut)
	case "breakglass-issue", "breakglass-revoke":
		return breakglass(ctx, rt, pool, cmd, cmdArgs, lookup, out, errOut)
	case "seed-demo":
		return seedDemo(ctx, rt, pool, cmdArgs, out, errOut)
	case "bootstrap-roles":
		iam, err := db.BootstrapRoles(ctx, pool)
		if err != nil {
			return err
		}
		rt.Logger.InfoContext(ctx, "database roles ready", slog.Bool("iam_authentication", iam))
		return nil
	default:
		return bootstrapTenant(ctx, rt, pool, cmdArgs, errOut)
	}
}

func migrator(pool *pgxpool.Pool) (*goose.Provider, func(), error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	p, err := db.NewMigrator(sqlDB)
	if err != nil {
		_ = sqlDB.Close()
		return nil, nil, err
	}
	return p, func() { _ = sqlDB.Close() }, nil
}

func up(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool) error {
	p, closeDB, err := migrator(pool)
	if err != nil {
		return err
	}
	defer closeDB()

	results, err := p.Up(ctx)
	for _, r := range results {
		rt.Logger.InfoContext(ctx, "migration applied",
			slog.Int64("schema_version", r.Source.Version),
			slog.String("file", r.Source.Path),
			slog.Duration("duration", r.Duration))
	}
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	if err := db.VerifyTenantIsolation(ctx, pool); err != nil {
		return err
	}
	current, _, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	rt.Logger.InfoContext(ctx, "schema up to date", slog.Int64("schema_version", current), slog.Int("applied", len(results)))
	return nil
}

func status(ctx context.Context, pool *pgxpool.Pool, out io.Writer) error {
	p, closeDB, err := migrator(pool)
	if err != nil {
		return err
	}
	defer closeDB()

	statuses, err := p.Status(ctx)
	if err != nil {
		return fmt.Errorf("read migration status: %w", err)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "VERSION\tSTATE\tAPPLIED AT\tFILE")
	for _, s := range statuses {
		applied := "-"
		if !s.AppliedAt.IsZero() {
			applied = s.AppliedAt.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", s.Source.Version, s.State, applied, s.Source.Path)
	}
	return tw.Flush()
}

func downTo(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("down-to", flag.ContinueOnError)
	fs.SetOutput(errOut)
	version := fs.Int64("version", -1, "target schema version")
	confirm := fs.Bool("confirm", false, "confirm that data in rolled-back tables may be lost")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if rt.Base.Environment.Strict() {
		return fmt.Errorf("down-to is not allowed in %s: ship a new forward migration instead", rt.Base.Environment)
	}
	if *version < 0 || !*confirm {
		return errors.New("down-to requires -version N and -confirm")
	}

	p, closeDB, err := migrator(pool)
	if err != nil {
		return err
	}
	defer closeDB()
	results, err := p.DownTo(ctx, *version)
	for _, r := range results {
		rt.Logger.InfoContext(ctx, "migration rolled back", slog.Int64("schema_version", r.Source.Version), slog.String("file", r.Source.Path))
	}
	if err != nil {
		return fmt.Errorf("roll back migrations: %w", err)
	}
	return nil
}

func bootstrapTenant(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("bootstrap-tenant", flag.ContinueOnError)
	fs.SetOutput(errOut)
	rawID := fs.String("id", "", "tenant id (lowercase letters, digits, hyphens)")
	name := fs.String("name", "", "display name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, err := tenancy.ParseID(*rawID)
	if err != nil {
		return err
	}
	if *name == "" {
		return errors.New("bootstrap-tenant requires -name")
	}
	t, err := dbgen.New(pool).UpsertTenant(ctx, dbgen.UpsertTenantParams{TenantID: id.String(), DisplayName: *name})
	if err != nil {
		return fmt.Errorf("upsert tenant: %w", err)
	}
	rt.Logger.InfoContext(ctx, "tenant ready", slog.String("tenant_id", t.TenantID), slog.String("status", t.Status))
	return nil
}

// tenantAdminCommand runs the operator commands that prepare a tenant's sign-in.
func tenantAdminCommand(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, cmd string, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	email := fs.String("email", "", "e-mail of the first administrator (bootstrap-admin)")
	name := fs.String("name", "", "display name (bootstrap-admin)")
	issuer := fs.String("issuer", "", "OIDC issuer URL (configure-sso)")
	clientID := fs.String("client-id", "", "OIDC client ID")
	secretRef := fs.String("client-secret-ref", "", "env:<VARIABLE> or aws-sm:<secret ARN>; empty for a public client")
	domains := fs.String("domains", "", "comma-separated e-mail domains allowed to sign in (empty: any)")
	rolesClaim := fs.String("roles-claim", "", "ID token claim that carries groups or roles (optional)")
	roleMap := fs.String("role-map", "", "comma-separated <claim value>=<role> pairs, with -roles-claim")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	operator := "operator"
	if u, ok := os.LookupEnv("USER"); ok && u != "" {
		operator = "operator:" + u
	}
	if cmd == "bootstrap-admin" {
		id, err := identity.BootstrapAdmin(ctx, pool, tenant, operator, *email, *name)
		if err != nil {
			return err
		}
		rt.Logger.InfoContext(ctx, "tenant administrator ready", slog.String("tenant_id", tenant.String()), slog.String("user_id", id))
		return nil
	}
	mapping := map[string]string{}
	for _, pair := range strings.Split(*roleMap, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		if _, err := rbac.ParseRole(v); !ok || err != nil {
			return fmt.Errorf("invalid -role-map entry %q: use <claim value>=<role>", pair)
		}
		mapping[k] = v
	}
	if len(mapping) > 0 && *rolesClaim == "" {
		return errors.New("-role-map needs -roles-claim")
	}
	var domainList []string
	for _, d := range strings.Split(*domains, ",") {
		if d = strings.TrimSpace(d); d != "" {
			domainList = append(domainList, strings.ToLower(d))
		}
	}
	id, err := identity.ConfigureSSO(ctx, pool, tenant, operator, identity.SSO{
		Issuer: *issuer, ClientID: *clientID, ClientSecretRef: *secretRef, AllowedEmailDomains: domainList,
		RolesClaim: *rolesClaim, RoleMapping: mapping,
	})
	if err != nil {
		return err
	}
	rt.Logger.InfoContext(ctx, "single sign-on configured", slog.String("tenant_id", tenant.String()), slog.String("issuer", id))
	return nil
}

// breakglass issues or revokes emergency credentials. The password and TOTP
// secret are shown once: printed only in local, otherwise stored in a
// Secrets Manager secret that operators read with their own IAM identity, so
// they never appear in task logs.
func breakglass(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, cmd string, args []string,
	lookup config.LookupFunc, out, errOut io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	email := fs.String("email", "", "e-mail of the break-glass user")
	name := fs.String("name", "Break-glass", "display name of a new user")
	roles := fs.String("roles", "tenant_admin", "comma-separated roles granted without approval")
	hours := fs.Int("hours", 4, "validity in hours (at most 24)")
	secretARN := fs.String("secret-arn", "", "Secrets Manager secret that receives the credentials")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	operator := "operator"
	if u, ok := os.LookupEnv("USER"); ok && u != "" {
		operator = "operator:" + u
	}
	if cmd == "breakglass-revoke" {
		if err := identity.RevokeBreakglass(ctx, pool, tenant, operator, *email); err != nil {
			return err
		}
		rt.Logger.WarnContext(ctx, "break-glass credentials revoked", slog.String("tenant_id", tenant.String()), slog.String("alarm", "breakglass_used"))
		return nil
	}
	if *secretARN == "" && rt.Base.Environment != config.EnvLocal {
		return errors.New("-secret-arn is required outside CT_ENVIRONMENT=local, so that credentials never reach the logs")
	}
	var roleList []string
	for _, r := range strings.Split(*roles, ",") {
		if r = strings.TrimSpace(r); r != "" {
			roleList = append(roleList, r)
		}
	}
	creds, err := identity.IssueBreakglass(ctx, pool, tenant, operator, *email, *name, roleList, time.Duration(*hours)*time.Hour)
	if err != nil {
		return err
	}
	// The credentials are meant for the operator: printed in local, stored in Secrets Manager otherwise.
	raw, err := json.MarshalIndent(creds, "", "  ") //nolint:gosec // see above
	if err != nil {
		return err
	}
	rt.Logger.WarnContext(ctx, "break-glass credentials issued", slog.String("tenant_id", tenant.String()),
		slog.Time("expires_at", creds.ExpiresAt), slog.String("alarm", "breakglass_used"))
	if *secretARN == "" {
		_, err = fmt.Fprintf(out, "%s\n", raw)
		return err
	}
	region, _ := lookup("CT_AWS_REGION")
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return fmt.Errorf("load AWS configuration: %w", err)
	}
	if _, err := secretsmanager.NewFromConfig(awsCfg).PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(*secretARN), SecretString: aws.String(string(raw)),
	}); err != nil {
		return fmt.Errorf("store credentials in Secrets Manager: %w", err)
	}
	rt.Logger.InfoContext(ctx, "break-glass credentials stored", slog.String("secret_arn", *secretARN))
	return nil
}

// seedDemo writes demo workflow data into a tenant that already has cost
// data (internal/demo). It is refused in stg and prod.
func seedDemo(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("seed-demo", flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	periodFlag := fs.String("period", "", "billing period to close, YYYY-MM (default: last month)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env := rt.Base.Environment; env != config.EnvLocal && env != config.EnvDev {
		return fmt.Errorf("seed-demo is allowed only with CT_ENVIRONMENT=local or dev, not %s", env)
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	opts := demo.Options{Tenant: tenant, Logger: rt.Logger}
	if *periodFlag != "" {
		if opts.Period, err = time.Parse("2006-01", *periodFlag); err != nil {
			return fmt.Errorf("-period must be YYYY-MM: %w", err)
		}
	}
	res, err := demo.NewSeeder(pool, rt.Logger).Seed(ctx, opts)
	if errors.Is(err, demo.ErrSeeded) {
		rt.Logger.InfoContext(ctx, "demo data already present; nothing to do", slog.String("tenant_id", tenant.String()))
		return nil
	}
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}

// tenantIntegrity is the result of verify-integrity for one tenant.
type tenantIntegrity struct {
	Tenant      string             `json:"tenant_id"`
	Audit       audit.Verification `json:"audit"`
	LatestEvent time.Time          `json:"latest_audit_event"`
	Versions    chargeback.Check   `json:"chargeback_versions"`
	Reports     report.Check       `json:"report_files"`
	OK          bool               `json:"ok"`
}

// verifyIntegrity re-checks the data whose integrity is provable: after a
// restore, or when tampering is suspected (docs/runbooks/restore.md).
func verifyIntegrity(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("verify-integrity", flag.ContinueOnError)
	fs.SetOutput(errOut)
	only := fs.String("tenant", "", "tenant ID (default: every active tenant)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := db.VerifyTenantIsolation(ctx, pool); err != nil {
		return err
	}
	var tenants []string
	if *only != "" {
		t, err := tenancy.ParseID(*only)
		if err != nil {
			return err
		}
		tenants = []string{t.String()}
	} else {
		var err error
		if tenants, err = dbgen.New(pool).ListActiveTenantIDs(ctx); err != nil {
			return err
		}
	}
	results := []tenantIntegrity{}
	failed := 0
	for _, id := range tenants {
		t := tenancy.ID(id)
		r := tenantIntegrity{Tenant: id}
		var err error
		if r.Audit, err = audit.Verify(ctx, pool, t); err != nil {
			return fmt.Errorf("tenant %s: audit: %w", id, err)
		}
		if err := db.InTenant(ctx, pool, t, func(q *dbgen.Queries) error {
			r.LatestEvent, err = q.LatestAuditEventTime(ctx)
			return err
		}); err != nil {
			return fmt.Errorf("tenant %s: %w", id, err)
		}
		if r.Versions, err = chargeback.VerifyVersions(ctx, pool, t); err != nil {
			return fmt.Errorf("tenant %s: chargeback: %w", id, err)
		}
		if r.Reports, err = report.VerifyFiles(ctx, pool, t); err != nil {
			return fmt.Errorf("tenant %s: reports: %w", id, err)
		}
		r.OK = r.Audit.Valid && len(r.Versions.Failed) == 0 && len(r.Reports.Failed) == 0
		if !r.OK {
			failed++
			rt.Logger.ErrorContext(ctx, "integrity check failed", slog.String("tenant_id", id), slog.Bool("audit_valid", r.Audit.Valid),
				slog.Int64("audit_broken_at", r.Audit.BrokenAt), slog.Any("versions_failed", r.Versions.Failed),
				slog.Any("report_files_failed", r.Reports.Failed))
		}
		results = append(results, r)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(results); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("integrity check failed for %d of %d tenants", failed, len(results))
	}
	rt.Logger.InfoContext(ctx, "integrity verified", slog.Int("tenants", len(results)))
	return nil
}
