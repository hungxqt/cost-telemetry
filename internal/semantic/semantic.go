// Package semantic is the semantic layer v1 (ADR-0002): the metrics and
// dimensions of the cost mart and a compiler from a declarative query to
// parameterized SQL. The API, reports and assistant tools all use it, so a
// metric means the same thing everywhere.
//
// Callers never supply SQL or identifiers. Metric and dimension names are
// looked up in fixed tables; tag keys and filter values travel as parameters.
package semantic

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Metric is a summable measure of the mart.
type Metric struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	column      string
}

// Dimension is a column, or a tag key, to group or filter by.
type Dimension struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	column      string
}

var metrics = []Metric{
	{Name: "billed_cost", Description: "Billed cost (FOCUS BilledCost): what the invoice shows, including credits and tax", column: "billed_cost"},
	{Name: "effective_cost", Description: "Effective cost (FOCUS EffectiveCost): amortized cost after commitment discounts", column: "effective_cost"},
	{Name: "list_cost", Description: "List cost (FOCUS ListCost): public list price of the usage", column: "list_cost"},
}

var dimensions = []Dimension{
	{Name: "provider", Description: "Cloud that billed the cost: aws, azure or gcp", column: "provider"},
	{Name: "account", Description: "Sub account ID: AWS usage account, Azure subscription or GCP project", column: "sub_account_id"},
	{Name: "account_name", Description: "Sub account name", column: "sub_account_name"},
	{Name: "billing_account", Description: "Billing account ID: AWS payer, Azure billing account or profile, GCP billing account", column: "billing_account_id"},
	{Name: "service", Description: "Service name", column: "service_name"},
	{Name: "service_category", Description: "FOCUS service category such as Compute or Storage; empty when unclassified", column: "service_category"},
	{Name: "service_code", Description: "Provider service code", column: "service_code"},
	{Name: "region", Description: "Region code of the provider", column: "region_id"},
	{Name: "resource_group", Description: "Azure resource group; empty for other providers", column: "resource_group"},
	{Name: "charge_category", Description: "FOCUS charge category: Usage, Purchase, Tax, Credit, Adjustment", column: "charge_category"},
	{Name: "charge_class", Description: "FOCUS charge class: Correction for corrections of earlier periods, empty otherwise", column: "charge_class"},
	{Name: "usage_type", Description: "AWS usage type; empty for other providers", column: "usage_type"},
	{Name: "pricing_category", Description: "FOCUS pricing category of usage: Standard (on-demand), Committed (commitment discount), Dynamic (Spot, preemptible), Other", column: "pricing_category"},
	{Name: "commitment_scope", Description: "Usage that commitments can cover: compute or database", column: "commitment_scope"},
	{Name: "source", Description: "Cost data source", column: "source_id"},
}

// TagPrefix starts a tag dimension, for example "tag:user_project".
const TagPrefix = "tag:"

var tagKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.:/=+@-]{1,128}$`)

// Metrics returns the metric catalogue.
func Metrics() []Metric { return append([]Metric(nil), metrics...) }

// Dimensions returns the column dimensions; tag dimensions are open-ended.
func Dimensions() []Dimension { return append([]Dimension(nil), dimensions...) }

func metric(name string) (Metric, bool) {
	for _, m := range metrics {
		if m.Name == name {
			return m, true
		}
	}
	return Metric{}, false
}

// dimExpr returns the SQL expression of a dimension and appends any parameter.
func dimExpr(name string, args *[]any) (string, error) {
	if key, ok := strings.CutPrefix(name, TagPrefix); ok {
		if !tagKeyPattern.MatchString(key) {
			return "", fmt.Errorf("semantic: invalid tag key %q", key)
		}
		*args = append(*args, key)
		return "coalesce(allocation_tags ->> $" + strconv.Itoa(len(*args)) + ", '')", nil
	}
	for _, d := range dimensions {
		if d.Name == name {
			return d.column, nil
		}
	}
	return "", fmt.Errorf("semantic: unknown dimension %q", name)
}

// ValidDimension reports whether name is a known dimension or a tag dimension.
func ValidDimension(name string) bool {
	var args []any
	_, err := dimExpr(name, &args)
	return err == nil
}

// Granularity of the time axis.
type Granularity string

// Granularities.
const (
	Day   Granularity = "day"
	Month Granularity = "month"
	Total Granularity = "total"
)

// Filter keeps rows whose dimension is one of Values.
type Filter struct {
	Dimension string   `json:"dimension"`
	Values    []string `json:"values"`
}

// Query is a declarative cost query over [Start, End).
type Query struct {
	Metric      string      `json:"metric"`
	Start       time.Time   `json:"start"`
	End         time.Time   `json:"end"`
	Granularity Granularity `json:"granularity"`
	GroupBy     []string    `json:"group_by"`
	Filters     []Filter    `json:"filters"`
	// Limit keeps the Limit largest groups per currency; the rest are summed
	// into one "other" series. Default 10, at most 50.
	Limit int `json:"limit"`
}

// Limits of a query, which bound the cost of one request.
const (
	MaxRangeDays    = 800
	MaxGroupBy      = 2
	MaxFilters      = 10
	MaxFilterValues = 200
	MaxLimit        = 50
)

// Compiled is SQL ready to run in a tenant transaction. Its rows are:
// period date, g1 text, g2 text, currency text, amount numeric, other bool.
type Compiled struct {
	SQL  string
	Args []any
}

// Normalize fills defaults and validates q.
func (q *Query) Normalize() error {
	if q.Metric == "" {
		q.Metric = "billed_cost"
	}
	if _, ok := metric(q.Metric); !ok {
		return fmt.Errorf("semantic: unknown metric %q", q.Metric)
	}
	if q.Granularity == "" {
		q.Granularity = Day
	}
	switch q.Granularity {
	case Day, Month, Total:
	default:
		return fmt.Errorf("semantic: unknown granularity %q", q.Granularity)
	}
	if q.Start.IsZero() || q.End.IsZero() || !q.End.After(q.Start) {
		return errors.New("semantic: start must be before end")
	}
	if q.End.Sub(q.Start) > MaxRangeDays*24*time.Hour {
		return fmt.Errorf("semantic: the range is longer than %d days", MaxRangeDays)
	}
	if len(q.GroupBy) > MaxGroupBy {
		return fmt.Errorf("semantic: at most %d group_by dimensions", MaxGroupBy)
	}
	seen := map[string]bool{}
	for _, g := range q.GroupBy {
		if seen[g] {
			return fmt.Errorf("semantic: dimension %q is grouped twice", g)
		}
		seen[g] = true
		if !ValidDimension(g) {
			return fmt.Errorf("semantic: unknown dimension %q", g)
		}
	}
	if len(q.Filters) > MaxFilters {
		return fmt.Errorf("semantic: at most %d filters", MaxFilters)
	}
	for _, f := range q.Filters {
		if !ValidDimension(f.Dimension) {
			return fmt.Errorf("semantic: unknown filter dimension %q", f.Dimension)
		}
		if len(f.Values) == 0 || len(f.Values) > MaxFilterValues {
			return fmt.Errorf("semantic: filter %q needs 1 to %d values", f.Dimension, MaxFilterValues)
		}
		for _, v := range f.Values {
			if len(v) > 512 {
				return fmt.Errorf("semantic: a value of filter %q is too long", f.Dimension)
			}
		}
	}
	if q.Limit == 0 {
		q.Limit = 10
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		return fmt.Errorf("semantic: limit must be in [1, %d]", MaxLimit)
	}
	return nil
}

// Compile validates q and returns its SQL. Row level security restricts the
// rows to the transaction's tenant.
func (q Query) Compile() (Compiled, error) {
	if err := q.Normalize(); err != nil {
		return Compiled{}, err
	}
	m, _ := metric(q.Metric)
	args := []any{dateOnly(q.Start), dateOnly(q.End)}

	var period string
	switch q.Granularity {
	case Day:
		period = "usage_date"
	case Month:
		period = "date_trunc('month', usage_date)::date"
	default:
		period = "$1::date"
	}
	groups := [2]string{"''", "''"}
	for i, g := range q.GroupBy {
		expr, err := dimExpr(g, &args)
		if err != nil {
			return Compiled{}, err
		}
		groups[i] = expr
	}
	where := []string{"usage_date >= $1::date", "usage_date < $2::date"}
	for _, f := range q.Filters {
		expr, err := dimExpr(f.Dimension, &args)
		if err != nil {
			return Compiled{}, err
		}
		args = append(args, f.Values)
		where = append(where, expr+" = ANY($"+strconv.Itoa(len(args))+"::text[])")
	}
	args = append(args, q.Limit)
	limit := "$" + strconv.Itoa(len(args)) + "::int"

	sql := `WITH base AS (
    SELECT ` + period + ` AS period, ` + groups[0] + ` AS g1, ` + groups[1] + ` AS g2, currency,
           sum(` + m.column + `) AS amount
    FROM ct.mart_cost_daily
    WHERE ` + strings.Join(where, "\n      AND ") + `
    GROUP BY 1, 2, 3, 4
), ranked AS (
    SELECT g1, g2, currency,
           row_number() OVER (PARTITION BY currency ORDER BY sum(amount) DESC, g1, g2) AS rn
    FROM base
    GROUP BY g1, g2, currency
)
SELECT b.period,
       CASE WHEN r.rn <= ` + limit + ` THEN b.g1 ELSE '' END AS g1,
       CASE WHEN r.rn <= ` + limit + ` THEN b.g2 ELSE '' END AS g2,
       b.currency,
       sum(b.amount) AS amount,
       r.rn > ` + limit + ` AS other
FROM base b
JOIN ranked r ON r.g1 = b.g1 AND r.g2 = b.g2 AND r.currency = b.currency
GROUP BY 1, 2, 3, 4, 6
ORDER BY 4, 6, 2, 3, 1`
	return Compiled{SQL: sql, Args: args}, nil
}

// DimensionValuesSQL returns SQL listing distinct values of a dimension in
// [start, end), most costly first.
func DimensionValuesSQL(dimension string, start, end time.Time, limit int) (Compiled, error) {
	if limit < 1 || limit > 1000 {
		return Compiled{}, errors.New("semantic: limit must be in [1, 1000]")
	}
	if !end.After(start) || end.Sub(start) > MaxRangeDays*24*time.Hour {
		return Compiled{}, errors.New("semantic: invalid range")
	}
	args := []any{dateOnly(start), dateOnly(end)}
	expr, err := dimExpr(dimension, &args)
	if err != nil {
		return Compiled{}, err
	}
	args = append(args, limit)
	return Compiled{
		SQL: `SELECT ` + expr + ` AS value, sum(billed_cost) AS amount
FROM ct.mart_cost_daily
WHERE usage_date >= $1::date AND usage_date < $2::date
GROUP BY 1
ORDER BY 2 DESC, 1
LIMIT $` + strconv.Itoa(len(args)) + `::int`,
		Args: args,
	}, nil
}

func dateOnly(t time.Time) string { return t.UTC().Format("2006-01-02") }

// SeriesSQL returns SQL with the amount of metric per period and per value of
// dimension in [start, end), without ranking, for analyses that need every
// group (anomaly detection, budget tracking). dimension "" is the whole
// tenant, with value ”. Granularity Total is not supported. Rows are:
// period date, value text, currency text, amount numeric.
func SeriesSQL(metricName, dimension string, g Granularity, start, end time.Time, filters []Filter) (Compiled, error) {
	m, ok := metric(metricName)
	if !ok {
		return Compiled{}, fmt.Errorf("semantic: unknown metric %q", metricName)
	}
	if !end.After(start) || end.Sub(start) > MaxRangeDays*24*time.Hour {
		return Compiled{}, errors.New("semantic: invalid range")
	}
	if len(filters) > MaxFilters {
		return Compiled{}, fmt.Errorf("semantic: at most %d filters", MaxFilters)
	}
	args := []any{dateOnly(start), dateOnly(end)}
	var period string
	switch g {
	case Day:
		period = "usage_date"
	case Month:
		period = "date_trunc('month', usage_date)::date"
	default:
		return Compiled{}, fmt.Errorf("semantic: granularity %q is not supported here", g)
	}
	value := "''"
	if dimension != "" {
		expr, err := dimExpr(dimension, &args)
		if err != nil {
			return Compiled{}, err
		}
		value = expr
	}
	where := []string{"usage_date >= $1::date", "usage_date < $2::date"}
	for _, f := range filters {
		if len(f.Values) == 0 || len(f.Values) > 10000 {
			return Compiled{}, fmt.Errorf("semantic: filter %q needs 1 to 10000 values", f.Dimension)
		}
		expr, err := dimExpr(f.Dimension, &args)
		if err != nil {
			return Compiled{}, err
		}
		args = append(args, f.Values)
		where = append(where, expr+" = ANY($"+strconv.Itoa(len(args))+"::text[])")
	}
	return Compiled{
		SQL: `SELECT ` + period + ` AS period, ` + value + ` AS value, currency, sum(` + m.column + `) AS amount
FROM ct.mart_cost_daily
WHERE ` + strings.Join(where, "\n  AND ") + `
GROUP BY 1, 2, 3
ORDER BY 1, 2, 3`,
		Args: args,
	}, nil
}

// SortedDimensionNames returns the names of the column dimensions, sorted.
func SortedDimensionNames() []string {
	out := make([]string, 0, len(dimensions))
	for _, d := range dimensions {
		out = append(out, d.Name)
	}
	sort.Strings(out)
	return out
}
