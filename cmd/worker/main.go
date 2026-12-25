// Command worker runs background jobs from the PostgreSQL queue (ADR-0003).
//
// Handlers:
//
//	ingest.start  starts the tenant's pipeline state machine (CT_PIPELINE_STARTER=stepfunctions)
//	audit.export  copies new audit events to the Object Lock bucket (CT_AUDIT_ARCHIVE_URI)
//
// Locally there is no Step Functions; "ingest work" handles ingest.start instead.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

const auditExportKind = "audit.export"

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

	var awsCfg *aws.Config
	loadAWS := func() (aws.Config, error) {
		if awsCfg == nil {
			c, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(wcfg.AWSRegion))
			if err != nil {
				return aws.Config{}, fmt.Errorf("load AWS configuration: %w", err)
			}
			awsCfg = &c
		}
		return *awsCfg, nil
	}

	handlers := map[string]jobs.Handler{}
	if wcfg.PipelineStarter == "stepfunctions" {
		c, err := loadAWS()
		if err != nil {
			return err
		}
		handlers[pipeline.JobKind] = pipeline.JobHandler(pipeline.StepFunctionsStarter{
			Client: sfn.NewFromConfig(c), StateMachineARN: wcfg.PipelineStateMachine,
		})
	}
	if wcfg.AuditArchiveURI != "" {
		archive, err := openArchive(wcfg.AuditArchiveURI, rt.Base.Environment, loadAWS)
		if err != nil {
			return err
		}
		handlers[auditExportKind] = func(ctx context.Context, _ jobs.Job) error {
			tenant, err := tenancy.FromContext(ctx)
			if err != nil {
				return jobs.Permanent(err)
			}
			res, err := audit.Export(ctx, pool, tenant, archive, time.Now())
			if err != nil {
				return err
			}
			if res.Key != "" {
				rt.Logger.InfoContext(ctx, "audit events exported", slog.String("key", res.Key),
					slog.Int64("from_seq", res.FromSeq), slog.Int64("through_seq", res.ThroughSeq))
			}
			return nil
		}
		go scheduleAuditExports(ctx, rt.Logger, pool, wcfg.AuditExportInterval)
	}
	if len(handlers) == 0 {
		rt.Logger.InfoContext(ctx, "worker started without job handlers; set CT_PIPELINE_STARTER or CT_AUDIT_ARCHIVE_URI")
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

func openArchive(uri string, env config.Environment, loadAWS func() (aws.Config, error)) (blob.Store, error) {
	loc, err := blob.ParseLocation(uri)
	if err != nil {
		return nil, err
	}
	if loc.Scheme == "file" {
		if env != config.EnvLocal {
			return nil, fmt.Errorf("a file:// audit archive is only allowed when CT_ENVIRONMENT=local")
		}
		return blob.NewFS(loc.Path)
	}
	c, err := loadAWS()
	if err != nil {
		return nil, err
	}
	// The bucket's default Object Lock retention applies to every object; the
	// SDK sends the checksum that Object Lock requires.
	return blob.NewS3(s3.NewFromConfig(c), loc)
}

// scheduleAuditExports enqueues one audit.export job per tenant every
// interval. The dedupe key keeps at most one pending export per tenant, so
// several workers do not pile up jobs.
func scheduleAuditExports(ctx context.Context, logger *slog.Logger, pool *pgxpool.Pool, interval time.Duration) {
	enqueue := func() {
		tenants, err := dbgen.New(pool).ListActiveTenantIDs(ctx)
		if err != nil {
			logger.WarnContext(ctx, "list tenants for audit export failed", slog.Any("error", err))
			return
		}
		for _, t := range tenants {
			err := db.InTenant(ctx, pool, tenancy.ID(t), func(q *dbgen.Queries) error {
				_, _, err := jobs.Enqueue(ctx, q, auditExportKind, map[string]string{}, jobs.Options{MaxAttempts: 10, DedupeKey: "audit-export"})
				return err
			})
			if err != nil && !strings.Contains(err.Error(), "context canceled") {
				logger.WarnContext(ctx, "enqueue audit export failed", slog.String("tenant_id", t), slog.Any("error", err))
			}
		}
	}
	enqueue()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			enqueue()
		}
	}
}
