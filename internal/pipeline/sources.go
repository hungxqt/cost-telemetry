package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// AWSSources reads s3:// exports by assuming the customer's read-only role
// with the source's ExternalId. file:// exports are allowed only when
// AllowFileSources is set, which configuration permits in local only.
type AWSSources struct {
	Config           aws.Config // credentials of the cell's ingest role
	AllowFileSources bool
	// CostExplorerRegion hosts the Cost Explorer endpoint; default us-east-1.
	CostExplorerRegion string
}

// NewExternalID returns a random ExternalId for a new data source.
func NewExternalID() string {
	var b [20]byte
	_, _ = rand.Read(b[:])
	return "ct-" + hex.EncodeToString(b[:])
}

func (a AWSSources) assumed(tenant tenancy.ID, src dbgen.CtDataSource, region string) (aws.Config, error) {
	if src.RoleArn == nil || *src.RoleArn == "" {
		return aws.Config{}, fmt.Errorf("source %s has no role ARN", src.SourceID)
	}
	cfg := a.Config.Copy()
	if region != "" {
		cfg.Region = region
	}
	provider := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Config), *src.RoleArn, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = aws.String(src.ExternalID)
		o.RoleSessionName = "ct-ingest-" + tenant.String()
		o.Duration = time.Hour
	})
	cfg.Credentials = aws.NewCredentialsCache(provider)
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

// Export implements Sources.
func (a AWSSources) Export(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (blob.Store, string, error) {
	loc, name, err := cur.SplitExportURI(src.ExportUri)
	if err != nil {
		return nil, "", err
	}
	if loc.Scheme == "file" {
		if !a.AllowFileSources {
			return nil, "", errors.New("file:// data sources are only allowed in the local environment")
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

// Reference implements Sources: Cost Explorer of the payer account, through
// the same customer role. file:// sources have no reference.
func (a AWSSources) Reference(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (cost.Reference, error) {
	client, err := a.CostExplorer(ctx, tenant, src)
	if client == nil || err != nil {
		return nil, err
	}
	return cost.CostExplorer{Client: client}, nil
}

// CostExplorer returns a Cost Explorer client of the payer account, through
// the customer role, or nil for file:// sources. Cost Anomaly Detection uses it too.
func (a AWSSources) CostExplorer(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (*ce.Client, error) {
	if strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
	}
	region := a.CostExplorerRegion
	if region == "" {
		region = "us-east-1"
	}
	cfg, err := a.assumed(tenant, src, region)
	if err != nil {
		return nil, err
	}
	return ce.NewFromConfig(cfg), nil
}

// CostOptimizationHub returns the Cost Optimization Hub client of the payer
// (or delegated administrator) account through the customer role, or nil for
// file:// sources. The hub's endpoint is in the Cost Explorer Region.
func (a AWSSources) CostOptimizationHub(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (*coh.Client, error) {
	if strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
	}
	region := a.CostExplorerRegion
	if region == "" {
		region = "us-east-1"
	}
	cfg, err := a.assumed(tenant, src, region)
	if err != nil {
		return nil, err
	}
	return coh.NewFromConfig(cfg), nil
}

// CloudWatch returns a CloudWatch client of one workload account through the
// source's telemetry role (same ExternalId), or nil when the source has none.
func (a AWSSources) CloudWatch(_ context.Context, tenant tenancy.ID, src dbgen.CtDataSource, account, region string) (*cloudwatch.Client, error) {
	if src.TelemetryRoleName == nil || *src.TelemetryRoleName == "" || strings.HasPrefix(src.ExportUri, "file://") {
		return nil, nil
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
	provider := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Config), roleARN, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = aws.String(src.ExternalID)
		o.RoleSessionName = "ct-telemetry-" + tenant.String()
		o.Duration = time.Hour
	})
	cfg.Credentials = aws.NewCredentialsCache(provider)
	return cloudwatch.NewFromConfig(cfg), nil
}
