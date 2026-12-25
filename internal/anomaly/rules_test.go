package anomaly

import (
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// flat returns n days of amount for value, ending the day before end.
func flat(value, amount string, end time.Time, n int) []Point {
	var out []Point
	for i := n; i >= 1; i-- {
		out = append(out, Point{Date: end.AddDate(0, 0, -i), Value: value, Currency: "USD", Amount: dec(amount)})
	}
	return out
}

func TestDetectThresholds(t *testing.T) {
	d := day("2027-03-15")
	rule := Rule{ID: "service", Dimension: "service", Metric: "billed_cost", BaselineDays: 14,
		MinIncreasePercent: dec("30"), MinIncreaseAmount: dec("50"), CriticalAmount: dec("1000"), Enabled: true}
	points := append(flat("EC2", "100", d, 14), flat("S3", "1000", d, 14)...)
	points = append(points, flat("Lambda", "0.10", d, 14)...)
	points = append(points,
		Point{Date: d, Value: "EC2", Currency: "USD", Amount: dec("130")},      // +30 %, +30: below the amount
		Point{Date: d, Value: "S3", Currency: "USD", Amount: dec("1299.99")},   // +29.999 %: below the percentage
		Point{Date: d, Value: "Lambda", Currency: "USD", Amount: dec("80")},    // +79.9: warning
		Point{Date: d, Value: "Bedrock", Currency: "USD", Amount: dec("2000")}, // new spend: critical
	)
	got := Detect(rule, points, d, d)
	if len(got) != 2 {
		t.Fatalf("findings = %+v", got)
	}
	if got[0].Value != "Bedrock" || got[0].Severity != SeverityCritical || got[0].ImpactPercent != nil || !got[0].Expected.IsZero() {
		t.Errorf("new spend = %+v", got[0])
	}
	lambda := got[1]
	if lambda.Value != "Lambda" || lambda.Severity != SeverityWarning || !lambda.Impact.Equal(dec("79.9")) {
		t.Errorf("lambda = %+v", lambda)
	}
	if lambda.ImpactPercent == nil || !lambda.ImpactPercent.Equal(dec("79900")) {
		t.Errorf("lambda percent = %v", lambda.ImpactPercent)
	}

	// Exactly on both thresholds is anomalous.
	edge := append(flat("EC2", "200", d, 14), Point{Date: d, Value: "EC2", Currency: "USD", Amount: dec("260")})
	if f := Detect(rule, edge, d, d); len(f) != 1 || !f[0].ImpactPercent.Equal(dec("30")) {
		t.Errorf("edge = %+v", f)
	}
}

func TestDetectMissingBaselineDaysCountAsZero(t *testing.T) {
	d := day("2027-03-15")
	rule := DefaultRules()[0]
	// 7 of 14 baseline days at 140: the mean is 70, not 140.
	points := flat("", "140", d, 7)
	points = append(points, Point{Date: d, Value: "", Currency: "USD", Amount: dec("200")})
	got := Detect(rule, points, d, d)
	if len(got) != 1 || !got[0].Expected.Equal(dec("70")) || !got[0].Impact.Equal(dec("130")) {
		t.Fatalf("findings = %+v", got)
	}
}

func TestContributors(t *testing.T) {
	d := day("2027-03-15")
	points := append(flat("BoxUsage", "10", d, 14), flat("EBS", "5", d, 14)...)
	points = append(points,
		Point{Date: d, Value: "BoxUsage", Currency: "USD", Amount: dec("60")},
		Point{Date: d, Value: "EBS", Currency: "USD", Amount: dec("4")},
		Point{Date: d, Value: "NatGateway", Currency: "USD", Amount: dec("20")},
		Point{Date: d, Value: "Other", Currency: "EUR", Amount: dec("999")},
	)
	got := Contributors("usage_type", points, d, 14, "USD", 5)
	if len(got) != 2 || got[0].Value != "BoxUsage" || !got[0].Impact.Equal(dec("50")) || got[1].Value != "NatGateway" {
		t.Errorf("contributors = %+v", got)
	}
}

func TestValidateRules(t *testing.T) {
	if err := ValidateRules(DefaultRules()); err != nil {
		t.Fatal(err)
	}
	bad := DefaultRules()
	bad[1].ID = "total"
	if ValidateRules(bad) == nil {
		t.Error("duplicate IDs accepted")
	}
	for _, mut := range []func(*Rule){
		func(r *Rule) { r.Dimension = "nope" },
		func(r *Rule) { r.BaselineDays = 3 },
		func(r *Rule) { r.MinIncreasePercent = money.Decimal{} },
		func(r *Rule) { r.MinIncreasePercent = dec("1.234") },
		func(r *Rule) { r.MinIncreaseAmount = dec("-1") },
		func(r *Rule) { r.Metric = "list_cost" },
		func(r *Rule) { r.ID = "Bad ID" },
	} {
		r := DefaultRules()[0]
		mut(&r)
		if r.Validate() == nil {
			t.Errorf("invalid rule accepted: %+v", r)
		}
	}
}
