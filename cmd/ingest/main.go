// Command ingest collects and transforms cost and telemetry data.
//
// Phase 0 skeleton: only the "check" subcommand exists. Collectors (AWS SDK
// for Go v2, parquet-go) and the DuckDB transformation step arrive in phase 1
// (ADR-0004). This is the only entrypoint allowed to use CGO, and only once
// DuckDB is introduced.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
)

const usage = `usage: ingest <command>

commands:
  check   validate configuration and database connectivity
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "ingest: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, logOut, errOut io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		_, _ = fmt.Fprint(errOut, usage)
		return errors.New("unknown or missing command")
	}

	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "ingest", lookup, logOut)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	dbCfg, err := config.LoadDatabase(lookup, "CT_DATABASE")
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-ingest")
	if err != nil {
		return err
	}
	pool.Close()

	rt.Logger.InfoContext(ctx, "ingest check passed", slog.Int("collectors", 0))
	return nil
}
