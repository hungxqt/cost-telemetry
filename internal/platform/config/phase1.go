package config

import (
	"net/url"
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
	// AuditArchiveURI is the Object Lock bucket of the audit export
	// (s3://<bucket>, or file:///<dir> in local); empty disables export.
	AuditArchiveURI     string
	AuditExportInterval time.Duration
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
		AuditArchiveURI:      r.str("CT_AUDIT_ARCHIVE_URI", ""),
		AuditExportInterval:  r.duration("CT_AUDIT_EXPORT_INTERVAL", time.Hour),
	}
	if a := w.AuditArchiveURI; a != "" && !strings.HasPrefix(a, "s3://") && !strings.HasPrefix(a, "file://") {
		r.fail("CT_AUDIT_ARCHIVE_URI", "must start with s3:// or file://")
	}
	if strings.HasPrefix(w.AuditArchiveURI, "s3://") && !ValidRegion(w.AWSRegion) {
		r.fail("CT_AWS_REGION", "is required with an s3:// audit archive")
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

// Auth holds API authentication settings. "oidc" signs users in with their
// tenant's identity provider; "none" denies every non-public route; "local"
// grants a fixed development principal and is refused outside
// CT_ENVIRONMENT=local.
type Auth struct {
	Mode          string // "none", "local" or "oidc"
	LocalTenant   string
	RedirectURL   string // absolute URL of /api/v1/auth/callback
	DefaultTenant string // tenant of /api/v1/auth/login without ?tenant=
	CookieSecure  bool
	SessionIdle   time.Duration
	SessionMaxAge time.Duration
	// Breakglass enables POST /api/v1/auth/breakglass with oidc. Without
	// issued credentials (migrate breakglass-issue) it accepts nobody.
	Breakglass bool
}

var tenantPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// LoadAuth reads CT_AUTH_MODE and CT_AUTH_LOCAL_TENANT.
func LoadAuth(lookup LookupFunc, env Environment) (Auth, error) {
	r := reader{lookup: lookup}
	a := Auth{
		Mode:          r.oneOf("CT_AUTH_MODE", "none", "none", "local", "oidc"),
		LocalTenant:   r.str("CT_AUTH_LOCAL_TENANT", ""),
		RedirectURL:   r.str("CT_AUTH_REDIRECT_URL", ""),
		DefaultTenant: r.str("CT_AUTH_DEFAULT_TENANT", ""),
		CookieSecure:  r.boolean("CT_AUTH_COOKIE_SECURE", true),
		SessionIdle:   r.duration("CT_SESSION_IDLE_TIMEOUT", 30*time.Minute),
		SessionMaxAge: r.duration("CT_SESSION_MAX_AGE", 12*time.Hour),
		Breakglass:    r.boolean("CT_AUTH_BREAKGLASS", true),
	}
	if a.Mode == "oidc" {
		u, err := url.Parse(a.RedirectURL)
		switch {
		case err != nil || u.Host == "" || !strings.HasSuffix(u.Path, "/api/v1/auth/callback"):
			r.fail("CT_AUTH_REDIRECT_URL", "must be the absolute URL of /api/v1/auth/callback")
		case u.Scheme != "https" && env != EnvLocal:
			r.fail("CT_AUTH_REDIRECT_URL", "must use https outside CT_ENVIRONMENT=local")
		}
		if a.DefaultTenant != "" && !tenantPattern.MatchString(a.DefaultTenant) {
			r.fail("CT_AUTH_DEFAULT_TENANT", "must be a tenant ID")
		}
	}
	if !a.CookieSecure && env != EnvLocal {
		r.fail("CT_AUTH_COOKIE_SECURE", "may only be false when CT_ENVIRONMENT=local")
	}
	if a.SessionIdle < time.Minute || a.SessionIdle > 24*time.Hour {
		r.fail("CT_SESSION_IDLE_TIMEOUT", "must be between 1m and 24h")
	}
	if a.SessionMaxAge < a.SessionIdle || a.SessionMaxAge > 7*24*time.Hour {
		r.fail("CT_SESSION_MAX_AGE", "must be at least the idle timeout and at most 168h")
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
