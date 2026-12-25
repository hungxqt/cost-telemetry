// Package spike holds the SQL of the DuckDB transformation spike (ADR-0004).
package spike

import "embed"

// SQL contains sql/duckdb/*.sql and sql/postgres/*.sql.
//
//go:embed sql
var SQL embed.FS
