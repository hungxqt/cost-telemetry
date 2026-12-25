// Command worker runs background jobs from the PostgreSQL queue (ADR-0003).
//
// Handlers in phase 1:
//
//	ingest.start  starts the tenant's pipeline state machine (CT_PIPELINE_STARTER=stepfunctions)
//
// Locally there is no Step Functions; "ingest work" handles ingest.start instead.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sfn"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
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
	wcfg, err := config.LoadWorker(lookup)
	if err != nil {
		return fmt.Errorf("load worker configuration: %w", err)
	}
	pool, err := db.Open(ctx, dbCfg, "ct-worker")
	if err != nil {
		return err
	}
	defer pool.Close()

	handlers := map[string]jobs.Handler{}
	if wcfg.PipelineStarter == "stepfunctions" {
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(wcfg.AWSRegion))
		if err != nil {
			return fmt.Errorf("load AWS configuration: %w", err)
		}
		handlers[pipeline.JobKind] = pipeline.JobHandler(pipeline.StepFunctionsStarter{
			Client: sfn.NewFromConfig(awsCfg), StateMachineARN: wcfg.PipelineStateMachine,
		})
	}
	if len(handlers) == 0 {
		rt.Logger.InfoContext(ctx, "worker started without job handlers; set CT_PIPELINE_STARTER to enable ingest.start")
		<-ctx.Done()
		return nil
	}

	owner, _ := os.Hostname()
	if id := os.Getenv("ECS_CONTAINER_METADATA_URI_V4"); id != "" {
		owner += "-" + id[len(id)-min(12, len(id)):]
	}
	r := &jobs.Runner{
		Pool: pool, Logger: rt.Logger, Handlers: handlers, Owner: "worker-" + owner,
		Concurrency: wcfg.Concurrency, PollInterval: wcfg.PollInterval, LeaseDuration: wcfg.LeaseDuration,
		JobTimeout: wcfg.JobTimeout, ShutdownGrace: wcfg.ShutdownGrace,
	}
	rt.Logger.InfoContext(ctx, "worker started", slog.Int("handlers", len(handlers)))
	return r.Run(ctx)
}
