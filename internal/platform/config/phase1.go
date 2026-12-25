package config

import (
	"regexp"
	"strings"
	"time"
)

// Ingest holds the settings of cmd/ingest.
type Ingest struct {
	// LakeURI is the cell's lake: s3://<bucket>[/<prefix>], or file:///<dir>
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
	case in.LakeURI != "" && !strings.HasPrefix(in.LakeURI, "s3://") && !strings.HasPrefix(in.LakeURI, "file://"):
		r.fail("CT_LAKE_URI", "must start with s3:// or file://")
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

// Worker holds the settings of cmd/worker.
type Worker struct {
	Concurrency   int
	PollInterval  time.Duration
	LeaseDuration time.Duration
	JobTimeout    time.Duration
	ShutdownGrace time.Duration
	// PipelineStarter is "none" or "stepfunctions". With "none" the worker
	// does not handle ingest.start; locally "ingest work" does.
	PipelineStarter      string
	PipelineStateMachine string
	AWSRegion            string
}

var stateMachineARN = regexp.MustCompile(`^arn:aws[a-z-]*:states:[a-z0-9-]+:[0-9]{12}:stateMachine:[A-Za-z0-9_-]{1,80}$`)

// LoadWorker reads the CT_WORKER_* and CT_PIPELINE_* variables.
func LoadWorker(lookup LookupFunc) (Worker, error) {
	r := reader{lookup: lookup}
	w := Worker{
		Concurrency:          int(r.int64("CT_WORKER_CONCURRENCY", 4, 1, 64)),
		PollInterval:         r.duration("CT_WORKER_POLL_INTERVAL", 2*time.Second),
		LeaseDuration:        r.duration("CT_WORKER_LEASE_DURATION", 60*time.Second),
		JobTimeout:           r.duration("CT_WORKER_JOB_TIMEOUT", 15*time.Minute),
		ShutdownGrace:        r.duration("CT_WORKER_SHUTDOWN_GRACE", 20*time.Second),
		PipelineStarter:      r.oneOf("CT_PIPELINE_STARTER", "none", "none", "stepfunctions"),
		PipelineStateMachine: r.str("CT_PIPELINE_STATE_MACHINE_ARN", ""),
		AWSRegion:            r.str("CT_AWS_REGION", ""),
	}
	if w.PipelineStarter == "stepfunctions" {
		if !stateMachineARN.MatchString(w.PipelineStateMachine) {
			r.fail("CT_PIPELINE_STATE_MACHINE_ARN", "must be a state machine ARN when CT_PIPELINE_STARTER=stepfunctions")
		}
		if !ValidRegion(w.AWSRegion) {
			r.fail("CT_AWS_REGION", "is required when CT_PIPELINE_STARTER=stepfunctions")
		}
	}
	if w.LeaseDuration < 6*time.Second {
		r.fail("CT_WORKER_LEASE_DURATION", "must be at least 6s")
	}
	return w, r.err()
}

// Auth holds API authentication settings. Single sign-on arrives in phase 2;
// until then "none" denies every non-public route and "local" grants a fixed
// development principal, which is refused outside CT_ENVIRONMENT=local.
type Auth struct {
	Mode        string // "none" or "local"
	LocalTenant string
}

var tenantPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// LoadAuth reads CT_AUTH_MODE and CT_AUTH_LOCAL_TENANT.
func LoadAuth(lookup LookupFunc, env Environment) (Auth, error) {
	r := reader{lookup: lookup}
	a := Auth{
		Mode:        r.oneOf("CT_AUTH_MODE", "none", "none", "local"),
		LocalTenant: r.str("CT_AUTH_LOCAL_TENANT", ""),
	}
	if a.Mode == "local" {
		if env != EnvLocal {
			r.fail("CT_AUTH_MODE", "local is only allowed when CT_ENVIRONMENT=local")
		}
		if !tenantPattern.MatchString(a.LocalTenant) {
			r.fail("CT_AUTH_LOCAL_TENANT", "must be a tenant ID when CT_AUTH_MODE=local")
		}
	}
	return a, r.err()
}
