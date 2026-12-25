package cost

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Tolerance is the accepted difference between the mart and the reference
// for a billing period: 0.5% (phase 1 exit criterion).
var Tolerance = money.Decimal{}.Add(mustParse("0.005"))

func mustParse(s string) money.Decimal {
	d, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// Reference returns independent monthly totals: period (YYYY-MM) to currency
// to amount, for billing periods in [from, to).
type Reference interface {
	Name() string
	MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error)
}

// CostExplorerAPI is the subset of the Cost Explorer client that is used.
type CostExplorerAPI interface {
	GetCostAndUsage(ctx context.Context, in *ce.GetCostAndUsageInput, opts ...func(*ce.Options)) (*ce.GetCostAndUsageOutput, error)
}

// CostExplorer compares with UnblendedCost, which matches the billed cost of
// CUR 2.0 including credits, refunds and tax. Each call is one paid request
// (about USD 0.01) whatever the number of months.
type CostExplorer struct {
	Client CostExplorerAPI
}

// Name implements Reference.
func (CostExplorer) Name() string { return "cost_explorer" }

// MonthlyTotals implements Reference.
func (c CostExplorer) MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error) {
	out := map[string]map[string]money.Decimal{}
	in := &ce.GetCostAndUsageInput{
		TimePeriod:  &cetypes.DateInterval{Start: aws.String(from.Format("2006-01-02")), End: aws.String(to.Format("2006-01-02"))},
		Granularity: cetypes.GranularityMonthly,
		Metrics:     []string{"UnblendedCost"},
	}
	for {
		resp, err := c.Client.GetCostAndUsage(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("cost explorer: %w", err)
		}
		for _, r := range resp.ResultsByTime {
			if r.TimePeriod == nil || r.TimePeriod.Start == nil {
				continue
			}
			start, err := time.Parse("2006-01-02", *r.TimePeriod.Start)
			if err != nil {
				return nil, fmt.Errorf("cost explorer: period %q: %w", *r.TimePeriod.Start, err)
			}
			m, ok := r.Total["UnblendedCost"]
			if !ok || m.Amount == nil {
				continue
			}
			amount, err := money.Parse(*m.Amount) // amounts are decimal strings, never floats
			if err != nil {
				return nil, fmt.Errorf("cost explorer: amount: %w", err)
			}
			period := start.Format("2006-01")
			if out[period] == nil {
				out[period] = map[string]money.Decimal{}
			}
			unit := aws.ToString(m.Unit)
			out[period][unit] = out[period][unit].Add(amount)
		}
		if resp.NextPageToken == nil {
			return out, nil
		}
		in.NextPageToken = resp.NextPageToken
	}
}

// ReconcileResult is the comparison of one billing period and currency.
type ReconcileResult struct {
	Period          string
	Currency        string
	Reference       money.Decimal
	Mart            money.Decimal
	Difference      money.Decimal
	Ratio           *money.Decimal
	WithinTolerance bool
}

// Compare compares mart and reference totals period by period.
func Compare(mart, ref map[string]map[string]money.Decimal) []ReconcileResult {
	keys := map[[2]string]bool{}
	for p, byCur := range mart {
		for c := range byCur {
			keys[[2]string{p, c}] = true
		}
	}
	for p, byCur := range ref {
		for c := range byCur {
			keys[[2]string{p, c}] = true
		}
	}
	var out []ReconcileResult
	for k := range keys {
		m, r := mart[k[0]][k[1]], ref[k[0]][k[1]]
		res := ReconcileResult{Period: k[0], Currency: k[1], Reference: r, Mart: m, Difference: m.Sub(r)}
		if r.IsZero() {
			res.WithinTolerance = m.IsZero()
		} else {
			abs := res.Difference
			if abs.Sign() < 0 {
				abs = abs.Neg()
			}
			den := r
			if den.Sign() < 0 {
				den = den.Neg()
			}
			ratio, err := abs.Div(den, 10, money.HalfEven)
			if err == nil {
				res.Ratio = &ratio
				res.WithinTolerance = ratio.Cmp(Tolerance) <= 0
			}
		}
		out = append(out, res)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Period != out[j].Period {
			return out[i].Period < out[j].Period
		}
		return out[i].Currency < out[j].Currency
	})
	return out
}

// Reconcile compares the mart of a source with ref for billing periods in
// [from, to) and stores the results.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, sourceID, runID string,
	ref Reference, from, to time.Time) ([]ReconcileResult, error) {
	refTotals, err := ref.MonthlyTotals(ctx, from, to)
	if err != nil {
		return nil, err
	}
	var results []ReconcileResult
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.MartTotalsByPeriod(ctx, dbgen.MartTotalsByPeriodParams{SourceID: sourceID, FromPeriod: from})
		if err != nil {
			return err
		}
		mart := map[string]map[string]money.Decimal{}
		for _, r := range rows {
			if !r.BillingPeriod.Before(to) {
				continue
			}
			p := r.BillingPeriod.Format("2006-01")
			if mart[p] == nil {
				mart[p] = map[string]money.Decimal{}
			}
			mart[p][r.Currency] = r.BilledCost
		}
		results = Compare(mart, refTotals)
		for _, res := range results {
			period, _ := time.Parse("2006-01", res.Period)
			if err := q.UpsertReconciliation(ctx, dbgen.UpsertReconciliationParams{
				SourceID: sourceID, BillingPeriod: period, Currency: res.Currency, Reference: ref.Name(),
				ReferenceAmount: res.Reference, MartAmount: res.Mart, Difference: res.Difference,
				DifferenceRatio: res.Ratio, WithinTolerance: res.WithinTolerance, RunID: runID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return results, err
}
