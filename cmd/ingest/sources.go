package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/gcpid"
	"github.com/hungxqt/cost-telemetry/internal/pipeline"
	"github.com/hungxqt/cost-telemetry/internal/platform/app"
	"github.com/hungxqt/cost-telemetry/internal/platform/config"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	awsprov "github.com/hungxqt/cost-telemetry/internal/provider/aws"
	"github.com/hungxqt/cost-telemetry/internal/provider/azure"
	"github.com/hungxqt/cost-telemetry/internal/provider/gcp"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/transform"
)

// newAdapters builds the provider adapters. Azure and GCP sources need the
// outbound identity federation of the cell; without it they report "not
// configured" (local file:// sources still work).
// adapterSet holds the provider adapters of the ingest task.
type adapterSet struct {
	byKind map[provider.Kind]pipeline.Adapter
	aws    awsprov.Adapter
	azure  azure.Adapter
	gcp    gcp.Adapter
}

func newAdapters(ctx context.Context, rt *app.Runtime, awsCfg awssdk.Config, cfg config.Ingest, f config.Federation) (adapterSet, error) {
	awsAdapter := awsprov.Adapter{Config: awsCfg, AllowFileSources: cfg.AllowFileSources, CostExplorerRegion: cfg.CostExplorerRegion}
	httpClient := federation.NewHTTPClient(5 * time.Minute)
	az := azure.Adapter{HTTP: httpClient, AllowFileSources: cfg.AllowFileSources}
	gc := gcp.Adapter{HTTP: httpClient, AllowFileSources: cfg.AllowFileSources, Logger: rt.Logger}
	if f.Enabled {
		stsCfg := awsCfg.Copy()
		stsCfg.Region = f.STSRegion
		client := sts.NewFromConfig(stsCfg)
		guard := &federation.Guard{Isolation: federation.Isolation(f.Isolation), RoleNameTemplate: f.TenantRoleTemplate,
			RemediationRoleTemplate: f.RemediationRoleTemplate, Client: client}
		if err := guard.Validate(); err != nil {
			return adapterSet{}, err
		}
		cache := &federation.Cache{}
		issuer := &federation.AWSIssuer{Client: client, Guard: guard, Cache: cache}
		az.Entra = &federation.Entra{Issuer: issuer, HTTP: federation.NewHTTPClient(30 * time.Second), Cache: cache}
		gc.Google = &federation.Google{Issuer: issuer, HTTP: federation.NewHTTPClient(30 * time.Second), Cache: cache}
		rt.Logger.InfoContext(ctx, "outbound identity federation enabled", "isolation", f.Isolation, "sts_region", f.STSRegion)
	}
	byKind := map[provider.Kind]pipeline.Adapter{
		provider.KindAWSCUR2:    awsAdapter,
		provider.KindAzureFOCUS: az,
		provider.KindGCPFOCUS:   gc,
	}
	if rt.Hosting.Cloud == config.CloudAzure {
		// An Azure cell reads Azure sources of its own tenant with the ingest
		// identity; AWS and GCP sources need tokens those clouds trust, which
		// an Azure cell does not issue yet (ADR-0015).
		az.Identity, az.IdentityTenantID = rt.Identity, rt.Hosting.AzureTenantID
		byKind[provider.KindAzureFOCUS] = az
		byKind[provider.KindAWSCUR2] = unavailable{"aws"}
		byKind[provider.KindGCPFOCUS] = unavailable{"gcp"}
	}
	if rt.Hosting.Cloud == config.CloudGCP {
		// A GCP cell reads GCP sources with the ingest service account, directly
		// or by impersonating the source's service account (ADR-0016).
		google := rt.Google
		gc.Identity = func(ctx context.Context) (federation.Token, error) {
			t, err := google.Token(ctx, gcpid.ScopeCloudPlatform)
			if err != nil {
				return federation.Token{}, provider.Wrap(provider.StatusUnavailable, "identity_token", err, "gcp: service account token")
			}
			return federation.NewToken(t.Value(), t.Expiry), nil
		}
		gc.Google = &federation.Google{HTTP: federation.NewHTTPClient(30 * time.Second), Cache: &federation.Cache{}}
		byKind[provider.KindGCPFOCUS] = gc
		byKind[provider.KindAWSCUR2] = unavailable{"aws"}
		byKind[provider.KindAzureFOCUS] = unavailable{"azure"}
	}
	return adapterSet{byKind: byKind, aws: awsAdapter, azure: az, gcp: gc}, nil
}

// unavailable is the adapter of a provider this cell cannot read.
type unavailable struct{ provider string }

func (u unavailable) err() error {
	return provider.Errorf(provider.StatusNotConfigured, "hosting",
		"%s sources are not available in a cell hosted outside AWS (ADR-0015, ADR-0016)", u.provider)
}

// Collector implements pipeline.Adapter.
func (u unavailable) Collector(context.Context, provider.Source) (provider.Collector, error) {
	return nil, u.err()
}

// Reference implements pipeline.Adapter.
func (u unavailable) Reference(context.Context, provider.Source) (cost.Reference, error) {
	return nil, u.err()
}

// projectRegions returns the regions of a GCP project in the source's
// billing data of the last 60 days, the locations its recommenders read.
func projectRegions(pool *pgxpool.Pool) func(ctx context.Context, src provider.Source, project string) ([]string, error) {
	return func(ctx context.Context, src provider.Source, project string) ([]string, error) {
		var out []string
		err := db.InTenantTx(ctx, pool, src.Tenant, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT DISTINCT region_id FROM ct.mart_cost_daily
WHERE source_id = $1 AND sub_account_id = $2 AND region_id <> '' AND usage_date >= current_date - 60
ORDER BY region_id LIMIT 20`, src.Row.SourceID, project)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r string
				if err := rows.Scan(&r); err != nil {
					return err
				}
				out = append(out, r)
			}
			return rows.Err()
		})
		return out, err
	}
}

func checkSource(ctx context.Context, p *pipeline.Pipeline, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("check-source", flag.ContinueOnError)
	fs.SetOutput(errOut)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	id := fs.String("id", "", "source ID")
	runID := fs.String("run-id", "", "run ID recorded in the source health")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	if *runID == "" {
		*runID = "check-" + time.Now().UTC().Format("20060102T150405Z")
	}
	res, err := p.CheckAndRecord(ctx, tenant, *runID, *id)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		return err
	}
	if !res.OK() {
		return errors.New("the connection test failed")
	}
	return nil
}

func operator() sources.Actor {
	who := os.Getenv("USER")
	if who == "" {
		who = os.Getenv("USERNAME")
	}
	if who == "" {
		who = "cli"
	}
	return sources.Actor{Type: audit.ActorOperator, ID: "cli:" + who}
}

func source(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, fcfg config.Federation, args []string, out io.Writer) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "add", "list", "health", "telemetry", "reload", "authority":
	default:
		return errors.New("usage: ingest source add|list|health|telemetry|reload|authority -tenant <tenant> [flags]")
	}
	fs := flag.NewFlagSet("source "+sub, flag.ContinueOnError)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	id := fs.String("id", "", "source ID, for example payer-main")
	name := fs.String("name", "", "display name")
	kind := fs.String("kind", "aws_cur2", "aws_cur2, azure_focus or gcp_focus")
	cfgFile := fs.String("config", "", "azure_focus or gcp_focus: JSON file with the provider configuration")
	export := fs.String("export", "", "aws_cur2: Data Export URI s3://<bucket>/<prefix>/<export-name>")
	roleARN := fs.String("role-arn", "", "aws_cur2: read-only role in the customer account")
	region := fs.String("region", "", "aws_cur2: Region of the export bucket")
	scope := fs.String("scope", "payer", "aws_cur2: payer or linked_account")
	tagKeys := fs.String("tag-keys", "", "comma-separated resource tag keys for the mart, for example user_project,user_team")
	telemetryRole := fs.String("role-name", "", "telemetry: name of the read-only CloudWatch role in every workload account (StackSet)")
	period := fs.String("period", "", "reload: billing period YYYY-MM (default: every period)")
	reason := fs.String("reason", "", "reload, authority: why")
	prov := fs.String("provider", "", "authority: aws, azure or gcp")
	billing := fs.String("billing-account", "", "authority: billing account ID")
	subAccount := fs.String("sub-account", "", "authority: sub account ID (default: the whole billing account)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	svc := &sources.Service{Pool: pool, Logger: rt.Logger, AllowFileSources: rt.Base.Environment == config.EnvLocal,
		Federation: sources.Federation{Issuer: fcfg.Issuer, SubjectTemplate: fcfg.SubjectTemplate, Isolation: fcfg.Isolation}}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	switch sub {
	case "list", "health":
		list, err := svc.List(ctx, tenant)
		if err != nil {
			return err
		}
		return enc.Encode(list)
	case "telemetry":
		var rn *string
		if *telemetryRole != "" {
			rn = telemetryRole
		}
		return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			n, err := q.SetDataSourceTelemetryRole(ctx, dbgen.SetDataSourceTelemetryRoleParams{SourceID: *id, TelemetryRoleName: rn})
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("source %s not found", *id)
			}
			_, err = fmt.Fprintf(out, "telemetry role of source %s set to %q\n", *id, *telemetryRole)
			return err
		})
	case "reload":
		var pp *time.Time
		if *period != "" {
			t, err := time.Parse("2006-01", *period)
			if err != nil {
				return fmt.Errorf("-period: %w", err)
			}
			pp = &t
		}
		req, err := svc.RequestReload(ctx, tenant, operator(), *id, pp, *reason)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "reload %s requested; the next run collects the period again\n", req)
		return err
	case "authority":
		err := svc.SetAuthority(ctx, tenant, operator(), sources.AuthorityRule{Provider: *prov, BillingAccountID: *billing,
			SubAccountID: *subAccount, SourceID: *id, Reason: *reason})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "source %s is authoritative for %s %s %s; every %s source is reloaded\n", *id, *prov, *billing, *subAccount, *prov)
		return err
	}

	in := sources.CreateInput{ID: *id, Name: *name, Kind: *kind}
	switch provider.Kind(*kind) {
	case provider.KindAWSCUR2:
		in.AWS = &sources.AWSInput{ExportURI: *export, RoleARN: *roleARN, Region: *region, ScopeType: *scope}
	case provider.KindAzureFOCUS, provider.KindGCPFOCUS:
		if *cfgFile == "" {
			return errors.New("-config is required for azure_focus and gcp_focus sources")
		}
		raw, err := os.ReadFile(*cfgFile) //nolint:gosec // the operator names the configuration file
		if err != nil {
			return err
		}
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if provider.Kind(*kind) == provider.KindAzureFOCUS {
			in.Azure = &sources.AzureInput{}
			err = dec.Decode(in.Azure)
		} else {
			in.GCP = &sources.GCPInput{}
			err = dec.Decode(in.GCP)
		}
		if err != nil {
			return fmt.Errorf("-config: %w", err)
		}
	default:
		return fmt.Errorf("unknown kind %q", *kind)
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
	created, err := svc.Create(ctx, tenant, operator(), in)
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		if err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
			raw, err := json.Marshal(keys)
			if err != nil {
				return err
			}
			_, err = q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: pipeline.TagKeysSetting, Value: raw})
			return err
		}); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "source %s created for tenant %s\n", created.ID, tenant); err != nil {
		return err
	}
	switch created.Identity.Method {
	case "assume_role":
		_, err = fmt.Fprintf(out, "ExternalId for the customer role template: %s\n", created.Identity.ExternalID)
	case "workload_identity":
		// The customer's Entra federated credential or Google pool provider
		// must trust exactly these three values.
		_, err = fmt.Fprintf(out, "Federated credential for the customer template:\n  issuer:   %s\n  subject:  %s\n  audience: %s\n",
			orUnset(created.Identity.Issuer), orUnset(created.Identity.Subject), created.Identity.Audience)
	}
	return err
}

// seedSources writes synthetic Azure and GCP FOCUS exports under dir and
// adds them as local sources of the tenant (local only). The data is made
// up: every name says "demo".
func seedSources(ctx context.Context, rt *app.Runtime, pool *pgxpool.Pool, args []string, out io.Writer) error {
	if rt.Base.Environment != config.EnvLocal {
		return errors.New("seed-sources is only allowed when CT_ENVIRONMENT=local")
	}
	fs := flag.NewFlagSet("seed-sources", flag.ContinueOnError)
	tenantFlag := fs.String("tenant", "", "tenant ID")
	dir := fs.String("dir", "", "directory for the synthetic exports, for example /data/exports")
	months := fs.Int("months", 13, "billing periods, ending with the current month")
	until := fs.String("until", "", "end of the data, YYYY-MM-DD (default: today, UTC)")
	overlap := fs.Bool("overlap", false, "also add a subscription-scope Azure export that overlaps the billing profile export")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenant, err := tenancy.ParseID(*tenantFlag)
	if err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("-dir is required")
	}
	end := time.Now().UTC().Truncate(24 * time.Hour)
	if *until != "" {
		if end, err = time.Parse("2006-01-02", *until); err != nil {
			return fmt.Errorf("-until: %w", err)
		}
	}
	azureDir := filepath.Join(*dir, "azure-container")
	gcpDir := filepath.Join(*dir, "gcp-focus")
	subs := []devdata.FOCUSSubAccount{
		{ID: "00000000-0000-4000-8000-00000000a001", Name: "demo-sub-web"},
		{ID: "00000000-0000-4000-8000-00000000a002", Name: "demo-sub-data"},
	}
	azSum, err := devdata.WriteAzureFOCUS(devdata.FOCUSOptions{Dir: azureDir, RootPath: "focus", ExportName: "demo-focus",
		Months: *months, Until: end, BillingAccountID: "demo-ba-0001:demo-bp-0001", Currency: "EUR", SubAccounts: subs, Seed: 7, Corrections: true})
	if err != nil {
		return err
	}
	if *overlap {
		if _, err := devdata.WriteAzureFOCUS(devdata.FOCUSOptions{Dir: azureDir, RootPath: "focus", ExportName: "demo-focus-sub",
			Months: *months, Until: end, BillingAccountID: "demo-ba-0001:demo-bp-0001", Currency: "EUR", SubAccounts: subs,
			OnlySubAccounts: []string{subs[0].ID}, Seed: 7, Corrections: true}); err != nil {
			return err
		}
	}
	gcpSum, err := devdata.WriteGCPFOCUS(devdata.FOCUSOptions{Dir: gcpDir, Months: *months, Until: end,
		BillingAccountID: "0D3E00-000000-00A001", Currency: "USD", Seed: 11, Corrections: true,
		SubAccounts: []devdata.FOCUSSubAccount{{ID: "demo-shop-prod", Name: "demo-shop-prod"}, {ID: "demo-analytics", Name: "demo-analytics"}}})
	if err != nil {
		return err
	}
	svc := &sources.Service{Pool: pool, Logger: rt.Logger, AllowFileSources: true}
	inputs := []sources.CreateInput{
		{ID: "azure-demo", Name: "Azure demo (billing profile)", Kind: string(provider.KindAzureFOCUS), Azure: &sources.AzureInput{
			EntraTenantID: "00000000-0000-4000-8000-000000000001", ClientID: "00000000-0000-4000-8000-000000000002",
			StorageAccount: "demoazurecost", Container: "costexports", RootPath: "focus", ExportName: "demo-focus",
			BillingScope: "/providers/Microsoft.Billing/billingAccounts/demo-ba-0001/billingProfiles/demo-bp-0001",
			ScopeType:    "billing_profile", LocalDir: filepath.ToSlash(azureDir)}},
		{ID: "gcp-demo", Name: "Google Cloud demo", Kind: string(provider.KindGCPFOCUS), GCP: &sources.GCPInput{
			BillingAccountID: "0D3E00-000000-00A001", ProjectID: "demo-billing-project", DatasetID: "gcp_billing_immutable_demo_us",
			TableID: "gcp_billing_export_focus_demo", JobProjectID: "demo-billing-project", Location: "US",
			WIFProvider: "//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/demo-pool/providers/demo-aws",
			LocalDir:    filepath.ToSlash(gcpDir)}},
	}
	if *overlap {
		inputs = append(inputs, sources.CreateInput{ID: "azure-demo-sub", Name: "Azure demo (one subscription)", Kind: string(provider.KindAzureFOCUS),
			Azure: &sources.AzureInput{EntraTenantID: "00000000-0000-4000-8000-000000000001", ClientID: "00000000-0000-4000-8000-000000000003",
				StorageAccount: "demoazurecost", Container: "costexports", RootPath: "focus", ExportName: "demo-focus-sub",
				BillingScope: "/subscriptions/" + subs[0].ID, ScopeType: "subscription", LocalDir: filepath.ToSlash(azureDir)}})
	}
	for _, in := range inputs {
		if _, err := svc.Create(ctx, tenant, operator(), in); err != nil {
			if !errors.Is(err, sources.ErrConflict) {
				return fmt.Errorf("source %s: %w", in.ID, err)
			}
			_, _ = fmt.Fprintf(out, "source %s exists; its data was rewritten\n", in.ID)
			continue
		}
		_, _ = fmt.Fprintf(out, "source %s created\n", in.ID)
	}
	// Copying Azure and Google Cloud data is denied by default; the demo
	// tenant allows its synthetic data, and the change is audited.
	if err := allowDemoProviders(ctx, pool, tenant, out); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"azure": azSum, "gcp": gcpSum})
}

func orUnset(s string) string {
	if s == "" {
		return "(federation is not configured in this cell)"
	}
	return s
}
