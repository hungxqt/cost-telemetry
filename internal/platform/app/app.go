// Package app wires the runtime pieces shared by every entrypoint: base
// configuration, structured logging and telemetry.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/platform/buildinfo"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/platform/logging"
	"github.com/hungxqt/cost-telemetry/internal/platform/telemetry"
)

// Runtime holds the shared dependencies of a running entrypoint.
type Runtime struct {
	Service string
	Base    config.Base
	// Hosting is the hosting cloud; on Azure, Identity is the process's
	// user-assigned managed identity (ADR-0015), nil otherwise.
	Hosting  config.Hosting
	Identity *azureid.Source
	Build    buildinfo.Info
	Logger   *slog.Logger

	shutdownTelemetry telemetry.ShutdownFunc
}

// SignalContext returns a context cancelled on SIGINT or SIGTERM, which ECS
// sends before stopping a task.
func SignalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

// Start loads base configuration and initialises logging and telemetry.
// Logs are written to logOut (stdout in containers).
func Start(ctx context.Context, service string, lookup config.LookupFunc, logOut io.Writer) (*Runtime, error) {
	base, err := config.LoadBase(lookup)
	if err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}
	hosting, err := config.LoadHosting(lookup, base.Environment)
	if err != nil {
		return nil, fmt.Errorf("load configuration: %w", err)
	}
	var identity *azureid.Source
	if hosting.Cloud == config.CloudAzure {
		identity = &azureid.Source{ClientID: hosting.AzureClientID, Lookup: lookup}
	}
	build := buildinfo.Get()
	logger := logging.New(logOut, logging.Options{
		Level:       base.LogLevel,
		Format:      base.LogFormat,
		Service:     service,
		Environment: string(base.Environment),
		Version:     build.Version,
	})
	shutdown, err := telemetry.Setup(ctx, telemetry.Options{
		Service:     service,
		Version:     build.Version,
		Environment: string(base.Environment),
		Exporter:    base.Traces,
	})
	if err != nil {
		return nil, fmt.Errorf("set up telemetry: %w", err)
	}
	return &Runtime{Service: service, Base: base, Hosting: hosting, Identity: identity, Build: build, Logger: logger, shutdownTelemetry: shutdown}, nil
}

// Close flushes telemetry, waiting at most five seconds. Call it once at exit.
func (rt *Runtime) Close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := rt.shutdownTelemetry(ctx); err != nil {
		rt.Logger.WarnContext(ctx, "telemetry shutdown failed", slog.Any("error", err))
	}
}
