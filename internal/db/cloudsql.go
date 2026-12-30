package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// useCloudSQLIAM sets a fresh Google access token of the runtime's service
// account as the password of every new connection to Cloud SQL (ADR-0016).
// The login is the service account's e-mail without .gserviceaccount.com.
func useCloudSQLIAM(pcfg *pgxpool.Config, token func(context.Context) (string, error)) error {
	if pcfg.ConnConfig.TLSConfig == nil {
		return errors.New("database authentication with Cloud SQL IAM requires TLS (sslmode=require or verify-full)")
	}
	pcfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		tok, err := token(ctx)
		if err != nil {
			return fmt.Errorf("get Cloud SQL IAM token: %w", err)
		}
		cc.Password = tok
		return nil
	}
	return nil
}

// useRole makes every new connection switch to a group role, so that the
// objects a login creates belong to that role.
func useRole(pcfg *pgxpool.Config, role string) {
	next := pcfg.AfterConnect
	pcfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		if next != nil {
			if err := next(ctx, c); err != nil {
				return err
			}
		}
		if _, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("set role %s: %w", role, err)
		}
		return nil
	}
}

// iamLoginPattern matches the Cloud SQL login of a service account: its
// e-mail without the .gserviceaccount.com suffix.
var iamLoginPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam$`)

// BootstrapGroupRoles prepares the application database when the logins are
// cloud identities that the platform creates (Cloud SQL IAM service
// accounts, ADR-0016). It runs in the application database as a member of
// cloudsqlsuperuser and is safe to repeat:
//
//	ct_owner   NOLOGIN; owns the database and schema; granted to the owner logins,
//	           which switch to it with SET ROLE (CT_MIGRATION_DATABASE_ROLE)
//	ct_app_rw  NOLOGIN; granted to the application logins
func BootstrapGroupRoles(ctx context.Context, pool *pgxpool.Pool, ownerLogins, appLogins []string) error {
	if len(ownerLogins) == 0 || len(appLogins) == 0 {
		return errors.New("db: at least one owner and one application login are required")
	}
	seen := map[string]bool{}
	for _, l := range append(append([]string{}, ownerLogins...), appLogins...) {
		if !iamLoginPattern.MatchString(l) {
			return fmt.Errorf("db: %q is not a service account login (<name>@<project>.iam)", l)
		}
		if seen[l] {
			return fmt.Errorf("db: login %s is listed twice; every role needs its own service account", l)
		}
		seen[l] = true
	}
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var dbName string
		if err := tx.QueryRow(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
			return err
		}
		stmts := []string{`DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_owner') THEN
        CREATE ROLE ct_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_app_rw') THEN
        CREATE ROLE ct_app_rw NOLOGIN;
    END IF;
END
$$`,
			`GRANT ct_owner TO CURRENT_USER`,
			`ALTER DATABASE ` + pgx.Identifier{dbName}.Sanitize() + ` OWNER TO ct_owner`,
			`ALTER SCHEMA public OWNER TO ct_owner`,
		}
		for _, l := range ownerLogins {
			stmts = append(stmts, `GRANT ct_owner TO `+pgx.Identifier{l}.Sanitize())
		}
		for _, l := range appLogins {
			stmts = append(stmts, `GRANT ct_app_rw TO `+pgx.Identifier{l}.Sanitize())
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("%.60s: %w", s, err)
			}
		}
		return nil
	})
}

// verifyCA returns a TLS configuration that accepts a server certificate
// signed by one of the PEM roots, whatever names it carries (sslmode
// verify-ca). Cloud SQL instance certificates do not name the private IP
// the cell connects to, so host name verification is not possible.
// VerifyConnection runs on every handshake, resumed sessions included.
func verifyCA(pemRoots string) (*tls.Config, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(pemRoots)) {
		return nil, errors.New("database TLS: no certificate in the CA PEM")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Verification happens in VerifyConnection, against roots only.
		InsecureSkipVerify: true, //nolint:gosec // the chain is verified in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("database TLS: the server sent no certificate")
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			// Like libpq's verify-ca, the extended key usage is not checked: the CA
			// belongs to this one instance, so the chain identifies the server.
			_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
			if err != nil {
				return fmt.Errorf("database TLS: server certificate not signed by the configured CA: %w", err)
			}
			return nil
		},
	}, nil
}
