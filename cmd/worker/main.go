// Command worker processes background jobs.
//
// Phase 0 skeleton: it initialises configuration, logging, telemetry and the
// database pool, then waits for a shutdown signal. The PostgreSQL job queue
// and its handlers arrive in phase 1 (ADR-0003).
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
)

func main() {
	if err := run(context.Background(), os.LookupEnv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "worker: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, lookup config.LookupFunc, logOut io.Writer) error {
	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "worker", lookup, logOut)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	dbCfg, err := config.LoadDatabase(lookup, "CT_DATABASE")
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-worker")
	if err != nil {
		return err
	}
	defer pool.Close()

	rt.Logger.InfoContext(ctx, "worker started", slog.Int("handlers", 0))
	<-ctx.Done()
	rt.Logger.InfoContext(ctx, "worker stopping")
	return nil
}
