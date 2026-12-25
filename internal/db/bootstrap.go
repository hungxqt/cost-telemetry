package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BootstrapRoles creates the database roles of a cell with the RDS master
// user (once per database; safe to repeat):
//
//	ct_owner   owns the database and schema, runs migrations
//	ct_app_rw  group role that migrations grant DML to
//	ct_app     application login, member of ct_app_rw
//
// On RDS both logins get rds_iam, so they authenticate with IAM tokens and
// have no password. The master credentials are then used for nothing else.
func BootstrapRoles(ctx context.Context, pool *pgxpool.Pool) (iam bool, err error) {
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		stmts := []string{
			`DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_owner') THEN
        CREATE ROLE ct_owner LOGIN CREATEROLE;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_app_rw') THEN
        CREATE ROLE ct_app_rw NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ct_app') THEN
        CREATE ROLE ct_app LOGIN;
    END IF;
END
$$`,
			`GRANT ct_app_rw TO ct_app`,
			// The creator needs membership to hand the database over.
			`GRANT ct_owner TO CURRENT_USER`,
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("%.40s: %w", s, err)
			}
		}
		var dbName string
		if err := tx.QueryRow(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
			return err
		}
		for _, s := range []string{
			`ALTER DATABASE ` + pgx.Identifier{dbName}.Sanitize() + ` OWNER TO ct_owner`,
			`ALTER SCHEMA public OWNER TO ct_owner`,
		} {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'rds_iam')`).Scan(&iam); err != nil {
			return err
		}
		if iam {
			if _, err := tx.Exec(ctx, `GRANT rds_iam TO ct_owner, ct_app`); err != nil {
				return fmt.Errorf("grant rds_iam: %w", err)
			}
		}
		return nil
	})
	return iam, err
}
