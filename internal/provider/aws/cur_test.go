package aws

import (
	"context"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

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
			TimePeriod: &cetypes.DateInterval{Start: awssdk.String(start)},
			Total:      map[string]cetypes.MetricValue{"UnblendedCost": {Amount: awssdk.String(amount), Unit: awssdk.String("USD")}},
		}
	}
	f := &fakeCE{pages: []*ce.GetCostAndUsageOutput{
		{ResultsByTime: []cetypes.ResultByTime{result("2026-10-01", "1234.5678901234")}, NextPageToken: awssdk.String("p2")},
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

func TestCostExplorerBasis(t *testing.T) {
	b := CostExplorer{}.Basis()
	if b.Assurance != provider.AssuranceProviderAPI || b.Period != cost.PeriodBilling || b.Cost != cost.CostBilled {
		t.Errorf("basis = %+v", b)
	}
}
