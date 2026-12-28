//go:build cgo

package transform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// BuildPeriod normalises one billing period of a delivery of any supported
// kind and schema version, and runs the data quality checks. It returns the
// checks together with an error when a check fails, so that the caller can
// record why the delivery was rejected.
func (e *Engine) BuildPeriod(ctx context.Context, in Input) (Result, error) {
	if in.Kind == provider.KindAWSCUR2 {
		if in.SchemaVersion != provider.SchemaCUR2 {
			return Result{}, errSchema(in.Kind, in.SchemaVersion)
		}
		if in.Format != provider.FormatParquet {
			return Result{}, provider.Errorf(provider.StatusSchema, "format_unsupported", "CUR 2.0 exports must be Parquet, not %s", in.Format)
		}
		r, err := e.BuildCURPeriod(ctx, CURInput{Files: in.Files, BillingPeriod: in.BillingPeriod, TagKeys: in.TagKeys, OutDir: in.OutDir})
		if err != nil {
			return Result{Checks: []Check{{Name: "billing_period", Status: CheckFail, Detail: err.Error()}}}, err
		}
		return Result{FocusPath: r.FocusPath, FocusRows: r.FocusRows, MartPath: r.MartPath, MartRows: r.MartRows,
			RowsRead: r.FocusRows, NormalizationVersion: CURNormalizationVersion,
			Checks: []Check{{Name: "billing_period", Status: CheckPass, Detail: "every line item is in the billing period"}}}, nil
	}
	norm, ok := normalizers[key(in.Kind, in.SchemaVersion)]
	if !ok {
		return Result{}, errSchema(in.Kind, in.SchemaVersion)
	}
	if err := in.validate(); err != nil {
		return Result{}, err
	}
	files := make([]string, 0, len(in.Files))
	for _, f := range in.Files {
		p, err := e.inWorkDir(f)
		if err != nil {
			return Result{}, err
		}
		files = append(files, quoteLiteral(p))
	}
	outDir, err := e.inWorkDir(in.OutDir)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return Result{}, err
	}
	list := "[" + strings.Join(files, ", ") + "]"
	var source string
	switch in.Format {
	case provider.FormatParquet:
		source = "read_parquet(" + list + ", union_by_name = true)"
	case provider.FormatCSV, provider.FormatCSVGzip:
		// Every CSV value is read as text: costs keep their exact digits.
		compression := "'none'"
		if in.Format == provider.FormatCSVGzip {
			compression = "'gzip'"
		}
		source = "read_csv(" + list + ", header = true, all_varchar = true, union_by_name = true, delim = ',', quote = '\"', " +
			"compression = " + compression + ")"
	}
	present, err := e.columns(ctx, source)
	if err != nil {
		return Result{}, provider.Wrap(provider.StatusSchema, "unreadable", err, "transform: read the export files")
	}
	proj, missing := projection(norm.columns, present)
	if len(missing) > 0 {
		return Result{Checks: []Check{{Name: "required_columns", Status: CheckFail, Detail: "missing: " + strings.Join(missing, ", ")}}},
			provider.Errorf(provider.StatusSchema, "missing_columns", "the export lacks required FOCUS columns: %s", strings.Join(missing, ", "))
	}
	// proj holds identifiers from the fixed column table; source holds file
	// paths quoted with quoteLiteral after the work directory check.
	if _, err := e.db.ExecContext(ctx, "CREATE OR REPLACE TEMP VIEW focus_src AS SELECT\n    "+proj+"\nFROM "+source); err != nil { //nolint:gosec // see above
		return Result{}, fmt.Errorf("transform: create source view: %w", err)
	}
	defer func() { _, _ = e.db.ExecContext(context.WithoutCancel(ctx), "DROP VIEW IF EXISTS focus_src") }()

	res := Result{NormalizationVersion: norm.version, Checks: []Check{{Name: "required_columns", Status: CheckPass, Detail: "present"}}}
	checks, rows, err := e.focusChecks(ctx, in)
	res.Checks = append(res.Checks, checks...)
	res.RowsRead = rows
	if err != nil {
		return res, err
	}
	if failed := res.Failed(); len(failed) > 0 {
		names := make([]string, 0, len(failed))
		for _, c := range failed {
			names = append(names, c.Name+": "+c.Detail)
		}
		return res, provider.Errorf(provider.StatusFailed, "data_quality", "the delivery failed data quality checks: %s", strings.Join(names, "; "))
	}

	res.FocusPath = filepath.Join(in.OutDir, "focus_cost.parquet")
	res.MartPath = filepath.Join(in.OutDir, "mart_cost_daily.parquet")
	focusSQL, err := render(norm.sqlFile, map[string]string{
		"gcp_service_category": categoryCase("ServiceName", gcpServiceCategory),
	})
	if err != nil {
		return res, err
	}
	if res.FocusRows, err = e.copyTo(ctx, focusSQL, outDir+"/focus_cost.parquet", "ROW_GROUP_SIZE 122880"); err != nil {
		return res, fmt.Errorf("transform: write focus_cost: %w", err)
	}
	martSQL, err := render("focus_mart.sql", map[string]string{
		"focus":            quoteLiteral(outDir + "/focus_cost.parquet"),
		"tags_json":        tagsJSON(in.TagKeys),
		"commitment_scope": norm.scopeExpr,
		"provider":         quoteLiteral(norm.provider),
	})
	if err != nil {
		return res, err
	}
	if res.MartRows, err = e.copyTo(ctx, martSQL, outDir+"/mart_cost_daily.parquet", ""); err != nil {
		return res, fmt.Errorf("transform: write mart_cost_daily: %w", err)
	}
	return res, nil
}

// focusChecks runs the data quality checks on focus_src. A check fails when
// counting the charges would be wrong: a missing or malformed cost, a
// currency that is not ISO 4217, or a row of another billing period.
func (e *Engine) focusChecks(ctx context.Context, in Input) ([]Check, int64, error) {
	period := quoteLiteral(in.BillingPeriod.UTC().Format("2006-01-02"))
	numeric := func(col string) string {
		return fmt.Sprintf("count(*) FILTER (WHERE nullif(%s, '') IS NOT NULL AND TRY_CAST(%s AS DECIMAL(38,10)) IS NULL)", col, col)
	}
	q := `SELECT
    count(*),
    count(*) FILTER (WHERE ct_try_ts(BillingPeriodStart) IS NULL
                        OR CAST(date_trunc('month', ct_try_ts(BillingPeriodStart)) AS DATE) <> DATE ` + period + `),
    count(*) FILTER (WHERE ct_try_ts(ChargePeriodStart) IS NULL OR ct_try_ts(ChargePeriodEnd) IS NULL),
    count(*) FILTER (WHERE nullif(BilledCost, '') IS NULL OR nullif(EffectiveCost, '') IS NULL),
    ` + numeric("BilledCost") + ` + ` + numeric("EffectiveCost") + ` + ` + numeric("ListCost") + `,
    count(*) FILTER (WHERE nullif(ListCost, '') IS NULL AND ChargeCategory = 'Usage'),
    count(*) FILTER (WHERE nullif(ListCost, '') IS NULL AND coalesce(ChargeCategory, '') <> 'Usage'),
    count(*) FILTER (WHERE BillingCurrency IS NULL OR NOT regexp_full_match(BillingCurrency, '[A-Z]{3}')),
    count(*) FILTER (WHERE coalesce(ChargeCategory, '') NOT IN ('Usage', 'Purchase', 'Tax', 'Credit', 'Adjustment')),
    count(*) FILTER (WHERE nullif(SubAccountId, '') IS NULL OR nullif(BillingAccountId, '') IS NULL),
    count(*) FILTER (WHERE ChargeClass = 'Correction'),
    count(*) FILTER (WHERE TRY_CAST(BilledCost AS DECIMAL(38,10)) < 0)
FROM focus_src`
	var rows, outside, noCharge, nullCost, badNumber, nullListUsage, nullListOther, badCurrency, unknownCategory, noAccount, corrections, negative int64
	if err := e.db.QueryRowContext(ctx, q).Scan(&rows, &outside, &noCharge, &nullCost, &badNumber, &nullListUsage, &nullListOther,
		&badCurrency, &unknownCategory, &noAccount, &corrections, &negative); err != nil {
		return nil, 0, provider.Wrap(provider.StatusSchema, "unreadable", err, "transform: check the delivery")
	}
	count := func(name string, n int64, failWhen bool, ok, bad string) Check {
		if n == 0 {
			return Check{Name: name, Status: CheckPass, Detail: ok}
		}
		status := CheckWarn
		if failWhen {
			status = CheckFail
		}
		return Check{Name: name, Status: status, Detail: fmt.Sprintf("%d rows %s", n, bad)}
	}
	checks := []Check{
		{Name: "row_count", Status: CheckPass, Detail: fmt.Sprintf("%d rows", rows)},
		count("billing_period", outside, true, "every row is in the billing period", "are outside the billing period "+in.BillingPeriod.Format("2006-01")),
		count("charge_period", noCharge, true, "every row has a charge period", "have no valid ChargePeriodStart"),
		count("cost_present", nullCost, true, "BilledCost and EffectiveCost are present", "have no BilledCost or EffectiveCost"),
		count("cost_numeric", badNumber, true, "costs are decimal numbers", "have a cost that is not a decimal number"),
		count("list_cost_usage", nullListUsage, true, "usage rows have a ListCost", "of usage have no ListCost"),
		count("list_cost_other", nullListOther, false, "every row has a ListCost", "that are not usage have no ListCost (counted as zero list cost)"),
		count("currency", badCurrency, true, "currencies are ISO 4217 codes", "have no ISO 4217 BillingCurrency"),
		count("charge_category", unknownCategory, false, "charge categories are FOCUS values", "have a ChargeCategory outside FOCUS 1.0"),
		count("account_ids", noAccount, true, "every row has billing and sub account IDs", "have no BillingAccountId or SubAccountId"),
		{Name: "corrections", Status: CheckPass, Detail: fmt.Sprintf("%d rows correct earlier billing periods", corrections)},
		{Name: "negative_costs", Status: CheckPass, Detail: fmt.Sprintf("%d rows have a negative billed cost (credits, refunds)", negative)},
	}
	if rows == 0 {
		checks[0] = Check{Name: "row_count", Status: CheckFail, Detail: "the delivery has no rows"}
	}
	return checks, rows, nil
}
