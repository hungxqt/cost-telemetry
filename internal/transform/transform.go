// Package transform turns CUR 2.0 files into gold tables with SQL on an
// embedded DuckDB (ADR-0004, D11).
//
// It is the only package that may import DuckDB, which needs CGO. Files that
// import DuckDB carry the "cgo" build constraint; without CGO, Open returns
// ErrUnavailable so that the rest of the module still builds, vets and tests
// on machines without a C compiler. Only cmd/ingest is built with CGO.
//
// DuckDB reads and writes local files only: the pipeline downloads inputs
// from S3 with the AWS SDK and uploads outputs, so DuckDB never holds AWS
// credentials and needs no network extension. External access is limited to
// the work directory and extension autoloading is disabled.
package transform

import (
	"embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrUnavailable is returned by Open in binaries built without CGO.
var ErrUnavailable = errors.New("transform: built without DuckDB (CGO_ENABLED=0); use the ingest image")

//go:embed sql/*.sql
var sqlFiles embed.FS

// Options configures the engine. Size them from the task's CPU and memory.
type Options struct {
	// WorkDir is the only directory DuckDB may read or write.
	WorkDir     string
	MemoryLimit string // DuckDB syntax, for example "2GB"; default "2GB"
	Threads     int    // default 2
}

// CURInput is one billing period of one CUR 2.0 export.
type CURInput struct {
	Files         []string  // local Parquet files under WorkDir
	BillingPeriod time.Time // first day of the month, UTC
	// TagKeys are the resource tag keys copied into mart allocation_tags,
	// for example "user_project".
	TagKeys []string
	OutDir  string // under WorkDir
}

// CURResult describes the gold files written for a billing period.
type CURResult struct {
	FocusPath string
	FocusRows int64
	MartPath  string
	MartRows  int64
}

var memoryPattern = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,2})?(KB|MB|GB|TB|KiB|MiB|GiB|TiB)$`)

// TagKeyPattern limits tag keys to characters that need no SQL escaping
// beyond single quotes, which the pattern also excludes.
var TagKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.:/=+@-]{1,128}$`)

func (o *Options) validate() error {
	if o.WorkDir == "" {
		return errors.New("transform: WorkDir is required")
	}
	if o.MemoryLimit == "" {
		o.MemoryLimit = "2GB"
	}
	if !memoryPattern.MatchString(o.MemoryLimit) {
		return fmt.Errorf("transform: invalid memory limit %q", o.MemoryLimit)
	}
	if o.Threads <= 0 {
		o.Threads = 2
	}
	if o.Threads > 64 {
		return fmt.Errorf("transform: threads %d > 64", o.Threads)
	}
	return nil
}

func (in CURInput) validate() error {
	if len(in.Files) == 0 {
		return errors.New("transform: no input files")
	}
	if in.BillingPeriod.IsZero() || in.BillingPeriod.Day() != 1 {
		return fmt.Errorf("transform: billing period %v is not the first day of a month", in.BillingPeriod)
	}
	if len(in.TagKeys) > 10 {
		return errors.New("transform: at most 10 allocation tag keys")
	}
	for _, k := range in.TagKeys {
		if !TagKeyPattern.MatchString(k) {
			return fmt.Errorf("transform: invalid tag key %q", k)
		}
	}
	if in.OutDir == "" {
		return errors.New("transform: OutDir is required")
	}
	return nil
}

// column is a CUR 2.0 column read by the FOCUS mapping.
type column struct {
	name     string
	sqlType  string // type of the NULL substitute when the column is absent
	required bool
}

// curColumns lists every source column the mapping reads. Cost and
// amortization columns are required because EffectiveCost would be wrong
// without them; descriptive columns may be left out of the export.
var curColumns = []column{
	{"bill_billing_period_start_date", "TIMESTAMP", true},
	{"bill_billing_period_end_date", "TIMESTAMP", false},
	{"bill_payer_account_id", "VARCHAR", true},
	{"bill_payer_account_name", "VARCHAR", false},
	{"bill_invoicing_entity", "VARCHAR", false},
	{"identity_line_item_id", "VARCHAR", false},
	{"line_item_usage_account_id", "VARCHAR", true},
	{"line_item_usage_account_name", "VARCHAR", false},
	{"line_item_usage_start_date", "TIMESTAMP", true},
	{"line_item_usage_end_date", "TIMESTAMP", true},
	{"line_item_line_item_type", "VARCHAR", true},
	{"line_item_line_item_description", "VARCHAR", false},
	{"line_item_product_code", "VARCHAR", true},
	{"line_item_usage_type", "VARCHAR", false},
	{"line_item_operation", "VARCHAR", false},
	{"line_item_resource_id", "VARCHAR", false},
	{"line_item_availability_zone", "VARCHAR", false},
	{"line_item_usage_amount", "DOUBLE", false},
	{"line_item_unblended_cost", "DOUBLE", true},
	{"line_item_currency_code", "VARCHAR", true},
	{"pricing_public_on_demand_cost", "DOUBLE", true},
	{"pricing_unit", "VARCHAR", false},
	{"product", "MAP(VARCHAR, VARCHAR)", false},
	{"product_region_code", "VARCHAR", false},
	{"product_servicecode", "VARCHAR", false},
	{"product_sku", "VARCHAR", false},
	{"resource_tags", "MAP(VARCHAR, VARCHAR)", false},
	{"savings_plan_savings_plan_a_r_n", "VARCHAR", false},
	{"savings_plan_savings_plan_effective_cost", "DOUBLE", true},
	{"savings_plan_total_commitment_to_date", "DOUBLE", true},
	{"savings_plan_used_commitment", "DOUBLE", true},
	{"reservation_reservation_a_r_n", "VARCHAR", true},
	{"reservation_effective_cost", "DOUBLE", true},
	{"reservation_unused_amortized_upfront_fee_for_billing_period", "DOUBLE", true},
	{"reservation_unused_recurring_fee", "DOUBLE", true},
}

// RequiredColumns returns the CUR 2.0 columns an export must include.
func RequiredColumns() []string {
	var out []string
	for _, c := range curColumns {
		if c.required {
			out = append(out, c.name)
		}
	}
	return out
}

// sourceProjection builds the SELECT list of the source view from the
// columns present in the files, substituting typed NULLs for absent optional
// columns. It fails when a required column is missing.
func sourceProjection(present map[string]bool) (string, error) {
	var missing, cols []string
	for _, c := range curColumns {
		switch {
		case present[c.name]:
			cols = append(cols, quoteIdent(c.name))
		case c.required:
			missing = append(missing, c.name)
		default:
			cols = append(cols, fmt.Sprintf("CAST(NULL AS %s) AS %s", c.sqlType, quoteIdent(c.name)))
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("transform: the export lacks required CUR 2.0 columns: %s", strings.Join(missing, ", "))
	}
	return strings.Join(cols, ",\n    "), nil
}

// tagsJSON builds a DuckDB expression producing a JSON object of the tag
// keys. Empty values become null so that "" and a missing tag group together.
func tagsJSON(keys []string) string {
	if len(keys) == 0 {
		return "'{}'"
	}
	parts := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		parts = append(parts, quoteLiteral(k), "nullif(Tags["+quoteLiteral(k)+"], '')")
	}
	return "CAST(json_object(" + strings.Join(parts, ", ") + ") AS VARCHAR)"
}

func quoteIdent(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func render(name string, vars map[string]string) (string, error) {
	b, err := sqlFiles.ReadFile("sql/" + name)
	if err != nil {
		return "", err
	}
	s := string(b)
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	if i := strings.Index(s, "{{"); i >= 0 {
		return "", fmt.Errorf("transform: %s has an unfilled placeholder near %q", name, s[i:min(len(s), i+30)])
	}
	return s, nil
}
