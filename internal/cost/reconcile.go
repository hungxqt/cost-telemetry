package cost

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// DefaultTolerance is the accepted relative difference between a source and
// its reference for a billing period: 0.5%. It covers the rounding of
// provider APIs that return amounts with fewer decimals than the exports,
// and charges that arrive between the export and the API call.
var DefaultTolerance = mustParse("0.005")

// Tolerance is kept for callers that used the single tolerance.
var Tolerance = DefaultTolerance

// ToleranceSetting is the tenant setting that overrides the tolerance:
// {"ratio": "0.005", "amount": "1.00"}. A period passes when either bound
// holds; amount is in the period's currency.
const ToleranceSetting = "reconciliation.tolerance"

func mustParse(s string) money.Decimal {
	d, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// Periods and costs that a reference can be compared on.
const (
	PeriodBilling = "billing_period" // invoice month of the charges
	PeriodCharge  = "charge_period"  // calendar month of the charge date
	CostBilled    = "billed_cost"
	CostEffective = "effective_cost"
)

// Basis says what a reference measures and how independent it is.
type Basis struct {
	Assurance       string // invoice, provider_api, same_origin or internal
	Period          string // PeriodBilling or PeriodCharge
	Cost            string // CostBilled or CostEffective
	ToleranceRatio  money.Decimal
	ToleranceAmount *money.Decimal
}

// Reference returns monthly totals of another view of the same costs:
// period (YYYY-MM) to currency to amount, for periods in [from, to).
type Reference interface {
	Name() string
	Basis() Basis
	MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error)
}

// ReconcileResult is the comparison of one period and currency.
type ReconcileResult struct {
	Period          string
	Currency        string
	Reference       money.Decimal
	Mart            money.Decimal
	Difference      money.Decimal
	Ratio           *money.Decimal
	WithinTolerance bool
}

// Compare compares source and reference totals period by period with the
// default tolerance.
func Compare(mart, ref map[string]map[string]money.Decimal) []ReconcileResult {
	return CompareWithin(mart, ref, DefaultTolerance, nil)
}

// CompareWithin compares source and reference totals period by period. A
// currency present on one side only is compared with zero, so a missing
// currency is a difference, never a silent pass.
func CompareWithin(mart, ref map[string]map[string]money.Decimal, ratioTol money.Decimal, amountTol *money.Decimal) []ReconcileResult {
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
		abs := res.Difference
		if abs.Sign() < 0 {
			abs = abs.Neg()
		}
		if amountTol != nil && abs.Cmp(*amountTol) <= 0 {
			res.WithinTolerance = true
		}
		if r.IsZero() {
			res.WithinTolerance = res.WithinTolerance || m.IsZero()
		} else {
			den := r
			if den.Sign() < 0 {
				den = den.Neg()
			}
			ratio, err := abs.Div(den, 10, money.HalfEven)
			if err == nil {
				res.Ratio = &ratio
				res.WithinTolerance = res.WithinTolerance || ratio.Cmp(ratioTol) <= 0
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

// tolerance returns the basis tolerance, overridden by the tenant setting.
func tolerance(ctx context.Context, q *dbgen.Queries, b Basis) (money.Decimal, *money.Decimal, error) {
	ratio, amount := b.ToleranceRatio, b.ToleranceAmount
	if ratio.IsZero() && amount == nil {
		ratio = DefaultTolerance
	}
	s, err := q.GetTenantSetting(ctx, ToleranceSetting)
	if db.IsNotFound(err) {
		return ratio, amount, nil
	}
	if err != nil {
		return ratio, amount, err
	}
	var v struct {
		Ratio  *string `json:"ratio"`
		Amount *string `json:"amount"`
	}
	if err := json.Unmarshal(s.Value, &v); err != nil {
		return ratio, amount, fmt.Errorf("setting %s: %w", ToleranceSetting, err)
	}
	if v.Ratio != nil {
		if ratio, err = money.Parse(*v.Ratio); err != nil || ratio.Sign() < 0 {
			return ratio, amount, fmt.Errorf("setting %s: invalid ratio %q", ToleranceSetting, *v.Ratio)
		}
	}
	if v.Amount != nil {
		a, err := money.Parse(*v.Amount)
		if err != nil || a.Sign() < 0 {
			return ratio, amount, fmt.Errorf("setting %s: invalid amount %q", ToleranceSetting, *v.Amount)
		}
		amount = &a
	}
	return ratio, amount, nil
}

// sourceTotals returns the totals of the published snapshots of a source,
// on the reference's period and cost basis. Periods loaded before snapshots
// were recorded fall back to the mart rows of the source.
func sourceTotals(ctx context.Context, q *dbgen.Queries, sourceID string, b Basis, from, to time.Time) (map[string]map[string]money.Decimal, error) {
	basis := "billing_period"
	if b.Period == PeriodCharge {
		basis = "charge_month"
	}
	rows, err := q.PublishedSnapshotTotals(ctx, dbgen.PublishedSnapshotTotalsParams{SourceID: sourceID, FromPeriod: from, Basis: basis})
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]money.Decimal{}
	covered := map[string]bool{}
	for _, r := range rows {
		covered[r.BillingPeriod.Format("2006-01")] = true
		if r.Period.Before(from) || !r.Period.Before(to) {
			continue
		}
		p := r.Period.Format("2006-01")
		if out[p] == nil {
			out[p] = map[string]money.Decimal{}
		}
		amount := r.BilledCost
		if b.Cost == CostEffective {
			amount = r.EffectiveCost
		}
		out[p][r.Currency] = out[p][r.Currency].Add(amount)
	}
	legacy, err := q.MartTotalsByPeriod(ctx, dbgen.MartTotalsByPeriodParams{SourceID: sourceID, FromPeriod: from})
	if err != nil {
		return nil, err
	}
	for _, r := range legacy {
		p := r.BillingPeriod.Format("2006-01")
		if covered[p] || !r.BillingPeriod.Before(to) || b.Cost != CostBilled || b.Period != PeriodBilling {
			continue
		}
		if out[p] == nil {
			out[p] = map[string]money.Decimal{}
		}
		out[p][r.Currency] = out[p][r.Currency].Add(r.BilledCost)
	}
	return out, nil
}

// Reconcile compares the published snapshots of a source with ref for
// periods in [from, to) and stores the results with the reference's basis.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, sourceID, runID string,
	ref Reference, from, to time.Time) ([]ReconcileResult, error) {
	refTotals, err := ref.MonthlyTotals(ctx, from, to)
	if err != nil {
		return nil, err
	}
	b := ref.Basis()
	var results []ReconcileResult
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		ours, err := sourceTotals(ctx, q, sourceID, b, from, to)
		if err != nil {
			return err
		}
		ratioTol, amountTol, err := tolerance(ctx, q, b)
		if err != nil {
			return err
		}
		results = CompareWithin(ours, refTotals, ratioTol, amountTol)
		ratio := ratioTol
		for _, res := range results {
			period, _ := time.Parse("2006-01", res.Period)
			if err := q.UpsertReconciliation(ctx, dbgen.UpsertReconciliationParams{
				SourceID: sourceID, BillingPeriod: period, Currency: res.Currency, Reference: ref.Name(),
				ReferenceAmount: res.Reference, MartAmount: res.Mart, Difference: res.Difference,
				DifferenceRatio: res.Ratio, WithinTolerance: res.WithinTolerance, RunID: runID,
				Assurance: b.Assurance, PeriodBasis: b.Period, CostBasis: b.Cost,
				ToleranceRatio: &ratio, ToleranceAmount: amountTol,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return results, err
}

// Reconciliation outcomes of a source and reference.
const (
	ReconPassed           = "passed"
	ReconMismatch         = "mismatch"
	ReconPartial          = "partial"
	ReconNotReconciled    = "not_reconciled"
	ReconUnsupported      = "unsupported"
	ReconPermissionDenied = "permission_denied"
	ReconFailed           = "failed"
)

// Outcome summarises results: passed when every period is within the
// tolerance, mismatch otherwise, not_reconciled when nothing was compared.
func Outcome(results []ReconcileResult) string {
	if len(results) == 0 {
		return ReconNotReconciled
	}
	for _, r := range results {
		if !r.WithinTolerance {
			return ReconMismatch
		}
	}
	return ReconPassed
}

// RecordOutcome stores the latest outcome of a source and reference.
func RecordOutcome(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, sourceID, reference, assurance, status, message, runID string) error {
	if len(message) > 2000 {
		message = message[:2000]
	}
	return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		return q.UpsertReconciliationStatus(ctx, dbgen.UpsertReconciliationStatusParams{
			SourceID: sourceID, Reference: reference, Assurance: assurance, Status: status, Message: message, RunID: &runID,
		})
	})
}

// Reconciled reports whether an outcome with this assurance counts as an
// independent reconciliation. A same-origin cross-check that passes is
// shown as cross-checked, never as reconciled.
func Reconciled(assurance, status string) bool {
	return status == ReconPassed && (assurance == "invoice" || assurance == "provider_api")
}
