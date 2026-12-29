package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// useEntraAuth sets a fresh Microsoft Entra access token of the managed
// identity as the password of every new connection to Azure Database for
// PostgreSQL (ADR-0015). The token source caches tokens until shortly before
// they expire. Entra authentication requires TLS.
func useEntraAuth(pcfg *pgxpool.Config, token func(context.Context) (string, error)) error {
	if pcfg.ConnConfig.TLSConfig == nil {
		return errors.New("database authentication with Microsoft Entra requires TLS (sslmode=require or verify-full)")
	}
	pcfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		tok, err := token(ctx)
		if err != nil {
			return fmt.Errorf("get Microsoft Entra database token: %w", err)
		}
		cc.Password = tok
		return nil
	}
	return nil
}

// EntraPrincipal maps a database login role to the object (principal) ID
// of a managed identity.
type EntraPrincipal struct {
	Role     string
	ObjectID string
}

var (
	rolePattern = regexp.MustCompile(`^ct_[a-z0-9_]{1,40}$`)
	oidPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	dbPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
)

func (p EntraPrincipal) validate() error {
	if !rolePattern.MatchString(p.Role) || p.Role == "ct_app_rw" {
		return fmt.Errorf("db: %q is not a login role name (ct_<name>)", p.Role)
	}
	if !oidPattern.MatchString(p.ObjectID) {
		return fmt.Errorf("db: object ID of %s must be a lowercase GUID", p.Role)
	}
	return nil
}

// EntraStatements returns the statements that PrepareEntra runs, in order,
// for an owner role, application logins and the application database. Each
// statement is safe to repeat. Role names and object IDs are validated, so
// they can be written as identifiers and literals.
func EntraStatements(owner EntraPrincipal, logins []EntraPrincipal, database string) ([]string, error) {
	if !dbPattern.MatchString(database) {
		return nil, fmt.Errorf("db: %q is not a database name", database)
	}
	all := append([]EntraPrincipal{owner}, logins...)
	seen := map[string]bool{}
	var out []string
	for _, p := range all {
		if err := p.validate(); err != nil {
			return nil, err
		}
		if seen[p.Role] || seen[p.ObjectID] {
			return nil, fmt.Errorf("db: role %s or its object ID is listed twice; every login needs its own identity", p.Role)
		}
		seen[p.Role], seen[p.ObjectID] = true, true
		ident := pgx.Identifier{p.Role}.Sanitize()
		// A new role is created by the Entra extension; an existing one gets
		// the security label that maps it to the identity.
		out = append(out, fmt.Sprintf(`DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%[1]s') THEN
        PERFORM pg_catalog.pgaadauth_create_principal_with_oid('%[1]s', '%[2]s', 'service', false, false);
    ELSE
        EXECUTE 'SECURITY LABEL FOR "pgaadauth" ON ROLE %[3]s IS ''aadauth,oid=%[2]s,type=service''';
    END IF;
END
$$`, p.Role, p.ObjectID, ident))
	}
	out = append(out,
		`DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_app_rw') THEN
        CREATE ROLE ct_app_rw NOLOGIN;
    END IF;
END
$$`,
		// The administrator needs the owner's privileges to create the
		// database on its behalf.
		`GRANT `+pgx.Identifier{owner.Role}.Sanitize()+` TO CURRENT_USER`,
	)
	return out, nil
}

// PrepareEntra runs on the server's "postgres" database as the Microsoft
// Entra administrator: it creates or maps the Entra login roles, the
// ct_app_rw group and, when it does not exist, the application database
// owned by the owner role. BootstrapEntraRoles then finishes in the
// application database.
func PrepareEntra(ctx context.Context, admin *pgxpool.Pool, owner EntraPrincipal, logins []EntraPrincipal, database string) error {
	stmts, err := EntraStatements(owner, logins, database)
	if err != nil {
		return err
	}
	for _, s := range stmts {
		if _, err := admin.Exec(ctx, s); err != nil {
			return fmt.Errorf("%.60s: %w", s, err)
		}
	}
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, database).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		// CREATE DATABASE cannot run in a transaction or take parameters.
		s := `CREATE DATABASE ` + pgx.Identifier{database}.Sanitize() + ` OWNER ` + pgx.Identifier{owner.Role}.Sanitize()
		if _, err := admin.Exec(ctx, s); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	return nil
}

// BootstrapEntraRoles runs in the application database after PrepareEntra:
// the owner role owns the database and schema, and every login is a member
// of ct_app_rw. It is safe to repeat.
func BootstrapEntraRoles(ctx context.Context, pool *pgxpool.Pool, owner string, logins []string) error {
	if !rolePattern.MatchString(owner) {
		return fmt.Errorf("db: %q is not a role name", owner)
	}
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var dbName string
		if err := tx.QueryRow(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
			return err
		}
		o := pgx.Identifier{owner}.Sanitize()
		stmts := []string{
			`GRANT ` + o + ` TO CURRENT_USER`,
			`ALTER DATABASE ` + pgx.Identifier{dbName}.Sanitize() + ` OWNER TO ` + o,
			`ALTER SCHEMA public OWNER TO ` + o,
		}
		for _, l := range logins {
			if !rolePattern.MatchString(l) || l == "ct_app_rw" || l == owner {
				return fmt.Errorf("db: %q is not an application login role", l)
			}
			stmts = append(stmts, `GRANT ct_app_rw TO `+pgx.Identifier{l}.Sanitize())
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		return nil
	})
}
