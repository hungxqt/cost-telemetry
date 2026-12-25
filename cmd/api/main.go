// Command api serves the Cost Telemetry HTTP API.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/httpapi"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/httpserver"
)

func main() {
	if err := run(context.Background(), os.LookupEnv, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "api: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, lookup config.LookupFunc, logOut io.Writer) error {
	ctx, stop := app.SignalContext(ctx)
	defer stop()

	rt, err := app.Start(ctx, "api", lookup, logOut)
	if err != nil {
		return err
	}
	defer rt.Close(ctx)

	httpCfg, err := config.LoadHTTP(lookup)
	if err != nil {
		return fmt.Errorf("load HTTP configuration: %w", err)
	}
	dbCfg, err := config.LoadDatabase(lookup, "CT_DATABASE")
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}

	pool, err := db.Open(ctx, dbCfg, "ct-api")
	if err != nil {
		return err
	}
	defer pool.Close()

	handler, err := httpapi.NewHandler(httpapi.Deps{
		Logger:       rt.Logger,
		DB:           pool,
		Build:        rt.Build,
		MaxBodyBytes: httpCfg.MaxBodyBytes,
		HSTS:         httpCfg.HSTS,
	})
	if err != nil {
		return err
	}
	return httpserver.Run(ctx, httpCfg, handler, rt.Logger)
}
