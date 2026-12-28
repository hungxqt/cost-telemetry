package transform

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Input is one billing period of one source delivery.
type Input struct {
	Kind          provider.Kind
	SchemaVersion string
	Format        string    // provider.FormatParquet, FormatCSV or FormatCSVGzip
	Files         []string  // local files under WorkDir
	BillingPeriod time.Time // first day of the month, UTC
	TagKeys       []string
	OutDir        string // under WorkDir
}

// Result describes the gold files written for a billing period and the data
// quality checks of the delivery.
type Result struct {
	FocusPath            string
	FocusRows            int64
	MartPath             string
	MartRows             int64
	RowsRead             int64
	NormalizationVersion string
	Checks               []Check
}

// Check is one data quality check of a delivery.
type Check struct {
	Name   string
	Status string // pass, warn or fail
	Detail string
}

// Data quality statuses.
const (
	CheckPass = "pass"
	CheckWarn = "warn"
	CheckFail = "fail"
)

// Failed returns the failed checks.
func (r Result) Failed() []Check {
	var out []Check
	for _, c := range r.Checks {
		if c.Status == CheckFail {
			out = append(out, c)
		}
	}
	return out
}

func (in Input) validate() error {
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
	switch in.Format {
	case provider.FormatParquet, provider.FormatCSV, provider.FormatCSVGzip:
	default:
		return fmt.Errorf("transform: unsupported file format %q", in.Format)
	}
	return nil
}

// normalizer maps the delivery of one kind and schema version to the gold
// FOCUS table. Its version changes whenever its SQL changes the output.
type normalizer struct {
	version   string
	sqlFile   string
	columns   []column // source columns read by sqlFile
	provider  string
	scopeExpr string // commitment_scope of a gold row
}

// focusCommon are the FOCUS 1.0 columns that Azure and GCP exports share.
// Costs, currency, periods and identifiers are required: without them a
// charge cannot be counted correctly. Descriptive columns may be absent and
// become NULL ("not provided"), never a made-up value.
var focusCommon = []column{
	{"BilledCost", "VARCHAR", true},
	{"EffectiveCost", "VARCHAR", true},
	{"ListCost", "VARCHAR", true},
	{"ContractedCost", "VARCHAR", false},
	{"BillingCurrency", "VARCHAR", true},
	{"BillingAccountId", "VARCHAR", true},
	{"BillingAccountName", "VARCHAR", false},
	{"BillingPeriodStart", "VARCHAR", true},
	{"BillingPeriodEnd", "VARCHAR", false},
	{"ChargePeriodStart", "VARCHAR", true},
	{"ChargePeriodEnd", "VARCHAR", true},
	{"ChargeCategory", "VARCHAR", true},
	{"ChargeClass", "VARCHAR", false},
	{"ChargeDescription", "VARCHAR", false},
	{"ChargeFrequency", "VARCHAR", false},
	{"SubAccountId", "VARCHAR", true},
	{"SubAccountName", "VARCHAR", false},
	{"ServiceName", "VARCHAR", true},
	{"ServiceCategory", "VARCHAR", false},
	{"RegionId", "VARCHAR", false},
	{"RegionName", "VARCHAR", false},
	{"AvailabilityZone", "VARCHAR", false},
	{"ResourceId", "VARCHAR", false},
	{"ResourceName", "VARCHAR", false},
	{"ResourceType", "VARCHAR", false},
	{"SkuId", "VARCHAR", false},
	{"SkuPriceId", "VARCHAR", false},
	{"PricingCategory", "VARCHAR", false},
	{"PricingQuantity", "VARCHAR", false},
	{"PricingUnit", "VARCHAR", false},
	{"ConsumedQuantity", "VARCHAR", false},
	{"ConsumedUnit", "VARCHAR", false},
	{"ProviderName", "VARCHAR", false},
	{"PublisherName", "VARCHAR", false},
	{"InvoiceIssuerName", "VARCHAR", false},
	{"CommitmentDiscountId", "VARCHAR", false},
	{"CommitmentDiscountType", "VARCHAR", false},
	{"CommitmentDiscountStatus", "VARCHAR", false},
	{"CommitmentDiscountCategory", "VARCHAR", false},
	{"Tags", "VARCHAR", false},
}

func withExtra(extra ...column) []column {
	out := append([]column(nil), focusCommon...)
	return append(out, extra...)
}

var azureExtra = []column{
	{"x_ResourceGroupName", "VARCHAR", false},
	{"x_SkuMeterCategory", "VARCHAR", false},
	{"x_SkuMeterId", "VARCHAR", false},
	{"x_PricingCurrency", "VARCHAR", false},
	{"PricingCurrency", "VARCHAR", false},
	{"x_InvoiceId", "VARCHAR", false},
	{"InvoiceId", "VARCHAR", false},
}

var gcpExtra = []column{
	{"x_ServiceId", "VARCHAR", false},
	{"x_CostType", "VARCHAR", false},
	{"x_ExportTime", "VARCHAR", false},
	{"x_Location", "VARCHAR", false},
	{"PricingCurrency", "VARCHAR", false},
}

// azureComputeScope marks Virtual Machines usage, which reservations and
// savings plans cover. Other services are not marked (see ADR-0014).
const azureComputeScope = `CASE
        WHEN ChargeCategory = 'Usage' AND PricingCategory IN ('Standard', 'Committed')
             AND coalesce(x_SkuMeterCategory, ServiceName) = 'Virtual Machines' THEN 'compute'
        ELSE ''
    END`

var normalizers = map[string]normalizer{
	key(provider.KindAzureFOCUS, provider.SchemaAzureFOCUS10): {
		version: "azure_focus/1.0/1", sqlFile: "azure_focus.sql", columns: withExtra(azureExtra...), provider: "azure", scopeExpr: azureComputeScope},
	key(provider.KindAzureFOCUS, provider.SchemaAzureFOCUS10r2): {
		version: "azure_focus/1.0r2/1", sqlFile: "azure_focus.sql", columns: withExtra(azureExtra...), provider: "azure", scopeExpr: azureComputeScope},
	key(provider.KindAzureFOCUS, provider.SchemaAzureFOCUS12Preview): {
		version: "azure_focus/1.2-preview/1", sqlFile: "azure_focus.sql", columns: withExtra(azureExtra...), provider: "azure", scopeExpr: azureComputeScope},
	key(provider.KindGCPFOCUS, provider.SchemaGCPFOCUS): {
		version: "gcp_focus/v1/1", sqlFile: "gcp_focus.sql", columns: withExtra(gcpExtra...), provider: "gcp", scopeExpr: "''"},
}

// CURNormalizationVersion is the version of cur_focus.sql and cur_mart.sql.
const CURNormalizationVersion = "aws_cur2/cur2/2"

func key(k provider.Kind, schema string) string { return string(k) + "|" + schema }

// Supported reports whether a kind and schema version can be normalised.
func Supported(k provider.Kind, schema string) bool {
	if k == provider.KindAWSCUR2 {
		return schema == provider.SchemaCUR2
	}
	_, ok := normalizers[key(k, schema)]
	return ok
}

// ErrSchema is returned for a schema version without a normalizer. The
// delivery is rejected; the published data of the period stays as it was.
func errSchema(k provider.Kind, schema string) error {
	return provider.Errorf(provider.StatusSchema, "schema_unsupported",
		"no normalizer for %s schema %q; the delivery was not loaded (choose a supported dataset version in the export)", k, schema)
}

// projection builds the SELECT list of a source view from the columns
// present, substituting typed NULLs for absent optional columns. Names are
// matched case-insensitively, as FOCUS column names are case-sensitive in
// the specification but some tools change their case.
func projection(cols []column, present map[string]bool) (string, []string) {
	var missing, out []string
	for _, c := range cols {
		switch {
		case present[strings.ToLower(c.name)]:
			out = append(out, fmt.Sprintf("CAST(%s AS %s) AS %s", quoteIdent(c.name), c.sqlType, quoteIdent(c.name)))
		case c.required:
			missing = append(missing, c.name)
		default:
			out = append(out, fmt.Sprintf("CAST(NULL AS %s) AS %s", c.sqlType, quoteIdent(c.name)))
		}
	}
	return strings.Join(out, ",\n    "), missing
}
