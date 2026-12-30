package config

import (
	"regexp"
	"strings"
)

// Ingest holds the settings of cmd/ingest.
type Ingest struct {
	// LakeURI is the cell's lake: s3://<bucket>[/<prefix>],
	// gs://<bucket>[/<prefix>] (ADR-0016), azblob://<account>/<container>[/<prefix>]
	// (ADR-0015), or file:///<dir>
	// in local only.
	LakeURI string
	// WorkDir holds downloaded inputs and DuckDB spill files; empty means a
	// directory under the system temporary directory.
	WorkDir           string
	LookbackMonths    int
	DuckDBMemoryLimit string
	DuckDBThreads     int
	AWSRegion         string
	// CostExplorerRegion hosts the Cost Explorer endpoint (us-east-1 in the
	// commercial partition).
	CostExplorerRegion string
	// AllowFileSources permits file:// data sources; only in local.
	AllowFileSources bool
}

var memoryLimitPattern = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,2})?(KB|MB|GB|TB|KiB|MiB|GiB|TiB)$`)

// LoadIngest reads CT_LAKE_URI, CT_INGEST_*, CT_DUCKDB_* and CT_AWS_REGION.
func LoadIngest(lookup LookupFunc, env Environment) (Ingest, error) {
	r := reader{lookup: lookup}
	in := Ingest{
		LakeURI:            r.required("CT_LAKE_URI"),
		WorkDir:            r.str("CT_INGEST_WORK_DIR", ""),
		LookbackMonths:     int(r.int64("CT_INGEST_LOOKBACK_MONTHS", 13, 1, 60)),
		DuckDBMemoryLimit:  r.str("CT_DUCKDB_MEMORY_LIMIT", "2GB"),
		DuckDBThreads:      int(r.int64("CT_DUCKDB_THREADS", 2, 1, 64)),
		AWSRegion:          r.str("CT_AWS_REGION", ""),
		CostExplorerRegion: r.str("CT_COST_EXPLORER_REGION", "us-east-1"),
		AllowFileSources:   env == EnvLocal,
	}
	switch {
	case strings.HasPrefix(in.LakeURI, "file://") && env != EnvLocal:
		r.fail("CT_LAKE_URI", "file:// is only allowed when CT_ENVIRONMENT=local")
	case in.LakeURI != "" && !strings.HasPrefix(in.LakeURI, "s3://") && !strings.HasPrefix(in.LakeURI, "gs://") && !strings.HasPrefix(in.LakeURI, "azblob://") && !strings.HasPrefix(in.LakeURI, "file://"):
		r.fail("CT_LAKE_URI", "must start with s3://, gs://, azblob:// or file://")
	}
	if !memoryLimitPattern.MatchString(in.DuckDBMemoryLimit) {
		r.fail("CT_DUCKDB_MEMORY_LIMIT", "must look like 2GB or 512MiB, got %q", in.DuckDBMemoryLimit)
	}
	if in.AWSRegion != "" && !ValidRegion(in.AWSRegion) {
		r.fail("CT_AWS_REGION", "is not a Region code: %q", in.AWSRegion)
	}
	if !ValidRegion(in.CostExplorerRegion) {
		r.fail("CT_COST_EXPLORER_REGION", "is not a Region code: %q", in.CostExplorerRegion)
	}
	if strings.HasPrefix(in.LakeURI, "s3://") && in.AWSRegion == "" {
		r.fail("CT_AWS_REGION", "is required with an s3:// lake")
	}
	return in, r.err()
}
