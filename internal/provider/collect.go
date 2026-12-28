package provider

import (
	"context"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Source is a data source with its provider-specific configuration, loaded
// from the tenant's rows under row level security.
type Source struct {
	Tenant tenancy.ID
	Row    dbgen.CtDataSource
	Azure  *dbgen.CtDataSourceAzure // set for azure_focus sources
	GCP    *dbgen.CtDataSourceGcp   // set for gcp_focus sources
}

// Kind returns the source kind.
func (s Source) Kind() Kind { return Kind(s.Row.Kind) }

// Provider returns the data provider.
func (s Source) Provider() Name { return Name(s.Row.Provider) }

// Local reports whether the source reads a file:// export (local development).
func (s Source) Local() bool { return len(s.Row.ExportUri) >= 7 && s.Row.ExportUri[:7] == "file://" }

// File formats of a delivery.
const (
	FormatParquet = "parquet"
	FormatCSV     = "csv"
	FormatCSVGzip = "csv_gzip"
)

// Delivery is the latest complete export of one billing period.
type Delivery struct {
	Period time.Time // first day of the month, UTC
	// ID identifies the delivery: the CUR execution ID, the Azure export run
	// ID, or a watermark of the GCP export. A new ID means changed data.
	ID            string
	DeliveredAt   *time.Time
	SchemaVersion string
	Format        string
	// SourceRows is the row count reported by the provider, or nil.
	SourceRows *int64
	// Files are opaque references for Fetch; Bytes is their total size.
	Files []RemoteFile
}

// RemoteFile is one file of a delivery.
type RemoteFile struct {
	Ref   string `json:"ref"`
	Bytes int64  `json:"bytes,omitempty"`
	Rows  *int64 `json:"rows,omitempty"`
}

// LocalFile is a fetched file in the pipeline's work directory.
type LocalFile struct {
	Path  string
	Name  string // file name to keep in the bronze lake
	Bytes int64
}

// Collector reads the cost export of one source.
type Collector interface {
	// Deliveries returns the latest complete delivery of every billing
	// period from from (inclusive), oldest first. A billing period whose
	// delivery is still being written is left out.
	Deliveries(ctx context.Context, from time.Time) ([]Delivery, error)
	// Fetch downloads the files of d into dir.
	Fetch(ctx context.Context, d Delivery, dir string) ([]LocalFile, error)
}

// Checker tests the connection of a source without reading cost rows: it
// authenticates, lists the export and reads its metadata.
type Checker interface {
	Check(ctx context.Context) (CheckResult, error)
}

// CheckResult is the outcome of a connection test, step by step.
type CheckResult struct {
	Steps []CheckStep `json:"steps"`
}

// CheckStep is one step of a connection test.
type CheckStep struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

// OK reports whether every step succeeded.
func (r CheckResult) OK() bool {
	for _, s := range r.Steps {
		if s.Status != StatusOK {
			return false
		}
	}
	return len(r.Steps) > 0
}

// LoadSources returns the enabled sources of a tenant with their provider
// configuration. A source whose configuration row is missing is returned
// with a nil configuration; its adapter reports it as not configured.
func LoadSources(ctx context.Context, q *dbgen.Queries, tenant tenancy.ID) ([]Source, error) {
	rows, err := q.ListEnabledDataSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Source, 0, len(rows))
	for _, r := range rows {
		src := Source{Tenant: tenant, Row: r}
		switch Kind(r.Kind) {
		case KindAzureFOCUS:
			cfg, err := q.GetDataSourceAzure(ctx, r.SourceID)
			if err != nil && !db.IsNotFound(err) {
				return nil, err
			}
			if err == nil {
				src.Azure = &cfg
			}
		case KindGCPFOCUS:
			cfg, err := q.GetDataSourceGCP(ctx, r.SourceID)
			if err != nil && !db.IsNotFound(err) {
				return nil, err
			}
			if err == nil {
				src.GCP = &cfg
			}
		}
		out = append(out, src)
	}
	return out, nil
}

// LoadSource returns one source of a tenant with its configuration.
func LoadSource(ctx context.Context, q *dbgen.Queries, tenant tenancy.ID, sourceID string) (Source, error) {
	r, err := q.GetDataSource(ctx, sourceID)
	if err != nil {
		return Source{}, err
	}
	src := Source{Tenant: tenant, Row: r}
	switch Kind(r.Kind) {
	case KindAzureFOCUS:
		cfg, err := q.GetDataSourceAzure(ctx, sourceID)
		if err == nil {
			src.Azure = &cfg
		} else if !db.IsNotFound(err) {
			return Source{}, err
		}
	case KindGCPFOCUS:
		cfg, err := q.GetDataSourceGCP(ctx, sourceID)
		if err == nil {
			src.GCP = &cfg
		} else if !db.IsNotFound(err) {
			return Source{}, err
		}
	}
	return src, nil
}
