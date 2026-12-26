// Command ingest collects and transforms cost data (ADR-0004). It is the only
// entrypoint built with CGO, for the embedded DuckDB of internal/transform.
//
// Step Functions runs one step per ECS task:
//
//	ingest collect   -tenant T -run-id R [-trigger schedule]
//	ingest transform -tenant T -run-id R
//	ingest mart      -tenant T -run-id R
//	ingest reconcile -tenant T -run-id R
//	ingest analyze   -tenant T -run-id R
//	ingest fail      -tenant T -run-id R -error "..."
//
// Development and operations:
//
//	ingest check
//	ingest run    -tenant T                      all steps in this process
//	ingest work                                  run ingest.start jobs (local)
//	ingest source add  -tenant T -id ID -name N -export URI [-role-arn ARN] [-region R] [-tag-keys a,b]
//	ingest source list -tenant T
//	ingest source telemetry -tenant T -id ID -role-name NAME   (empty NAME removes it)
//	ingest sample -out DIR -uri URI [-months 13] [-accounts 5] [-resources 40]
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

const usage = `usage: ingest <command> [flags]

pipeline steps (Step Functions):
  collect | transform | mart | reconcile | analyze | fail   -tenant T -run-id R
development and operations:
  check                    validate configuration, database, lake and DuckDB
  run -tenant T            run every step in this process
  work                     run ingest.start jobs from the queue (local)
  source add|list          manage cost data sources of a tenant
  sample                   write a synthetic Data Export (no customer data)
`

func main() {
	if err := run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "ingest: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, out, errOut io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(errOut, usage)
		return errors.New("missing command")
	}
	cmd, rest := args[0], args[1:]
	if cmd == "sample" {
		return sample(rest, out)
	}
	switch cmd {
	case "check", "run", "work", "source", "collect", "transform", "mart", "reconcile", "analyze", "fail":
	default:
		_, _ = fmt.Fprint(errOut, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}

	ctx, stop := app.SignalContext(ctx)
	defer stop()
	rt, err := app.Start(ctx, "ingest", lookup, out)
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
	defer pool.Close()

	if cmd == "source" {
		return source(ctx, rt, pool, rest, out)
	}

	cfg, err := config.LoadIngest(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load ingest configuration: %w", err)
	}
	p, closeFn, err := newPipeline(ctx, rt, pool, cfg)
	if err != nil {
		return err
	}
	defer closeFn()

	switch cmd {
	case "check":
		return check(ctx, rt, p)
	case "work":
		return work(ctx, rt, pool, p)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	runID := fs.String("run-id", "", "run ID (default: a new ID for run)")
	trigger := fs.String("trigger", "cli", "trigger recorded on the run: schedule, manual or cli")
	failure := fs.String("error", "", "failure message (fail)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	if *runID == "" {
		if cmd != "run" {
			return errors.New("-run-id is required")
		}
		*runID = pipeline.NewRunID(time.Now())
	}
	log := rt.Logger.With(slog.String("tenant_id", tenant.String()), slog.String("run_id", *runID))
	start := time.Now()
	switch cmd {
	case "run":
		err = p.Run(ctx, tenant, *runID, *trigger)
	case "collect":
		if err = p.Start(ctx, tenant, *runID, *trigger); err == nil {
			err = p.Collect(ctx, tenant, *runID)
		}
	case "transform":
		err = p.Transform(ctx, tenant, *runID)
	case "mart":
		err = p.Mart(ctx, tenant, *runID)
	case "reconcile":
		err = p.Reconcile(ctx, tenant, *runID)
	case "analyze":
		err = p.Analyze(ctx, tenant, *runID)
	case "fail":
		msg := *failure
		if msg == "" {
			msg = "pipeline step failed"
		}
		err = p.Finish(ctx, tenant, *runID, errors.New(msg))
	}
	if err != nil {
		log.ErrorContext(ctx, "ingest command failed", slog.String("command", cmd), slog.Any("error", err))
		return err
	}
	log.InfoContext(ctx, "ingest command finished", slog.String("command", cmd), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return nil
}

func newPipeline(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, cfg config.Ingest) (*pipeline.Pipeline, func(), error) {
	workDir := cfg.WorkDir
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), "ct-ingest")
	}
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		return nil, nil, err
	}
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.AWSRegion != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.AWSRegion))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	loc, err := blob.ParseLocation(cfg.LakeURI)
	if err != nil {
		return nil, nil, err
	}
	var lakeStore blob.Store
	if loc.Scheme == "file" {
		if lakeStore, err = blob.NewFS(loc.Path); err != nil {
			return nil, nil, err
		}
	} else if lakeStore, err = blob.NewS3(s3.NewFromConfig(awsCfg), loc); err != nil {
		return nil, nil, err
	}

	sources := pipeline.AWSSources{
		Config: awsCfg, AllowFileSources: cfg.AllowFileSources, CostExplorerRegion: cfg.CostExplorerRegion,
	}
	detector := &anomaly.Detector{Pool: pool, Logger: rt.Logger,
		CAD: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (anomaly.CADAPI, error) {
			c, err := sources.CostExplorer(ctx, tenant, src)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		}}
	optimizer := &optimize.Collector{Pool: pool, Logger: rt.Logger,
		COH: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (optimize.COHAPI, error) {
			c, err := sources.CostOptimizationHub(ctx, tenant, src)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		},
		CloudWatch: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource, account, region string) (optimize.CloudWatchAPI, error) {
			c, err := sources.CloudWatch(ctx, tenant, src, account, region)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		}}
	p := &pipeline.Pipeline{
		Pool: pool, Lake: lakeStore, WorkDir: filepath.Join(workDir, "runs"), Logger: rt.Logger,
		LookbackMonths: cfg.LookbackMonths, Sources: sources,
		Analyzers: []pipeline.Analyzer{detector, &budget.Evaluator{Pool: pool, Logger: rt.Logger}, optimizer},
	}
	closeFn := func() {}
	engine, err := transform.Open(transform.Options{
		WorkDir: workDir, MemoryLimit: cfg.DuckDBMemoryLimit, Threads: cfg.DuckDBThreads,
	})
	switch {
	case err == nil:
		p.Transformer = engine
		closeFn = func() { _ = engine.Close() }
	case errors.Is(err, transform.ErrUnavailable):
		rt.Logger.WarnContext(ctx, "DuckDB is not available in this binary; the transform step will fail")
	default:
		return nil, nil, err
	}
	return p, closeFn, nil
}

func check(ctx context.Context, rt *app.Runtime, p *pipeline.Pipeline) error {
	if _, err := p.Lake.List(ctx, "tenants/.check"); err != nil {
		return fmt.Errorf("lake is not reachable: %w", err)
	}
	version := "unavailable"
	if e, ok := p.Transformer.(*transform.Engine); ok {
		v, err := e.Version(ctx)
		if err != nil {
			return err
		}
		version = v
	}
	rt.Logger.InfoContext(ctx, "ingest check passed", slog.String("duckdb", version), slog.String("lake", p.Lake.URI("")))
	return nil
}

// work runs ingest.start jobs in this process, for local development where
// there is no Step Functions.
func work(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, p *pipeline.Pipeline) error {
	host, _ := os.Hostname()
	r := &jobs.Runner{
		Pool: pool, Logger: rt.Logger, Owner: "ingest-" + host, Concurrency: 1,
		JobTimeout: 2 * time.Hour, LeaseDuration: 2 * time.Minute, PollInterval: 3 * time.Second,
		Handlers: map[string]jobs.Handler{pipeline.JobKind: pipeline.JobHandler(pipeline.LocalStarter{Pipeline: p})},
	}
	return r.Run(ctx)
}

func source(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "add" && args[0] != "list" && args[0] != "telemetry") {
		return errors.New("usage: ingest source add|list|telemetry -tenant <tenant> [flags]")
	}
	fs := flag.NewFlagSet("source "+args[0], flag.ContinueOnError)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	id := fs.String("id", "", "source ID, for example payer-main")
	name := fs.String("name", "", "display name")
	export := fs.String("export", "", "Data Export URI: s3://<bucket>/<prefix>/<export-name>")
	roleARN := fs.String("role-arn", "", "read-only role in the customer account")
	region := fs.String("region", "", "Region of the export bucket")
	tagKeys := fs.String("tag-keys", "", "comma-separated resource tag keys for the mart, for example user_project,user_team")
	telemetryRole := fs.String("role-name", "", "telemetry: name of the read-only CloudWatch role in every workload account (StackSet)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	if args[0] == "telemetry" {
		var name *string
		if *telemetryRole != "" {
			name = telemetryRole
		}
		return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			n, err := q.SetDataSourceTelemetryRole(ctx, dbgen.SetDataSourceTelemetryRoleParams{SourceID: *id, TelemetryRoleName: name})
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("source %s not found", *id)
			}
			_, err = fmt.Fprintf(out, "telemetry role of source %s set to %q\n", *id, *telemetryRole)
			return err
		})
	}
	if args[0] == "list" {
		return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			rows, err := q.ListDataSources(ctx)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(rows)
		})
	}
	if *name == "" {
		*name = *id
	}
	var role, bucketRegion *string
	if *roleARN != "" {
		role = roleARN
	}
	if *region != "" {
		bucketRegion = region
	}
	if strings.HasPrefix(*export, "file://") && rt.Base.Environment != config.EnvLocal {
		return errors.New("file:// sources are only allowed when CT_ENVIRONMENT=local")
	}
	var keys []string
	for _, k := range strings.Split(*tagKeys, ",") {
		if k = strings.TrimSpace(k); k != "" {
			if !transform.TagKeyPattern.MatchString(k) {
				return fmt.Errorf("invalid tag key %q", k)
			}
			keys = append(keys, k)
		}
	}
	externalID := pipeline.NewExternalID()
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.CreateDataSource(ctx, dbgen.CreateDataSourceParams{
			SourceID: *id, Kind: "aws_cur2", DisplayName: *name, ExportUri: *export,
			RoleArn: role, ExternalID: externalID, BucketRegion: bucketRegion,
		}); err != nil {
			return fmt.Errorf("create source: %w", err)
		}
		if len(keys) == 0 {
			return nil
		}
		raw, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		_, err = q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: pipeline.TagKeysSetting, Value: raw})
		return err
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "source %s created for tenant %s\nExternalId for the customer role template: %s\n", *id, tenant, externalID)
	return err
}

func sample(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	dir := fs.String("out", "", "export root directory; its last element is the export name")
	uri := fs.String("uri", "", "export URI as the pipeline will see it (default file://<out>)")
	months := fs.Int("months", 13, "billing periods, ending with the current month")
	accounts := fs.Int("accounts", 5, "usage accounts")
	resources := fs.Int("resources", 40, "resources per account")
	seed := fs.Uint64("seed", 1, "random seed; the same seed gives the same estate")
	growth := fs.Int("growth-percent", 3, "monthly usage growth in percent")
	until := fs.String("until", "", "end of the data, YYYY-MM-DD (default: today, UTC)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("-out is required")
	}
	end := time.Now().UTC().Truncate(24 * time.Hour)
	if *until != "" {
		t, err := time.Parse("2006-01-02", *until)
		if err != nil {
			return fmt.Errorf("-until: %w", err)
		}
		end = t
	}
	if *uri == "" {
		*uri = "file://" + filepath.ToSlash(*dir)
	}
	sum, err := devdata.WriteExport(devdata.ExportOptions{
		Dir: *dir, URI: *uri, Months: *months, Until: end, Accounts: *accounts, ResourcesPerAccount: *resources,
		Seed: *seed, GrowthPercent: *growth,
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(sum)
}
