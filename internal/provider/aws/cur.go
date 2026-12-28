package aws

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/cur"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// curCollector lists and downloads the deliveries of a CUR 2.0 export.
type curCollector struct {
	export *cur.Export
	store  blob.Store
}

// Deliveries implements provider.Collector. A billing period without a
// manifest is still being delivered (the manifest comes last).
func (c *curCollector) Deliveries(ctx context.Context, from time.Time) ([]provider.Delivery, error) {
	periods, err := c.export.Periods(ctx)
	if err != nil {
		return nil, classify(err, "list billing periods")
	}
	var out []provider.Delivery
	for _, period := range periods {
		if period.Before(from) {
			continue
		}
		m, err := c.export.Manifest(ctx, period)
		if errors.Is(err, cur.ErrNoManifest) {
			continue
		}
		if err != nil {
			return nil, classify(err, "read manifest")
		}
		d := provider.Delivery{Period: period, ID: m.ExecutionID, SchemaVersion: provider.SchemaCUR2, Format: provider.FormatParquet}
		rows := m.AdditionalInfo.RowCount
		d.SourceRows = &rows
		for _, uri := range m.DataFiles {
			key, err := c.export.DataFileKey(uri, period)
			if err != nil {
				return nil, provider.Wrap(provider.StatusFailed, "manifest_file", err, "invalid manifest")
			}
			d.Files = append(d.Files, provider.RemoteFile{Ref: key})
		}
		out = append(out, d)
	}
	return out, nil
}

// Fetch implements provider.Collector.
func (c *curCollector) Fetch(ctx context.Context, d provider.Delivery, dir string) ([]provider.LocalFile, error) {
	out := make([]provider.LocalFile, 0, len(d.Files))
	for _, f := range d.Files {
		if err := blob.ValidKey(f.Ref); err != nil {
			return nil, err
		}
		local := filepath.Join(dir, strings.ReplaceAll(f.Ref, "/", "__"))
		n, err := blob.GetFile(ctx, c.store, f.Ref, local)
		if err != nil {
			return nil, classify(err, "download "+f.Ref)
		}
		out = append(out, provider.LocalFile{Path: local, Name: path.Base(f.Ref), Bytes: n})
	}
	return out, nil
}

// classify maps AWS API errors to provider statuses.
func classify(err error, op string) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch code := api.ErrorCode(); {
		case code == "AccessDenied" || code == "AccessDeniedException" || code == "UnauthorizedOperation" ||
			code == "AuthorizationError" || strings.HasSuffix(code, "Forbidden"):
			return provider.Wrap(provider.StatusPermissionDenied, "access_denied", err, op)
		case code == "Throttling" || code == "ThrottlingException" || code == "SlowDown" ||
			code == "RequestLimitExceeded" || code == "ServiceUnavailable" || code == "LimitExceededException":
			return provider.Wrap(provider.StatusUnavailable, "throttled", err, op)
		case code == "NoSuchBucket" || code == "NoSuchKey":
			return provider.Wrap(provider.StatusNotConfigured, "not_found", err, op)
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}

// CostExplorerAPI is the subset of the Cost Explorer client that is used.
type CostExplorerAPI interface {
	GetCostAndUsage(ctx context.Context, in *ce.GetCostAndUsageInput, opts ...func(*ce.Options)) (*ce.GetCostAndUsageOutput, error)
}

// CostExplorer compares with UnblendedCost, which matches the billed cost of
// CUR 2.0 including credits, refunds and tax. Each call is one paid request
// (about USD 0.01) whatever the number of months.
type CostExplorer struct {
	Client CostExplorerAPI
}

// Name implements cost.Reference.
func (CostExplorer) Name() string { return "cost_explorer" }

// Basis implements cost.Reference: Cost Explorer is a provider API separate
// from the export delivery. Its months are compared with billing periods, as
// before multi-cloud support, with a tolerance of 0.5%.
func (CostExplorer) Basis() cost.Basis {
	return cost.Basis{Assurance: provider.AssuranceProviderAPI, Period: cost.PeriodBilling, Cost: cost.CostBilled,
		ToleranceRatio: cost.DefaultTolerance}
}

// MonthlyTotals implements cost.Reference.
func (c CostExplorer) MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error) {
	out := map[string]map[string]money.Decimal{}
	in := &ce.GetCostAndUsageInput{
		TimePeriod:  &cetypes.DateInterval{Start: awssdk.String(from.Format("2006-01-02")), End: awssdk.String(to.Format("2006-01-02"))},
		Granularity: cetypes.GranularityMonthly,
		Metrics:     []string{"UnblendedCost"},
	}
	for {
		resp, err := c.Client.GetCostAndUsage(ctx, in)
		if err != nil {
			return nil, classify(err, "cost explorer")
		}
		for _, r := range resp.ResultsByTime {
			if r.TimePeriod == nil || r.TimePeriod.Start == nil {
				continue
			}
			start, err := time.Parse("2006-01-02", *r.TimePeriod.Start)
			if err != nil {
				return nil, fmt.Errorf("cost explorer: period %q: %w", *r.TimePeriod.Start, err)
			}
			m, ok := r.Total["UnblendedCost"]
			if !ok || m.Amount == nil {
				continue
			}
			amount, err := money.Parse(*m.Amount) // amounts are decimal strings, never floats
			if err != nil {
				return nil, fmt.Errorf("cost explorer: amount: %w", err)
			}
			period := start.Format("2006-01")
			if out[period] == nil {
				out[period] = map[string]money.Decimal{}
			}
			unit := awssdk.ToString(m.Unit)
			out[period][unit] = out[period][unit].Add(amount)
		}
		if resp.NextPageToken == nil {
			return out, nil
		}
		in.NextPageToken = resp.NextPageToken
	}
}
