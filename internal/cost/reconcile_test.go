package cost

import (
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func d(s string) money.Decimal { return mustParse(s) }

func TestCompare(t *testing.T) {
	mart := map[string]map[string]money.Decimal{
		"2026-10": {"USD": d("1000.00")},
		"2026-11": {"USD": d("1006.00")},
		"2026-12": {"USD": d("5")},
	}
	ref := map[string]map[string]money.Decimal{
		"2026-10": {"USD": d("1004.99")}, // 0.4966% -> within
		"2026-11": {"USD": d("1000.00")}, // 0.6%    -> outside
		"2026-09": {"USD": d("0")},       // zero on both sides -> within
	}
	got := Compare(mart, ref)
	if len(got) != 4 {
		t.Fatalf("got %d results: %+v", len(got), got)
	}
	want := map[string]bool{"2026-09": true, "2026-10": true, "2026-11": false, "2026-12": false}
	for _, r := range got {
		if r.WithinTolerance != want[r.Period] {
			t.Errorf("%s: within = %v (ratio %v), want %v", r.Period, r.WithinTolerance, r.Ratio, want[r.Period])
		}
	}
	if got[2].Ratio == nil || got[2].Ratio.String() != "0.006" {
		t.Errorf("November ratio = %v, want 0.006", got[2].Ratio)
	}
}

func TestCompareWithinAmountTolerance(t *testing.T) {
	amount := d("1.00")
	got := CompareWithin(
		map[string]map[string]money.Decimal{"2026-10": {"EUR": d("100.90")}, "2026-11": {"EUR": d("10")}},
		map[string]map[string]money.Decimal{"2026-10": {"EUR": d("100.00")}, "2026-11": {"USD": d("10")}},
		d("0.001"), &amount)
	want := map[string]bool{"2026-10|EUR": true, "2026-11|EUR": false, "2026-11|USD": false}
	if len(got) != 3 {
		t.Fatalf("got %d results: %+v", len(got), got)
	}
	for _, r := range got {
		if r.WithinTolerance != want[r.Period+"|"+r.Currency] {
			t.Errorf("%s %s: within = %v", r.Period, r.Currency, r.WithinTolerance)
		}
	}
}

func TestOutcomeAndAssurance(t *testing.T) {
	if Outcome(nil) != ReconNotReconciled {
		t.Error("no compared period must not be a pass")
	}
	if Outcome([]ReconcileResult{{WithinTolerance: true}, {WithinTolerance: false}}) != ReconMismatch {
		t.Error("one period outside the tolerance is a mismatch")
	}
	if Reconciled("same_origin", ReconPassed) || Reconciled("internal", ReconPassed) {
		t.Error("a same-origin or internal check is never an independent reconciliation")
	}
	if !Reconciled("provider_api", ReconPassed) || Reconciled("provider_api", ReconMismatch) {
		t.Error("provider API outcome is wrong")
	}
}
