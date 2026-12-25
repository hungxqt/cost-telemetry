package cost

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"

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

type fakeCE struct{ pages []*ce.GetCostAndUsageOutput }

func (f *fakeCE) GetCostAndUsage(_ context.Context, in *ce.GetCostAndUsageInput, _ ...func(*ce.Options)) (*ce.GetCostAndUsageOutput, error) {
	if in.Granularity != cetypes.GranularityMonthly || in.Metrics[0] != "UnblendedCost" {
		panic("unexpected request")
	}
	p := f.pages[0]
	f.pages = f.pages[1:]
	return p, nil
}

func TestCostExplorerParsesDecimalStrings(t *testing.T) {
	result := func(start, amount string) cetypes.ResultByTime {
		return cetypes.ResultByTime{
			TimePeriod: &cetypes.DateInterval{Start: aws.String(start)},
			Total:      map[string]cetypes.MetricValue{"UnblendedCost": {Amount: aws.String(amount), Unit: aws.String("USD")}},
		}
	}
	f := &fakeCE{pages: []*ce.GetCostAndUsageOutput{
		{ResultsByTime: []cetypes.ResultByTime{result("2026-10-01", "1234.5678901234")}, NextPageToken: aws.String("p2")},
		{ResultsByTime: []cetypes.ResultByTime{result("2026-11-01", "0.1")}},
	}}
	got, err := CostExplorer{Client: f}.MonthlyTotals(context.Background(),
		time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got["2026-10"]["USD"].String() != "1234.5678901234" || got["2026-11"]["USD"].String() != "0.1" {
		t.Errorf("totals = %v", got)
	}
}
