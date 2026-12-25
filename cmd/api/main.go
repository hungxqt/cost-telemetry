// Command api serves the Cost Telemetry HTTP API.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/httpapi"
	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/httpserver"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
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
	authCfg, err := config.LoadAuth(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load auth configuration: %w", err)
	}
	var auth httpapi.Authenticator
	if authCfg.Mode == "local" {
		tenant, err := tenancy.ParseID(authCfg.LocalTenant)
		if err != nil {
			return err
		}
		auth = httpapi.LocalAuthenticator{Tenant: tenant}
		rt.Logger.WarnContext(ctx, "local authentication is enabled: every request acts as the local developer",
			slog.String("tenant_id", tenant.String()))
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
		Auth:         auth,
		Cost:         &cost.Service{Pool: pool},
		Ingest:       ingestctl.Control{Pool: pool},
	})
	if err != nil {
		return err
	}
	return httpserver.Run(ctx, httpCfg, handler, rt.Logger)
}
