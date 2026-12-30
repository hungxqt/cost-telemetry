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
//	ingest playbook  -tenant T -op inspect|verify|execute -id ID   (ADR-0017)
//
// "playbook" inspects the resource of a plan, verifies an execution or
// advances a managed execution. Inspect and verify only read. Execute starts
// automation that the customer owns, through the customer's trigger role; the
// state machine runs it with the cell's remediation role, never the ingest role.
//
// Development and operations:
//
//	ingest check
//	ingest run    -tenant T                      all steps in this process
//	ingest work [-drain]                         run pipeline jobs (local; Azure job execution)
//	ingest source add  -tenant T -id ID -name N -export URI [-role-arn ARN] [-region R] [-tag-keys a,b]
//	ingest source add  -tenant T -id ID -kind azure_focus -config azure.json
//	ingest source add  -tenant T -id ID -kind gcp_focus -config gcp.json
//	ingest source list|health -tenant T
//	ingest source telemetry -tenant T -id ID -role-name NAME   (empty NAME removes it)
//	ingest source reload -tenant T -id ID [-period YYYY-MM] -reason TEXT
//	ingest source authority -tenant T -provider P -billing-account A [-sub-account S] -id ID -reason TEXT
//	ingest check-source -tenant T -id ID [-run-id R]   connection test (also a Step Functions mode)
//	ingest sample -out DIR -uri URI [-months 13] [-accounts 5] [-resources 40]
//	ingest seed-sources -tenant T -dir DIR              synthetic AWS, Azure and GCP sources (local)
//	ingest policy get -tenant T
//	ingest policy set -tenant T -providers aws,azure,gcp [-locations ...] [-regions ...]
//	                  [-raw-days 400] [-aggregate-months 37] [-ai=true] -reason TEXT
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
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/gcpid"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	awsprov "github.com/hungxqt/cost-telemetry/internal/provider/aws"
	"github.com/hungxqt/cost-telemetry/internal/provider/azure"
	"github.com/hungxqt/cost-telemetry/internal/provider/gcp"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

const usage = `usage: ingest <command> [flags]

pipeline steps (Step Functions):
  collect | transform | mart | reconcile | analyze | fail   -tenant T -run-id R
  playbook -tenant T -op inspect|verify|execute -id ID      one playbook operation (CT_REMEDIATION_MODE)
development and operations:
  check                    validate configuration, database, lake and DuckDB
  run -tenant T            run every step in this process
  work                     run ingest.start jobs from the queue (local)
  source add|list|health|telemetry|reload|authority   manage cost data sources of a tenant
  check-source -tenant T -id ID                        test the connection of a source
  sample                   write a synthetic Data Export (no customer data)
  seed-sources -tenant T -dir DIR                      synthetic AWS, Azure and GCP sources (local only)
  policy get|set -tenant T                             the tenant's data policy (transfer, residency, retention)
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
	case "check", "run", "work", "source", "seed-sources", "policy", "check-source", "collect", "transform", "mart", "reconcile", "analyze", "fail",
		"playbook":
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
		fcfg, err := config.LoadFederation(lookup, rt.Base.Environment)
		if err != nil {
			return fmt.Errorf("load federation configuration: %w", err)
		}
		return source(ctx, rt, pool, fcfg, rest, out)
	}
	if cmd == "seed-sources" {
		return seedSources(ctx, rt, pool, rest, out)
	}
	if cmd == "policy" {
		return policyCmd(ctx, pool, rest, out)
	}

	cfg, err := config.LoadIngest(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load ingest configuration: %w", err)
	}
	fcfg, err := config.LoadFederation(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load federation configuration: %w", err)
	}
	rcfg, err := config.LoadRemediation(lookup, rt.Hosting.Cloud)
	if err != nil {
		return fmt.Errorf("load remediation configuration: %w", err)
	}
	p, engine, closeFn, err := newPipeline(ctx, rt, pool, cfg, fcfg, rcfg)
	if err != nil {
		return err
	}
	defer closeFn()

	switch cmd {
	case "check":
		return check(ctx, rt, p)
	case "work":
		return work(ctx, rt, pool, p, engine, rest, errOut)
	case "check-source":
		return checkSource(ctx, p, rest, out, errOut)
	case "playbook":
		return playbookCmd(ctx, rt, engine, rest, errOut)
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

// playbookCmd runs one playbook operation. It is one Step Functions task.
func playbookCmd(ctx context.Context, rt *app.Runtime, engine *remediation.Engine, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("playbook", flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	op := fs.String("op", "", "inspect, verify or execute")
	id := fs.String("id", "", "plan ID (inspect) or execution ID (verify, execute)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	if engine == nil {
		return errors.New("CT_REMEDIATION_MODE is off in this cell")
	}
	if !remediation.ValidID(*id) {
		return errors.New("-id must be a plan or execution ID")
	}
	log := rt.Logger.With(slog.String("tenant_id", tenant.String()), slog.String("op", *op), slog.String("id", *id))
	start := time.Now()
	if err := engine.Run(ctx, tenant, *op, *id); err != nil {
		log.ErrorContext(ctx, "playbook operation failed", slog.Any("error", err))
		return err
	}
	log.InfoContext(ctx, "playbook operation finished", slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return nil
}

// newEngine builds the playbook engine of this cell: the inspectors and
// executors its hosting can reach (ADR-0017). nil when the mode is off.
func newEngine(rt *app.Runtime, pool *pgxpool.Pool, set adapterSet, policy *governance.Enforcer, mode string) *remediation.Engine {
	if mode == config.RemediationOff {
		return nil
	}
	e := &remediation.Engine{Pool: pool, Mode: mode, Logger: rt.Logger, Policy: policy,
		Inspectors: map[string]remediation.Inspector{}, Executors: map[string]remediation.Executor{}}
	managed := mode == config.RemediationManaged
	add := func(x remediation.Executor) {
		if managed {
			e.Executors[x.Mechanism()] = x
		}
	}
	switch rt.Hosting.Cloud {
	case config.CloudAzure:
		// A cell on Azure or Google Cloud reads the sources of its own
		// cloud only, and has no second identity to start automation with:
		// it has inspectors and no executor (config.LoadRemediation).
		e.Inspectors["azure"] = azure.Inspector{Adapter: set.azure}
	case config.CloudGCP:
		e.Inspectors["gcp"] = gcp.Inspector{Adapter: set.gcp}
	default:
		e.Inspectors["aws"] = awsprov.Inspector{Adapter: set.aws}
		e.Inspectors["azure"] = azure.Inspector{Adapter: set.azure}
		e.Inspectors["gcp"] = gcp.Inspector{Adapter: set.gcp}
		add(awsprov.Automation{Adapter: set.aws})
		add(azure.Runbooks{Adapter: set.azure})
		add(gcp.Workflows{Adapter: set.gcp})
	}
	return e
}

func newPipeline(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, cfg config.Ingest, fcfg config.Federation,
	rcfg config.Remediation) (*pipeline.Pipeline, *remediation.Engine, func(), error) {
	workDir := cfg.WorkDir
	if workDir == "" {
		workDir = filepath.Join(os.TempDir(), "ct-ingest")
	}
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		return nil, nil, nil, err
	}
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.AWSRegion != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.AWSRegion))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	loc, err := blob.ParseLocation(cfg.LakeURI)
	if err != nil {
		return nil, nil, nil, err
	}
	var lakeStore blob.Store
	switch loc.Scheme {
	case "file":
		lakeStore, err = blob.NewFS(loc.Path)
	case "gs":
		if rt.Google == nil {
			return nil, nil, nil, errors.New("a gs:// lake requires CT_CLOUD=gcp")
		}
		lakeStore, err = blob.NewGCS(loc, rt.Google.Bearer(gcpid.ScopeCloudPlatform), nil)
	case "azblob":
		if rt.Identity == nil {
			return nil, nil, nil, errors.New("an azblob:// lake requires CT_CLOUD=azure")
		}
		lakeStore, err = blob.NewAzure(loc, rt.Identity.Bearer(azureid.ResourceStorage), nil)
	default:
		lakeStore, err = blob.NewS3(s3.NewFromConfig(awsCfg), loc)
	}
	if err != nil {
		return nil, nil, nil, err
	}

	set, err := newAdapters(ctx, rt, awsCfg, cfg, fcfg)
	if err != nil {
		return nil, nil, nil, err
	}
	awsAdapter := set.aws
	// AWS-only analyzers are off in a cell on Azure or GCP: its AWS sources are
	// not readable (ADR-0015, ADR-0016).
	offAWS := rt.Hosting.Cloud != config.CloudAWS
	enforcer := &governance.Enforcer{Pool: pool, Region: cfg.AWSRegion}
	detector := &anomaly.Detector{Pool: pool, Logger: rt.Logger,
		CAD: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (anomaly.CADAPI, error) {
			// A source the tenant's data policy blocks is not read at all.
			if offAWS || enforcer.Allow(ctx, provider.Source{Tenant: tenant, Row: src}) != nil {
				return nil, nil
			}
			c, err := awsAdapter.CostExplorer(ctx, tenant, src)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		}}
	optimizer := &optimize.Collector{Pool: pool, Logger: rt.Logger, Policy: enforcer,
		Recommenders: map[provider.Name]optimize.Recommender{
			provider.Azure: azure.Advisor{Adapter: set.azure},
			provider.GCP:   gcp.Recommender{Adapter: set.gcp, Regions: projectRegions(pool)},
		},
		Metrics: map[provider.Name]optimize.MetricsReader{
			provider.Azure: azure.Monitor{Adapter: set.azure},
			provider.GCP:   gcp.Monitoring{Adapter: set.gcp},
		},
		COH: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (optimize.COHAPI, error) {
			if offAWS {
				return nil, nil
			}
			c, err := awsAdapter.CostOptimizationHub(ctx, tenant, src)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		},
		CloudWatch: func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource, account, region string) (optimize.CloudWatchAPI, error) {
			if offAWS {
				return nil, nil
			}
			c, err := awsAdapter.CloudWatch(ctx, tenant, src, account, region)
			if c == nil || err != nil {
				return nil, err
			}
			return c, nil
		}}
	p := &pipeline.Pipeline{
		Pool: pool, Lake: lakeStore, WorkDir: filepath.Join(workDir, "runs"), Logger: rt.Logger,
		LookbackMonths: cfg.LookbackMonths, Adapters: set.byKind, Policy: enforcer,
		Retention: &governance.Retainer{Pool: pool, Lake: lakeStore, Logger: rt.Logger},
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
		return nil, nil, nil, err
	}
	return p, newEngine(rt, pool, set, enforcer, rcfg.Mode), closeFn, nil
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

// work runs pipeline jobs in this process. Locally, where there is no Step
// Functions, it runs ingest.start and source.check. In a cell on Azure or GCP
// (ADR-0015, ADR-0016) it runs the pipeline.execute jobs that the worker
// queues, and -drain makes it exit once the queue is empty, as a job execution.
func work(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, p *pipeline.Pipeline, engine *remediation.Engine, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("work", flag.ContinueOnError)
	fs.SetOutput(errOut)
	drain := fs.Bool("drain", false, "exit when no job is left")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, _ := os.Hostname()
	handlers := map[string]jobs.Handler{
		pipeline.JobKind:     pipeline.JobHandler(pipeline.LocalStarter{Pipeline: p}),
		sources.CheckJobKind: pipeline.CheckJobHandler(pipeline.LocalStarter{Pipeline: p}),
	}
	if engine != nil {
		// Locally the playbook jobs run in this process too.
		local := remediation.LocalStarter{Engine: engine}
		handlers[remediation.InspectKind] = remediation.JobHandler(local, remediation.OpInspect)
		handlers[remediation.VerifyKind] = remediation.JobHandler(local, remediation.OpVerify)
		handlers[remediation.ExecuteKind] = remediation.JobHandler(local, remediation.OpExecute)
	}
	if rt.Hosting.Cloud != config.CloudAWS {
		// The worker queues pipeline.execute for runs, connection tests and
		// playbook operations alike.
		var playbooks pipeline.PlaybookRunner
		if engine != nil {
			playbooks = engine
		}
		handlers = map[string]jobs.Handler{pipeline.ExecuteKind: pipeline.ExecuteHandler(p, playbooks)}
	}
	r := &jobs.Runner{
		Pool: pool, Logger: rt.Logger, Owner: "ingest-" + host, Concurrency: 1,
		JobTimeout: 2 * time.Hour, LeaseDuration: 2 * time.Minute, PollInterval: 3 * time.Second,
		Handlers: handlers,
	}
	if !*drain {
		return r.Run(ctx)
	}
	n, err := r.Drain(ctx)
	rt.Logger.InfoContext(ctx, "pipeline queue drained", slog.Int("jobs", n))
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
