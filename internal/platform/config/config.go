// Package config loads typed configuration from environment variables.
//
// Every entrypoint passes an explicit lookup function (normally os.LookupEnv).
// This keeps configuration testable and avoids hidden global state. All
// variables use the CT_ prefix; OpenTelemetry exporters additionally read the
// standard OTEL_* variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LookupFunc returns the value of an environment variable and whether it is set.
type LookupFunc func(key string) (string, bool)

// Environment identifies a deployment environment.
type Environment string

// Supported environments. "local" is used for Docker Compose and tests.
const (
	EnvLocal Environment = "local"
	EnvDev   Environment = "dev"
	EnvStg   Environment = "stg"
	EnvProd  Environment = "prod"
)

// Strict reports whether the environment must apply the full security baseline.
func (e Environment) Strict() bool { return e == EnvStg || e == EnvProd }

// Base holds settings shared by every entrypoint.
type Base struct {
	Environment Environment
	LogLevel    slog.Level
	LogFormat   string // "json" or "text"
	Traces      string // "none" or "otlp"
}

// HTTP holds settings for the API server.
type HTTP struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
	MaxBodyBytes      int64
	HSTS              bool
}

// Database holds PostgreSQL connection settings.
type Database struct {
	URL      string
	Password string // optional; overrides the password embedded in URL
	MaxConns int32
	// Auth is password, rds_iam, entra or cloudsql_iam. With rds_iam every new
	// connection uses an RDS IAM authentication token (Region is then
	// required); with entra a Microsoft Entra token of the managed identity
	// AzureClientID (ADR-0015); with cloudsql_iam a Google token of the
	// runtime's service account (ADR-0016). IAMAuth is Auth == rds_iam.
	Auth          string
	IAMAuth       bool
	Region        string
	AzureClientID string
	// Role, when set, is the group role every connection switches to with
	// SET ROLE, so that the objects the migrate login creates belong to it
	// (ct_owner on GCP, where logins are service accounts).
	Role string
	// TLSRoots "rds" verifies the server certificate against the embedded
	// Amazon RDS bundle and the host name (verify-full). "pem" verifies the
	// chain against TLSCAPEM without the host name (verify-ca), for Cloud SQL,
	// whose instance certificates do not name the private IP (ADR-0016). ""
	// uses the URL's sslmode.
	TLSRoots string
	TLSCAPEM string
}

// AI holds Amazon Bedrock settings. Validation of routing and approvals is
// done by the assistant package so that policy rules live in one place.
type AI struct {
	Enabled                bool
	Region                 string
	ModelID                string
	EmbeddingModelID       string
	GuardrailID            string
	GuardrailVersion       string
	AllowCrossRegion       bool
	CrossRegionApprovalRef string
	// Prices per million tokens as decimal strings, for cost estimates and
	// the tenant budget; empty means unknown (no estimate, no budget check).
	PriceInputPerMTok  string
	PriceOutputPerMTok string
	// UserDailyQuestions caps questions per user per UTC day.
	UserDailyQuestions int
	// TenantMonthlyBudget caps the estimated cost per tenant per month; empty: none.
	TenantMonthlyBudget string
	MaxToolRounds       int
}

// LoadBase reads CT_ENVIRONMENT, CT_LOG_LEVEL, CT_LOG_FORMAT and CT_TRACES_EXPORTER.
func LoadBase(lookup LookupFunc) (Base, error) {
	r := reader{lookup: lookup}
	env := Environment(r.oneOf("CT_ENVIRONMENT", "", string(EnvLocal), string(EnvDev), string(EnvStg), string(EnvProd)))
	b := Base{
		Environment: env,
		LogLevel:    r.logLevel("CT_LOG_LEVEL", slog.LevelInfo),
		LogFormat:   r.oneOf("CT_LOG_FORMAT", "json", "json", "text"),
		Traces:      r.oneOf("CT_TRACES_EXPORTER", "none", "none", "otlp"),
	}
	return b, r.err()
}

// LoadHTTP reads the CT_HTTP_* variables.
func LoadHTTP(lookup LookupFunc) (HTTP, error) {
	r := reader{lookup: lookup}
	h := HTTP{
		Addr:              r.str("CT_HTTP_ADDR", ":8080"),
		ReadHeaderTimeout: r.duration("CT_HTTP_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:       r.duration("CT_HTTP_READ_TIMEOUT", 30*time.Second),
		WriteTimeout:      r.duration("CT_HTTP_WRITE_TIMEOUT", 60*time.Second),
		IdleTimeout:       r.duration("CT_HTTP_IDLE_TIMEOUT", 120*time.Second),
		ShutdownTimeout:   r.duration("CT_HTTP_SHUTDOWN_TIMEOUT", 20*time.Second),
		MaxBodyBytes:      r.int64("CT_HTTP_MAX_BODY_BYTES", 1<<20, 1, 1<<30),
		HSTS:              r.boolean("CT_HTTP_HSTS", true),
	}
	return h, r.err()
}

var dbRolePattern = regexp.MustCompile(`^ct_[a-z0-9_]{1,40}$`)

// LoadDatabase reads <prefix>_URL, <prefix>_PASSWORD, <prefix>_MAX_CONNS,
// <prefix>_AUTH, <prefix>_ROLE and <prefix>_TLS_CA.
// The API, worker, agent and ingest use the prefix CT_DATABASE (application
// role); the migrate command uses CT_MIGRATION_DATABASE (owner role).
func LoadDatabase(lookup LookupFunc, prefix string) (Database, error) {
	r := reader{lookup: lookup}
	d := Database{
		URL:      r.required(prefix + "_URL"),
		Password: r.str(prefix+"_PASSWORD", ""),
		MaxConns: int32(r.int64(prefix+"_MAX_CONNS", 10, 1, 200)), //nolint:gosec // bounded to [1, 200] above
		Region:   r.str("CT_AWS_REGION", ""),
		TLSRoots: r.oneOf(prefix+"_TLS_CA", "none", "none", "rds", "pem"),
		TLSCAPEM: r.str(prefix+"_TLS_CA_PEM", ""),
	}
	if d.TLSRoots == "none" {
		d.TLSRoots = ""
	}
	if d.TLSRoots == "pem" && !strings.Contains(d.TLSCAPEM, "-----BEGIN CERTIFICATE-----") {
		r.fail(prefix+"_TLS_CA_PEM", "must hold the server CA certificate in PEM when %s_TLS_CA=pem", prefix)
	}
	iam := r.boolean(prefix+"_IAM_AUTH", false)
	if _, set := r.raw(prefix + "_AUTH"); set {
		d.Auth = r.oneOf(prefix+"_AUTH", "password", "password", "rds_iam", "entra", "cloudsql_iam")
		if iam && d.Auth != "rds_iam" {
			r.fail(prefix+"_IAM_AUTH", "conflicts with %s_AUTH=%s", prefix, d.Auth)
		}
	} else if iam {
		d.Auth = "rds_iam"
	} else {
		d.Auth = "password"
	}
	d.IAMAuth = d.Auth == "rds_iam"
	if d.Auth == "cloudsql_iam" && d.Password != "" {
		r.fail(prefix+"_PASSWORD", "must be empty when %s_AUTH=cloudsql_iam", prefix)
	}
	if d.Role = r.str(prefix+"_ROLE", ""); d.Role != "" && !dbRolePattern.MatchString(d.Role) {
		r.fail(prefix+"_ROLE", "must be a group role name such as ct_owner")
	}
	if d.Auth == "entra" {
		d.AzureClientID = r.str("CT_AZURE_CLIENT_ID", "")
		if !ValidGUID(d.AzureClientID) {
			r.fail("CT_AZURE_CLIENT_ID", "is required when %s_AUTH=entra", prefix)
		}
		if d.Password != "" {
			r.fail(prefix+"_PASSWORD", "must be empty when %s_AUTH=entra", prefix)
		}
	}
	if d.IAMAuth {
		if !ValidRegion(d.Region) {
			r.fail("CT_AWS_REGION", "is required when %s_IAM_AUTH=true", prefix)
		}
		if d.Password != "" {
			r.fail(prefix+"_PASSWORD", "must be empty when %s_IAM_AUTH=true", prefix)
		}
	}
	return d, r.err()
}

// LoadAI reads the CT_AI_* variables. CT_AI_REGION defaults to CT_AWS_REGION.
func LoadAI(lookup LookupFunc) (AI, error) {
	r := reader{lookup: lookup}
	a := AI{
		Enabled:                r.boolean("CT_AI_ENABLED", false),
		Region:                 r.str("CT_AI_REGION", r.str("CT_AWS_REGION", "")),
		ModelID:                r.str("CT_AI_MODEL_ID", ""),
		EmbeddingModelID:       r.str("CT_AI_EMBEDDING_MODEL_ID", ""),
		GuardrailID:            r.str("CT_AI_GUARDRAIL_ID", ""),
		GuardrailVersion:       r.str("CT_AI_GUARDRAIL_VERSION", ""),
		AllowCrossRegion:       r.boolean("CT_AI_ALLOW_CROSS_REGION", false),
		CrossRegionApprovalRef: r.str("CT_AI_CROSS_REGION_APPROVAL_REF", ""),
		PriceInputPerMTok:      r.str("CT_AI_PRICE_INPUT_PER_MTOK", ""),
		PriceOutputPerMTok:     r.str("CT_AI_PRICE_OUTPUT_PER_MTOK", ""),
		UserDailyQuestions:     int(r.int64("CT_AI_USER_DAILY_QUESTIONS", 50, 1, 10000)),
		TenantMonthlyBudget:    r.str("CT_AI_TENANT_MONTHLY_BUDGET", ""),
		MaxToolRounds:          int(r.int64("CT_AI_MAX_TOOL_ROUNDS", 6, 1, 20)),
	}
	for key, v := range map[string]string{"CT_AI_PRICE_INPUT_PER_MTOK": a.PriceInputPerMTok,
		"CT_AI_PRICE_OUTPUT_PER_MTOK": a.PriceOutputPerMTok, "CT_AI_TENANT_MONTHLY_BUDGET": a.TenantMonthlyBudget} {
		if v != "" && !decimalPattern.MatchString(v) {
			r.fail(key, "must be a non-negative decimal such as 3.00, got %q", v)
		}
	}
	if a.TenantMonthlyBudget != "" && (a.PriceInputPerMTok == "" || a.PriceOutputPerMTok == "") {
		r.fail("CT_AI_TENANT_MONTHLY_BUDGET", "needs CT_AI_PRICE_INPUT_PER_MTOK and CT_AI_PRICE_OUTPUT_PER_MTOK")
	}
	return a, r.err()
}

var decimalPattern = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,10})?$`)

var regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)

// ValidRegion reports whether s looks like an AWS Region code.
func ValidRegion(s string) bool { return regionPattern.MatchString(s) }

// reader collects every parse error so that a misconfigured deployment
// reports all problems at once instead of one per restart.
type reader struct {
	lookup LookupFunc
	errs   []error
}

func (r *reader) err() error { return errors.Join(r.errs...) }

func (r *reader) fail(key, format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

func (r *reader) raw(key string) (string, bool) {
	v, ok := r.lookup(key)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	return v, v != ""
}

func (r *reader) str(key, def string) string {
	if v, ok := r.raw(key); ok {
		return v
	}
	return def
}

func (r *reader) required(key string) string {
	v, ok := r.raw(key)
	if !ok {
		r.fail(key, "is required")
	}
	return v
}

func (r *reader) oneOf(key, def string, allowed ...string) string {
	v, ok := r.raw(key)
	if !ok {
		if def == "" {
			r.fail(key, "is required (one of %s)", strings.Join(allowed, ", "))
		}
		return def
	}
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	r.fail(key, "must be one of %s, got %q", strings.Join(allowed, ", "), v)
	return def
}

func (r *reader) boolean(key string, def bool) bool {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		r.fail(key, "must be a boolean, got %q", v)
		return def
	}
	return b
}

func (r *reader) duration(key string, def time.Duration) time.Duration {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		r.fail(key, "must be a positive duration such as 30s, got %q", v)
		return def
	}
	return d
}

func (r *reader) int64(key string, def, minimum, maximum int64) int64 {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < minimum || n > maximum {
		r.fail(key, "must be an integer in [%d, %d], got %q", minimum, maximum, v)
		return def
	}
	return n
}

func (r *reader) logLevel(key string, def slog.Level) slog.Level {
	v, ok := r.raw(key)
	if !ok {
		return def
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(v)); err != nil {
		r.fail(key, "must be debug, info, warn or error, got %q", v)
		return def
	}
	return l
}
