// Package aws is the AWS data provider: Data Exports CUR 2.0 in S3, Cost
// Explorer for reconciliation and Cost Anomaly Detection, Cost Optimization
// Hub for recommendations and CloudWatch for resource metrics.
//
// Every customer API call goes through the read-only role of the customer
// account, assumed with the source's own ExternalId.
package aws

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	coh "github.com/aws/aws-sdk-go-v2/service/costoptimizationhub"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/cur"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Adapter reads s3:// exports by assuming the customer's read-only role with
// the source's ExternalId. file:// exports are allowed only when
// AllowFileSources is set, which configuration permits in local only.
type Adapter struct {
	Config           awssdk.Config // credentials of the cell's ingest role
	AllowFileSources bool
	// CostExplorerRegion hosts the Cost Explorer endpoint; default us-east-1.
	CostExplorerRegion string
}

func isAWS(src dbgen.CtDataSource) bool { return src.Provider == string(provider.AWS) }

func (a Adapter) assumed(tenant tenancy.ID, src dbgen.CtDataSource, region string) (awssdk.Config, error) {
	if src.RoleArn == nil || *src.RoleArn == "" {
		return awssdk.Config{}, provider.Errorf(provider.StatusNotConfigured, "no_role", "source %s has no role ARN", src.SourceID)
	}
	if src.ExternalID == nil || *src.ExternalID == "" {
		return awssdk.Config{}, provider.Errorf(provider.StatusNotConfigured, "no_external_id", "source %s has no ExternalId", src.SourceID)
	}
	cfg := a.Config.Copy()
	if region != "" {
		cfg.Region = region
	}
	externalID := *src.ExternalID
	creds := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Config), *src.RoleArn, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = awssdk.String(externalID)
		o.RoleSessionName = "ct-ingest-" + tenant.String()
		o.Duration = time.Hour
	})
	// A new cache per source: credentials of one source are never reused for another.
	cfg.Credentials = awssdk.NewCredentialsCache(creds)
	return cfg, nil
}

// roleAccount returns the account ID of a role ARN.
func roleAccount(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 5 {
		return ""
	}
	return parts[4]
}

// Export returns a store rooted at the export and the export name.
func (a Adapter) Export(tenant tenancy.ID, src dbgen.CtDataSource) (blob.Store, string, error) {
	if !isAWS(src) {
		return nil, "", fmt.Errorf("aws: source %s is a %s source", src.SourceID, src.Provider)
	}
	loc, name, err := cur.SplitExportURI(src.ExportUri)
	if err != nil {
		return nil, "", provider.Wrap(provider.StatusNotConfigured, "export_uri", err, "invalid export URI")
	}
	if loc.Scheme == "file" {
		if !a.AllowFileSources {
			return nil, "", provider.Errorf(provider.StatusPolicyBlocked, "file_source", "file:// data sources are only allowed in the local environment")
		}
		fs, err := blob.NewFS(loc.Path)
		return fs, name, err
	}
	region := ""
	if src.BucketRegion != nil {
		region = *src.BucketRegion
	}
	cfg, err := a.assumed(tenant, src, region)
	if err != nil {
		return nil, "", err
	}
	store, err := blob.NewS3(s3.NewFromConfig(cfg), loc)
	if err != nil {
		return nil, "", err
	}
	// The export bucket must belong to the account of the customer role.
	store.ExpectedOwner = roleAccount(*src.RoleArn)
	return store, name, nil
}

// Collector implements the pipeline's provider adapter.
func (a Adapter) Collector(_ context.Context, src provider.Source) (provider.Collector, error) {
	store, name, err := a.Export(src.Tenant, src.Row)
	if err != nil {
		return nil, err
	}
	export, err := cur.NewExport(store, name)
	if err != nil {
		return nil, provider.Wrap(provider.StatusNotConfigured, "export_name", err, "invalid export")
	}
	return &curCollector{export: export, store: store}, nil
}

// Reference implements the pipeline's provider adapter: Cost Explorer of the
// payer account, through the same customer role. file:// sources have none.
func (a Adapter) Reference(ctx context.Context, src provider.Source) (cost.Reference, error) {
	client, err := a.CostExplorer(ctx, src.Tenant, src.Row)
	if client == nil || err != nil {
		return nil, err
	}
	return CostExplorer{Client: client}, nil
}

func (a Adapter) ceRegion() string {
	if a.CostExplorerRegion == "" {
		return "us-east-1"
	}
	return a.CostExplorerRegion
}

// CostExplorer returns a Cost Explorer client of the payer account, through
// the customer role, or nil for file:// and non-AWS sources. Cost Anomaly
// Detection uses it too.
func (a Adapter) CostExplorer(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (*ce.Client, error) {
	if !isAWS(src) || strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
	}
	cfg, err := a.assumed(tenant, src, a.ceRegion())
	if err != nil {
		return nil, err
	}
	return ce.NewFromConfig(cfg), nil
}

// CostOptimizationHub returns the Cost Optimization Hub client of the payer
// (or delegated administrator) account through the customer role, or nil for
// file:// and non-AWS sources. The hub's endpoint is in the Cost Explorer Region.
func (a Adapter) CostOptimizationHub(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (*coh.Client, error) {
	if !isAWS(src) || strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
	}
	cfg, err := a.assumed(tenant, src, a.ceRegion())
	if err != nil {
		return nil, err
	}
	return coh.NewFromConfig(cfg), nil
}

// CloudWatch returns a CloudWatch client of one workload account through the
// source's telemetry role (same ExternalId), or nil when the source has none.
func (a Adapter) CloudWatch(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource, account, region string) (*cloudwatch.Client, error) {
	if !isAWS(src) || src.TelemetryRoleName == nil || *src.TelemetryRoleName == "" || strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
	}
	if src.ExternalID == nil {
		return nil, errors.New("aws: source has no ExternalId")
	}
	partition := "aws"
	if src.RoleArn != nil {
		if parts := strings.Split(*src.RoleArn, ":"); len(parts) > 1 {
			partition = parts[1]
		}
	}
	roleARN := "arn:" + partition + ":iam::" + account + ":role/" + *src.TelemetryRoleName
	cfg := a.Config.Copy()
	cfg.Region = region
	externalID := *src.ExternalID
	creds := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Config), roleARN, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = awssdk.String(externalID)
		o.RoleSessionName = "ct-telemetry-" + tenant.String()
		o.Duration = time.Hour
	})
	cfg.Credentials = awssdk.NewCredentialsCache(creds)
	return cloudwatch.NewFromConfig(cfg), nil
}
