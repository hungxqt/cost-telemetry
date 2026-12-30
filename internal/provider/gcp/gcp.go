// Package gcp is the Google Cloud data provider: the Cloud Billing FOCUS
// export (a BigQuery linked dataset, Preview), an optional same-origin
// cross-check with the standard usage cost export, the Recommender API and
// Cloud Monitoring.
//
// Queries run in the source's job project, which pays for them; a dry run
// and maximumBytesBilled bound their cost. Only the billing period being
// loaded and only the needed columns are read. Access is keyless through
// Workload Identity Federation.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Adapter reads GCP sources.
type Adapter struct {
	Google *federation.Google // nil: only file:// sources work, unless Identity is set
	// Identity, in a cell on GCP (ADR-0016), returns a token of the ingest
	// service account. It reads a source directly, or impersonates the
	// source's service account when one is configured; no outbound
	// federation is used.
	Identity         func(context.Context) (federation.Token, error)
	HTTP             *http.Client
	AllowFileSources bool
	Logger           *slog.Logger
	// BigQueryEndpoint is overridden in tests only.
	BigQueryEndpoint string
	RowsPerFile      int // default 200000
}

func (a Adapter) config(src provider.Source) error {
	if src.Kind() != provider.KindGCPFOCUS {
		return fmt.Errorf("gcp: source %s is a %s source", src.Row.SourceID, src.Kind())
	}
	if src.GCP == nil {
		return provider.Errorf(provider.StatusNotConfigured, "no_config", "gcp: source %s has no GCP configuration", src.Row.SourceID)
	}
	return nil
}

// Token returns a Google access token of a source.
func (a Adapter) Token(src provider.Source) func(context.Context) (federation.Token, error) {
	return func(ctx context.Context) (federation.Token, error) {
		if a.Identity != nil {
			if src.GCP.ServiceAccountEmail == nil || *src.GCP.ServiceAccountEmail == "" {
				return a.Identity(ctx)
			}
			if a.Google == nil {
				return federation.Token{}, errors.New("gcp: no token exchange client for impersonation")
			}
			return a.Google.Impersonate(ctx, federation.Request{Tenant: src.Tenant, SourceID: src.Row.SourceID}, a.Identity, *src.GCP.ServiceAccountEmail)
		}
		if a.Google == nil {
			return federation.Token{}, provider.Errorf(provider.StatusNotConfigured, "federation_off",
				"gcp: outbound identity federation is not configured in this cell")
		}
		req := federation.Request{Tenant: src.Tenant, SourceID: src.Row.SourceID}
		if src.Row.FederationAudience != nil {
			req.Audience = *src.Row.FederationAudience
		}
		sa := ""
		if src.GCP.ServiceAccountEmail != nil {
			sa = *src.GCP.ServiceAccountEmail
		}
		return a.Google.AccessToken(ctx, req, src.GCP.WifProvider, sa)
	}
}

func (a Adapter) bigQuery(src provider.Source) *BigQuery {
	return &BigQuery{Endpoint: a.BigQueryEndpoint, Project: src.GCP.JobProjectID, Location: src.GCP.Location,
		Token: a.Token(src), HTTP: a.HTTP, MaxBytesBilled: src.GCP.MaxBytesBilled}
}

// Collector implements the pipeline's adapter.
func (a Adapter) Collector(_ context.Context, src provider.Source) (provider.Collector, error) {
	if err := a.config(src); err != nil {
		return nil, err
	}
	if src.Local() {
		if !a.AllowFileSources {
			return nil, provider.Errorf(provider.StatusPolicyBlocked, "file_source", "file:// data sources are only allowed in the local environment")
		}
		loc, err := blob.ParseLocation(src.Row.ExportUri)
		if err != nil || loc.Scheme != "file" {
			return nil, provider.Errorf(provider.StatusNotConfigured, "export_uri", "gcp: invalid local export URI")
		}
		return &localCollector{dir: loc.Path}, nil
	}
	table := "`" + src.GCP.ProjectID + "." + src.GCP.DatasetID + "." + src.GCP.TableID + "`"
	return &collector{bq: a.bigQuery(src), table: table, rowsPerFile: a.RowsPerFile, logger: a.Logger, sourceID: src.Row.SourceID}, nil
}

type collector struct {
	bq          *BigQuery
	table       string // validated project.dataset.table, quoted
	rowsPerFile int
	logger      *slog.Logger
	sourceID    string
}

// Deliveries implements provider.Collector. The export appends rows with a
// growing x_ExportTime; the delivery of a billing period is its latest
// export time and row count, and Fetch reads exactly the rows up to it, so
// a snapshot is reproducible while the export keeps growing.
func (c *collector) Deliveries(ctx context.Context, from time.Time) ([]provider.Delivery, error) {
	sql := `SELECT FORMAT_TIMESTAMP('%Y-%m', BillingPeriodStart, 'UTC') AS period,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%E6SZ', MAX(x_ExportTime), 'UTC') AS watermark,
  CAST(COUNT(*) AS STRING) AS row_count
FROM ` + c.table + `
WHERE BillingPeriodStart >= @from
GROUP BY period
ORDER BY period`
	var out []provider.Delivery
	_, err := c.bq.Query(ctx, sql, []Param{{Name: "from", Type: "TIMESTAMP", Value: from.UTC().Format("2006-01-02 15:04:05")}},
		func(_ []string, rows [][]*string) error {
			for _, r := range rows {
				if len(r) < 3 || r[0] == nil || r[1] == nil || r[2] == nil {
					continue
				}
				d, err := delivery(*r[0], *r[1], *r[2])
				if err != nil {
					return err
				}
				out = append(out, d)
			}
			return nil
		})
	return out, err
}

func delivery(period, watermark, count string) (provider.Delivery, error) {
	p, err := time.Parse("2006-01", period)
	if err != nil {
		return provider.Delivery{}, fmt.Errorf("gcp: period %q: %w", period, err)
	}
	n, err := strconv.ParseInt(count, 10, 64)
	if err != nil {
		return provider.Delivery{}, fmt.Errorf("gcp: row count %q: %w", count, err)
	}
	at, err := time.Parse("2006-01-02T15:04:05.999999Z", watermark)
	if err != nil {
		return provider.Delivery{}, fmt.Errorf("gcp: export time %q: %w", watermark, err)
	}
	return provider.Delivery{Period: p.UTC(), ID: watermark + "/" + count, DeliveredAt: &at,
		SchemaVersion: provider.SchemaGCPFOCUS, Format: provider.FormatParquet, SourceRows: &n,
		Files: []provider.RemoteFile{{Ref: watermark}}}, nil
}

// Fetch implements provider.Collector.
func (c *collector) Fetch(ctx context.Context, d provider.Delivery, dir string) ([]provider.LocalFile, error) {
	if len(d.Files) != 1 {
		return nil, errors.New("gcp: a delivery has one watermark")
	}
	sql := `SELECT ` + selectList + `
FROM ` + c.table + `
WHERE BillingPeriodStart = @period AND x_ExportTime <= @watermark`
	params := []Param{
		{Name: "period", Type: "TIMESTAMP", Value: d.Period.UTC().Format("2006-01-02 15:04:05")},
		{Name: "watermark", Type: "TIMESTAMP", Value: d.Files[0].Ref},
	}
	w := newRowWriter(dir, c.rowsPerFile)
	defer w.abort()
	st, err := c.bq.Query(ctx, sql, params, func(cols []string, rows [][]*string) error {
		for _, r := range rows {
			row, err := toRow(cols, r)
			if err != nil {
				return err
			}
			if err := w.write(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	files, err := w.close()
	if err != nil {
		return nil, err
	}
	if c.logger != nil {
		c.logger.InfoContext(ctx, "bigquery delivery read", slog.String("source_id", c.sourceID),
			slog.String("billing_period", d.Period.Format("2006-01")), slog.Int64("bytes_processed", st.BytesProcessed),
			slog.Int64("bytes_billed", st.BytesBilled), slog.String("job_id", st.JobID), slog.Int64("rows", w.rows))
	}
	return files, nil
}

// Check implements provider.Checker: authenticate and dry-run the watermark
// query, which reads metadata columns only.
func (c *collector) Check(ctx context.Context) (provider.CheckResult, error) {
	var res provider.CheckResult
	n, err := c.bq.DryRun(ctx, `SELECT MAX(x_ExportTime) FROM `+c.table+
		` WHERE BillingPeriodStart >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 400 DAY)`, nil)
	if err != nil {
		s, _ := provider.StatusOf(err)
		res.Steps = append(res.Steps, provider.CheckStep{Name: "dry_run", Status: s, Detail: err.Error()})
		return res, nil
	}
	res.Steps = append(res.Steps, provider.CheckStep{Name: "dry_run", Status: provider.StatusOK,
		Detail: fmt.Sprintf("authenticated; reading the watermark processes about %d bytes", n)})
	ds, err := c.Deliveries(ctx, time.Now().UTC().AddDate(0, -1, 0))
	if err != nil {
		s, _ := provider.StatusOf(err)
		res.Steps = append(res.Steps, provider.CheckStep{Name: "watermark", Status: s, Detail: err.Error()})
		return res, nil
	}
	st := provider.CheckStep{Name: "watermark", Status: provider.StatusOK, Detail: fmt.Sprintf("%d recent billing periods", len(ds))}
	if len(ds) == 0 {
		st.Status, st.Detail = provider.StatusNoData, "the FOCUS table has no recent rows; the export may still be filling"
	}
	res.Steps = append(res.Steps, st)
	return res, nil
}

// Reference implements the pipeline's adapter: the standard usage cost
// export when configured. It comes from the same Cloud Billing data as the
// FOCUS export, so it is a same-origin cross-check, never shown as an
// independent reconciliation.
func (a Adapter) Reference(_ context.Context, src provider.Source) (cost.Reference, error) {
	if err := a.config(src); err != nil {
		return nil, err
	}
	if src.Local() || src.GCP.StandardExportTable == nil {
		return nil, nil
	}
	return StandardExport{BQ: a.bigQuery(src), Table: "`" + *src.GCP.StandardExportTable + "`"}, nil
}

// StandardExport sums the standard usage cost export by invoice month:
// cost plus credits, which is what BilledCost of the FOCUS export maps.
type StandardExport struct {
	BQ    *BigQuery
	Table string // validated project.dataset.table, quoted
}

// Name implements cost.Reference.
func (StandardExport) Name() string { return "gcp_standard_export" }

// Basis implements cost.Reference.
func (StandardExport) Basis() cost.Basis {
	return cost.Basis{Assurance: provider.AssuranceSameOrigin, Period: cost.PeriodBilling, Cost: cost.CostBilled,
		ToleranceRatio: cost.DefaultTolerance}
}

// MonthlyTotals implements cost.Reference. Costs are FLOAT64 in the
// standard export; each one is cast to NUMERIC before the sum and the
// result is read as text.
func (s StandardExport) MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error) {
	sql := `SELECT invoice.month AS month, currency,
  CAST(SUM(CAST(cost AS NUMERIC) + IFNULL((SELECT SUM(CAST(c.amount AS NUMERIC)) FROM UNNEST(credits) AS c), 0)) AS STRING) AS billed
FROM ` + s.Table + `
WHERE invoice.month >= @from AND invoice.month < @to
GROUP BY month, currency`
	out := map[string]map[string]money.Decimal{}
	_, err := s.BQ.Query(ctx, sql, []Param{
		{Name: "from", Type: "STRING", Value: from.Format("200601")},
		{Name: "to", Type: "STRING", Value: to.Format("200601")},
	}, func(_ []string, rows [][]*string) error {
		for _, r := range rows {
			if len(r) < 3 || r[0] == nil || r[1] == nil || r[2] == nil {
				continue
			}
			m, err := time.Parse("200601", *r[0])
			if err != nil {
				return fmt.Errorf("gcp: invoice month %q: %w", *r[0], err)
			}
			amount, err := money.Parse(*r[2])
			if err != nil {
				return fmt.Errorf("gcp: amount %q: %w", *r[2], err)
			}
			p := m.Format("2006-01")
			if out[p] == nil {
				out[p] = map[string]money.Decimal{}
			}
			out[p][*r[1]] = out[p][*r[1]].Add(amount)
		}
		return nil
	})
	return out, err
}
