package chargeback

import (
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func d(s string) money.Decimal { return mustParse(s) }

var period = time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)

func TestBuildLinesAllocatesAndOrders(t *testing.T) {
	usage := []Usage{
		{DimValue: "222222222222", SubAccountID: "222222222222", ServiceCode: "AmazonEC2", Currency: "USD", Billed: d("10"), Effective: d("9")},
		{DimValue: "111111111111", SubAccountID: "111111111111", ServiceCode: "AmazonS3", Currency: "USD", Billed: d("5"), Effective: d("5")},
		{DimValue: "FIN", SubAccountID: "333333333333", ServiceCode: "AmazonRDS", Currency: "USD", Billed: d("7"), Effective: d("6.5")},
		{DimValue: "999999999999", SubAccountID: "999999999999", ServiceCode: "AmazonEC2", Currency: "USD", Billed: d("1"), Effective: d("1")},
	}
	mapping := map[string]string{"222222222222": "ENG", "111111111111": "ENG"}
	centers := map[string]CenterInfo{"ENG": {Name: "Engineering"}, "FIN": {Name: "Finance"}}
	lines := BuildLines(usage, mapping, centers, []AdjustmentInput{{ID: "a1", CostCenterID: "FIN", Currency: "USD", Reason: "credit", Amount: d("-2")}})
	if len(lines) != 5 {
		t.Fatalf("lines = %+v", lines)
	}
	// Unallocated ("") sorts first, then ENG and FIN; the adjustment is last.
	if lines[0].CostCenterID != Unallocated || lines[1].CostCenterID != "ENG" || lines[1].SubAccountID != "111111111111" ||
		lines[3].CostCenterID != "FIN" || lines[4].Kind != "adjustment" || lines[4].No != 5 {
		t.Errorf("order = %+v", lines)
	}
	tot := Totals(lines)
	if len(tot) != 1 || tot[0].Usage.String() != "21.5" || tot[0].Adjustments.String() != "-2" || tot[0].Total.String() != "19.5" ||
		tot[0].Unallocated.String() != "1" || tot[0].Billed.String() != "23" {
		t.Errorf("totals = %+v", tot)
	}
	ct := CenterTotals(lines, centers)
	if len(ct) != 3 || ct[2].CostCenterID != "FIN" || ct[2].Total.String() != "4.5" || ct[1].Name != "Engineering" {
		t.Errorf("center totals = %+v", ct)
	}
}

func TestContentHashIsCanonical(t *testing.T) {
	a := []Line{{No: 1, Kind: "usage", CostCenterID: "ENG", Currency: "USD", BilledCost: d("1.50"), Amount: d("1.5000000000")}}
	b := []Line{{No: 1, Kind: "usage", CostCenterID: "ENG", Currency: "USD", BilledCost: d("1.5"), Amount: d("1.5")}}
	if ContentHash(period, "sub_account_id", a) != ContentHash(period, "sub_account_id", b) {
		t.Error("equal amounts with different scales must hash the same")
	}
	b[0].Amount = d("1.5000000001")
	if ContentHash(period, "sub_account_id", a) == ContentHash(period, "sub_account_id", b) {
		t.Error("a changed amount must change the hash")
	}
	if ContentHash(period, "tag:team", a) == ContentHash(period, "sub_account_id", a) {
		t.Error("the dimension is part of the hash")
	}
}

func TestRoundEntriesAddUpToRoundedTotal(t *testing.T) {
	// Three thirds of 100.00: 33.33 each would add up to 99.99.
	exact := map[[2]string]money.Decimal{
		{"A", "USD"}: d("33.333333"), {"B", "USD"}: d("33.333333"), {"C", "USD"}: d("33.333334"),
		{"Z", "USD"}: d("0"), {"A", "EUR"}: d("-0.005"),
	}
	out := RoundEntries(exact)
	var usd money.Decimal
	for _, e := range out {
		if e.Currency == "USD" {
			usd = usd.Add(e.Amount)
		}
		if e.CostCenterID == "Z" {
			t.Error("zero entries are dropped")
		}
	}
	if usd.StringFixed(2, money.HalfEven) != "100.00" || len(out) != 4 {
		t.Errorf("entries = %+v, USD sum %s", out, usd)
	}
}

func TestJournalCSVAndDelta(t *testing.T) {
	centers := map[string]CenterInfo{"ENG": {Name: "=cmd", GLAccount: "6100"}}
	v1 := []Line{{No: 1, Kind: "usage", CostCenterID: "ENG", Currency: "USD", Amount: d("100.004")},
		{No: 2, Kind: "usage", CostCenterID: "", Currency: "USD", Amount: d("5")}}
	v2 := append(append([]Line(nil), v1...), Line{No: 3, Kind: "adjustment", CostCenterID: "ENG", Currency: "USD", Amount: d("-10")})
	full := string(JournalCSV(period, 1, v1, centers, 0, nil))
	if !strings.Contains(full, "2027-03,1,,ENG,'=cmd,6100,USD,100.00,Chargeback 2027-03 v1") ||
		!strings.Contains(full, "UNALLOCATED,,,USD,5.00") {
		t.Errorf("journal:\n%s", full)
	}
	if again := string(JournalCSV(period, 1, v1, centers, 0, nil)); again != full {
		t.Error("the journal of a version must be the same every time")
	}
	delta := string(JournalCSV(period, 2, v2, centers, 1, v1))
	if !strings.Contains(delta, "2027-03,2,1,ENG,'=cmd,6100,USD,-10.00,Restatement 2027-03 v2 vs v1") || strings.Contains(delta, "UNALLOCATED") {
		t.Errorf("delta journal:\n%s", delta)
	}
}

func TestWithinTolerance(t *testing.T) {
	if !within(d("4.99"), d("1000")) || within(d("-5.01"), d("1000")) || !within(d("0"), d("0")) || within(d("1"), d("0")) {
		t.Error("tolerance is 0.5% of the reference")
	}
	if !ValidDimension("tag:cost-center") || !ValidDimension("sub_account_id") || ValidDimension("tag:") || ValidDimension("service_code") {
		t.Error("dimension validation")
	}
}
