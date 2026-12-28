package cost

import (
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func dec(t *testing.T, s string) money.Decimal {
	t.Helper()
	d, err := money.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCoverageRatio(t *testing.T) {
	cases := []struct{ covered, eligible, want string }{
		{"150", "200", "0.75"},
		{"1", "3", "0.3333"},
		{"2", "3", "0.6667"},
		{"0", "50", "0"},
		{"100.0000000001", "100.0000000001", "1"},
	}
	for _, c := range cases {
		s := ScopeCoverage{Scope: ScopeCompute, CoveredListCost: dec(t, c.covered), EligibleListCost: dec(t, c.eligible)}
		if err := s.computeRatio(); err != nil {
			t.Fatal(err)
		}
		if s.Coverage == nil || !s.Coverage.Equal(dec(t, c.want)) {
			t.Errorf("%s / %s = %v, want %s", c.covered, c.eligible, s.Coverage, c.want)
		}
	}
	none := ScopeCoverage{Scope: ScopeDatabase}
	if err := none.computeRatio(); err != nil || none.Coverage != nil {
		t.Errorf("no eligible usage must leave the ratio empty: %v %v", none.Coverage, err)
	}
}
