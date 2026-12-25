// Package anomaly finds unusual daily cost (F07). Two sources feed one list:
//
//   - tenant rules evaluated on the cost mart after every pipeline run: a day
//     is anomalous when its usage cost exceeds the mean of the baseline days
//     by both a percentage and an amount;
//   - AWS Cost Anomaly Detection of each payer account, read through the
//     customer's read-only role.
//
// A new anomaly emits an anomaly.detected event in the transaction that
// records it, so notification channels receive it within minutes of the run.
// All arithmetic is exact decimal (ADR-0011).
package anomaly

import (
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
)

// Rule is an anomaly rule of a tenant.
type Rule struct {
	ID                 string        `json:"rule_id"`
	Dimension          string        `json:"dimension"` // "" for the whole tenant
	Metric             string        `json:"metric"`
	BaselineDays       int           `json:"baseline_days"`
	MinIncreasePercent money.Decimal `json:"min_increase_percent"`
	MinIncreaseAmount  money.Decimal `json:"min_increase_amount"`
	CriticalAmount     money.Decimal `json:"critical_amount"`
	Enabled            bool          `json:"enabled"`
}

func dec(s string) money.Decimal {
	d, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// DefaultRules apply when a tenant has not configured any. Amounts are in the
// mart's currency.
func DefaultRules() []Rule {
	return []Rule{
		{ID: "total", Dimension: "", Metric: "billed_cost", BaselineDays: 14, MinIncreasePercent: dec("20"),
			MinIncreaseAmount: dec("100"), CriticalAmount: dec("1000"), Enabled: true},
		{ID: "service", Dimension: "service", Metric: "billed_cost", BaselineDays: 14, MinIncreasePercent: dec("30"),
			MinIncreaseAmount: dec("50"), CriticalAmount: dec("1000"), Enabled: true},
		{ID: "account", Dimension: "account", Metric: "billed_cost", BaselineDays: 14, MinIncreasePercent: dec("30"),
			MinIncreaseAmount: dec("50"), CriticalAmount: dec("1000"), Enabled: true},
	}
}

var ruleIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// MaxRules bounds the rules of a tenant, and so the cost of one evaluation.
const MaxRules = 20

// Validate checks a rule.
func (r Rule) Validate() error {
	switch {
	case !ruleIDPattern.MatchString(r.ID):
		return fmt.Errorf("rule_id %q must be lowercase letters, digits and hyphens (at most 40)", r.ID)
	case r.Dimension != "" && !semantic.ValidDimension(r.Dimension):
		return fmt.Errorf("rule %s: unknown dimension %q", r.ID, r.Dimension)
	case r.Metric != "billed_cost" && r.Metric != "effective_cost":
		return fmt.Errorf("rule %s: metric must be billed_cost or effective_cost", r.ID)
	case r.BaselineDays < 7 || r.BaselineDays > 90:
		return fmt.Errorf("rule %s: baseline_days must be in [7, 90]", r.ID)
	case r.MinIncreasePercent.Sign() <= 0 || r.MinIncreasePercent.Cmp(dec("10000")) > 0:
		return fmt.Errorf("rule %s: min_increase_percent must be in (0, 10000]", r.ID)
	case r.MinIncreaseAmount.Sign() < 0 || r.CriticalAmount.Sign() < 0:
		return fmt.Errorf("rule %s: amounts must not be negative", r.ID)
	case !r.MinIncreasePercent.Equal(r.MinIncreasePercent.Round(2, money.HalfEven)):
		return fmt.Errorf("rule %s: min_increase_percent has at most 2 decimals", r.ID)
	}
	return nil
}

// ValidateRules checks a rule set: valid rules with unique IDs.
func ValidateRules(rules []Rule) error {
	if len(rules) > MaxRules {
		return fmt.Errorf("at most %d rules", MaxRules)
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			return err
		}
		if seen[r.ID] {
			return fmt.Errorf("rule_id %s is used twice", r.ID)
		}
		seen[r.ID] = true
	}
	return nil
}

// Point is the cost of one value of a dimension on one day.
type Point struct {
	Date     time.Time
	Value    string
	Currency string
	Amount   money.Decimal
}

// Severities.
const (
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Finding is an anomalous day of one value.
type Finding struct {
	Rule          Rule
	Value         string
	Currency      string
	Date          time.Time
	Expected      money.Decimal
	Actual        money.Decimal
	Impact        money.Decimal
	ImpactPercent *money.Decimal // nil when nothing was expected
	Severity      string
}

type seriesKey struct{ value, currency string }

// Measure is the expected and actual cost of one value on one day.
type Measure struct {
	Value, Currency          string
	Expected, Actual, Impact money.Decimal
}

// measure computes, for every value and currency in points, the cost of day
// and the mean daily cost of the baseline days before it (missing days are 0).
func measure(points []Point, day time.Time, baselineDays int) []Measure {
	start := day.AddDate(0, 0, -baselineDays)
	type acc struct{ base, actual money.Decimal }
	sums := map[seriesKey]*acc{}
	for _, p := range points {
		if p.Date.Before(start) || p.Date.After(day) {
			continue
		}
		k := seriesKey{p.Value, p.Currency}
		a := sums[k]
		if a == nil {
			a = &acc{}
			sums[k] = a
		}
		if p.Date.Equal(day) {
			a.actual = a.actual.Add(p.Amount)
		} else {
			a.base = a.base.Add(p.Amount)
		}
	}
	out := make([]Measure, 0, len(sums))
	n := money.FromInt(int64(baselineDays))
	for k, a := range sums {
		expected, _ := a.base.Div(n, 10, money.HalfEven) // n > 0
		out = append(out, Measure{Value: k.value, Currency: k.currency, Expected: expected, Actual: a.actual,
			Impact: a.actual.Sub(expected)})
	}
	sort.Slice(out, func(i, j int) bool {
		if c := out[i].Impact.Cmp(out[j].Impact); c != 0 {
			return c > 0
		}
		return out[i].Value+out[i].Currency < out[j].Value+out[j].Currency
	})
	return out
}

var hundred = money.FromInt(100)

// Detect evaluates rule on every day of [from, to]. points must cover
// [from - BaselineDays, to]. A day is anomalous when its cost exceeds the
// baseline mean by at least MinIncreaseAmount and by at least
// MinIncreasePercent of the mean (any increase when the mean is zero).
func Detect(rule Rule, points []Point, from, to time.Time) []Finding {
	var out []Finding
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		for _, m := range measure(points, day, rule.BaselineDays) {
			if m.Impact.Sign() <= 0 || m.Impact.Cmp(rule.MinIncreaseAmount) < 0 {
				continue
			}
			f := Finding{Rule: rule, Value: m.Value, Currency: m.Currency, Date: day, Expected: m.Expected,
				Actual: m.Actual, Impact: m.Impact, Severity: SeverityWarning}
			if m.Expected.Sign() > 0 {
				// impact / expected >= percent / 100, without dividing.
				if m.Impact.Mul(hundred).Cmp(m.Expected.Mul(rule.MinIncreasePercent)) < 0 {
					continue
				}
				p, _ := m.Impact.Mul(hundred).Div(m.Expected, 2, money.HalfEven)
				f.ImpactPercent = &p
			}
			if rule.CriticalAmount.Sign() > 0 && m.Impact.Cmp(rule.CriticalAmount) >= 0 {
				f.Severity = SeverityCritical
			}
			out = append(out, f)
		}
	}
	return out
}

// Contributor is a part of an anomaly's increase.
type Contributor struct {
	Dimension string        `json:"dimension"`
	Value     string        `json:"value"`
	Expected  money.Decimal `json:"expected"`
	Actual    money.Decimal `json:"actual"`
	Impact    money.Decimal `json:"impact"`
}

// Contributors returns the values of dimension whose increase on day is the
// largest, at most limit, from points of that dimension within the anomaly.
func Contributors(dimension string, points []Point, day time.Time, baselineDays int, currency string, limit int) []Contributor {
	out := []Contributor{}
	for _, m := range measure(points, day, baselineDays) {
		if m.Currency != currency || m.Impact.Sign() <= 0 {
			continue
		}
		out = append(out, Contributor{Dimension: dimension, Value: m.Value, Expected: m.Expected.Round(2, money.HalfEven),
			Actual: m.Actual.Round(2, money.HalfEven), Impact: m.Impact.Round(2, money.HalfEven)})
		if len(out) == limit {
			break
		}
	}
	return out
}

// contributorDimension is the breakdown shown for an anomaly of dimension.
func contributorDimension(dimension string) string {
	switch dimension {
	case "":
		return "service"
	case "account", "account_name", "billing_account", "region":
		return "service"
	default:
		return "usage_type"
	}
}
