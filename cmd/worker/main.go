// Command worker runs background jobs from the PostgreSQL queue (ADR-0003).
//
// Handlers:
//
//	ingest.start         starts the tenant's pipeline state machine (CT_PIPELINE_STARTER=stepfunctions)
//	audit.export         copies new audit events to the Object Lock bucket (CT_AUDIT_ARCHIVE_URI)
//	events.dispatch      routes outbox events to notification channels and the event bus
//	notify.deliver       sends one notification (e-mail, webhook, Teams)
//	maintenance.cleanup  removes expired sessions, login requests and old outbox events
//	report.generate      builds a report (Excel, PDF, evidence pack)
//	report.schedule      creates the monthly report on the tenant's day
//	ticket.sla           marks tickets past their SLA
//	ticket.followup      checks the result of action tickets after D+1, D+7 and D+30
//	playbook.inspect     starts the ingest task that builds a playbook plan (CT_REMEDIATION_MODE)
//	playbook.verify      starts the ingest task that verifies an execution
//	playbook.execute     starts the ingest task that advances a managed execution
//	playbook.sweep       gives up stale plans and queues executions that are due
//
// The worker has no access to customer accounts: for playbooks it only starts
// the ingest task that has.
//
// Locally there is no Step Functions; "ingest work" handles ingest.start instead.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/gcpid"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/secretref"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

const (
	auditExportKind = "audit.export"
	cleanupKind     = "maintenance.cleanup"
	// outboxRetentionDays keeps dispatched events and their deliveries.
	outboxRetentionDays = 90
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
	ncfg, err := config.LoadNotify(lookup, rt.Base.Environment)
	if err != nil {
		return fmt.Errorf("load notification configuration: %w", err)
	}
	if ncfg.AWSRegion == "" {
		ncfg.AWSRegion = wcfg.AWSRegion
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

	rcfg, err := config.LoadRemediation(lookup, rt.Hosting.Cloud)
	if err != nil {
		return fmt.Errorf("load remediation configuration: %w", err)
	}
	// playbookStarter starts ingest tasks for playbook operations; it is the
	// starter of pipeline runs.
	var playbookStarter remediation.Starter

	handlers := map[string]jobs.Handler{}
	if wcfg.PipelineStarter == "stepfunctions" {
		c, err := loadAWS()
		if err != nil {
			return err
		}
		starter := pipeline.StepFunctionsStarter{Client: sfn.NewFromConfig(c), StateMachineARN: wcfg.PipelineStateMachine}
		handlers[pipeline.JobKind] = pipeline.JobHandler(starter)
		// Connection tests run in the ingest task of the tenant, like a run.
		handlers[sources.CheckJobKind] = pipeline.CheckJobHandler(starter)
		playbookStarter = starter
	}
	if wcfg.PipelineStarter == "containerapps" {
		if rt.Identity == nil {
			return errors.New("CT_PIPELINE_STARTER=containerapps requires CT_CLOUD=azure")
		}
		// The run is queued in this cell's database and the ingest job drains it
		// (ADR-0015).
		starter := pipeline.QueueStarter{Pool: pool, Logger: rt.Logger,
			Kicker: pipeline.ContainerAppsJob{JobID: wcfg.PipelineJobID, Token: rt.Identity.Bearer(azureid.ResourceManagement)}}
		handlers[pipeline.JobKind] = pipeline.JobHandler(starter)
		handlers[sources.CheckJobKind] = pipeline.CheckJobHandler(starter)
		playbookStarter = starter
	}
	if wcfg.PipelineStarter == "cloudrun" {
		if rt.Google == nil {
			return errors.New("CT_PIPELINE_STARTER=cloudrun requires CT_CLOUD=gcp")
		}
		// The run is queued in this cell's database and the ingest job drains it
		// (ADR-0016).
		starter := pipeline.QueueStarter{Pool: pool, Logger: rt.Logger,
			Kicker: pipeline.CloudRunJob{Name: wcfg.PipelineJobID, Token: rt.Google.Bearer(gcpid.ScopeCloudPlatform)}}
		handlers[pipeline.JobKind] = pipeline.JobHandler(starter)
		handlers[sources.CheckJobKind] = pipeline.CheckJobHandler(starter)
		playbookStarter = starter
	}
	if rcfg.Mode != config.RemediationOff {
		// Locally there is no starter: "ingest work" runs these jobs itself.
		if playbookStarter != nil {
			handlers[remediation.InspectKind] = remediation.JobHandler(playbookStarter, remediation.OpInspect)
			handlers[remediation.VerifyKind] = remediation.JobHandler(playbookStarter, remediation.OpVerify)
			handlers[remediation.ExecuteKind] = remediation.JobHandler(playbookStarter, remediation.OpExecute)
		}
		sweeper := &remediation.Sweeper{Pool: pool, Logger: rt.Logger}
		handlers[remediation.SweepKind] = sweeper.Handle
		go schedule(ctx, rt.Logger, pool, remediation.SweepKind, "playbook-sweep", 5*time.Minute)
	}
	if wcfg.AuditArchiveURI != "" {
		archive, err := openArchive(wcfg.AuditArchiveURI, rt, loadAWS)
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
		go schedule(ctx, rt.Logger, pool, auditExportKind, "audit-export", wcfg.AuditExportInterval)
	}

	mailer, err := newMailer(ctx, ncfg, rt, lookup)
	if err != nil {
		return err
	}
	dispatcher := &events.Dispatcher{Pool: pool, Routers: []events.Router{notify.Router{}}, Logger: rt.Logger}
	if ncfg.EventBusARN != "" {
		c, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(ncfg.AWSRegion))
		if err != nil {
			return fmt.Errorf("load AWS configuration: %w", err)
		}
		dispatcher.Publisher = events.EventBridge{Client: eventbridge.NewFromConfig(c), BusARN: ncfg.EventBusARN}
	}
	deliverer := &notify.Deliverer{Pool: pool, Mailer: mailer, Logger: rt.Logger, PublicURL: ncfg.PublicURL,
		HTTP: notify.NewHTTPClient(), Policy: notifyPolicy(ncfg, rt.Base.Environment)}
	handlers[events.DispatchKind] = dispatcher.Handle
	handlers[notify.DeliverKind] = deliverer.Handle
	handlers[cleanupKind] = func(ctx context.Context, _ jobs.Job) error {
		tenant, err := tenancy.FromContext(ctx)
		if err != nil {
			return jobs.Permanent(err)
		}
		n, err := identity.Cleanup(ctx, pool, tenant)
		if err != nil {
			return err
		}
		var pruned int64
		if err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			pruned, err = q.PruneOutboxEvents(ctx, outboxRetentionDays)
			return err
		}); err != nil {
			return err
		}
		if n+pruned > 0 {
			rt.Logger.InfoContext(ctx, "maintenance cleanup", slog.Int64("rows", n), slog.Int64("outbox_events", pruned))
		}
		return nil
	}
	reports := &report.Generator{Pool: pool, Logger: rt.Logger, Sources: report.Sources{Budgets: &budget.Service{Pool: pool, Logger: rt.Logger},
		Anomalies: &anomaly.Service{Pool: pool}, Findings: &optimize.Service{Pool: pool}, Chargeback: &chargeback.Service{Pool: pool}}}
	handlers[report.GenerateKind] = reports.Handle
	handlers[report.ScheduleKind] = reports.HandleSchedule
	tickets := &ticket.Worker{Pool: pool, Logger: rt.Logger}
	handlers[ticket.SLAKind] = tickets.HandleSLA
	handlers[ticket.FollowupKind] = tickets.HandleFollowups
	go schedule(ctx, rt.Logger, pool, report.ScheduleKind, "report-schedule", time.Hour)
	go schedule(ctx, rt.Logger, pool, ticket.SLAKind, "ticket-sla", 5*time.Minute)
	go schedule(ctx, rt.Logger, pool, ticket.FollowupKind, "ticket-followup", time.Hour)

	// Events enqueue their dispatch job when they are emitted; the sweep
	// catches events emitted while a dispatch job was already running.
	go schedule(ctx, rt.Logger, pool, events.DispatchKind, "dispatch", ncfg.DispatchInterval)
	go schedule(ctx, rt.Logger, pool, cleanupKind, "cleanup", time.Hour)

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

func openArchive(uri string, rt *app.Runtime, loadAWS func() (aws.Config, error)) (blob.Store, error) {
	loc, err := blob.ParseLocation(uri)
	if err != nil {
		return nil, err
	}
	if loc.Scheme == "gs" {
		if rt.Google == nil {
			return nil, errors.New("a gs:// audit archive requires CT_CLOUD=gcp")
		}
		// The bucket's locked retention policy refuses to replace or delete an
		// object younger than the retention period.
		return blob.NewGCS(loc, rt.Google.Bearer(gcpid.ScopeCloudPlatform), nil)
	}
	if loc.Scheme == "azblob" {
		if rt.Identity == nil {
			return nil, errors.New("an azblob:// audit archive requires CT_CLOUD=azure")
		}
		// The container's time-based immutability policy applies to every blob
		// and refuses to replace or delete one under retention.
		return blob.NewAzure(loc, rt.Identity.Bearer(azureid.ResourceStorage), nil)
	}
	if loc.Scheme == "file" {
		if rt.Base.Environment != config.EnvLocal {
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

func notifyPolicy(n config.Notify, env config.Environment) notify.Policy {
	return notify.Policy{WebhookHosts: n.WebhookHosts, AllowHTTP: env == config.EnvLocal, EmailEnabled: n.EmailTransport != "none"}
}

func newMailer(ctx context.Context, n config.Notify, rt *app.Runtime, lookup config.LookupFunc) (notify.Mailer, error) {
	switch n.EmailTransport {
	case "ses":
		c, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(n.AWSRegion))
		if err != nil {
			return nil, fmt.Errorf("load AWS configuration: %w", err)
		}
		return notify.SESMailer{Client: sesv2.NewFromConfig(c), From: n.EmailFrom, ConfigurationSet: n.SESConfigurationSet}, nil
	case "smtp":
		m := notify.SMTPMailer{Addr: n.SMTPAddr, From: n.EmailFrom, Username: n.SMTPUsername}
		if n.SMTPPasswordRef != "" {
			res := &secretref.Resolver{Lookup: lookup}
			if strings.HasPrefix(n.SMTPPasswordRef, "azure-kv:") && rt.Identity != nil {
				res.KeyVault = rt.Identity.Bearer(azureid.ResourceKeyVault)
			}
			if strings.HasPrefix(n.SMTPPasswordRef, "gcp-sm:") && rt.Google != nil {
				res.SecretManager = rt.Google.Bearer(gcpid.ScopeCloudPlatform)
			}
			if strings.HasPrefix(n.SMTPPasswordRef, "aws-sm:") {
				c, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(n.AWSRegion))
				if err != nil {
					return nil, fmt.Errorf("load AWS configuration: %w", err)
				}
				res.Secrets = secretsmanager.NewFromConfig(c)
			}
			ref := n.SMTPPasswordRef
			m.Password = func(ctx context.Context) (string, error) { return res.Resolve(ctx, ref) }
		}
		return m, nil
	case "log":
		return notify.LogMailer{Logger: rt.Logger}, nil
	default:
		return nil, nil
	}
}

// schedule enqueues one job of kind per tenant every interval. The dedupe key
// keeps at most one pending job per tenant, so several workers do not pile
// up jobs.
func schedule(ctx context.Context, logger *slog.Logger, pool *pgxpool.Pool, kind, dedupe string, interval time.Duration) {
	enqueue := func() {
		tenants, err := dbgen.New(pool).ListActiveTenantIDs(ctx)
		if err != nil {
			logger.WarnContext(ctx, "list tenants for scheduled jobs failed", slog.String("kind", kind), slog.Any("error", err))
			return
		}
		for _, t := range tenants {
			err := db.InTenant(ctx, pool, tenancy.ID(t), func(q *dbgen.Queries) error {
				_, _, err := jobs.Enqueue(ctx, q, kind, map[string]string{}, jobs.Options{MaxAttempts: 10, DedupeKey: dedupe})
				return err
			})
			if err != nil && !strings.Contains(err.Error(), "context canceled") {
				logger.WarnContext(ctx, "enqueue scheduled job failed", slog.String("kind", kind), slog.String("tenant_id", t), slog.Any("error", err))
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
