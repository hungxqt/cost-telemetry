package optimize

import (
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func d(s string) money.Decimal {
	v, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestCountedKeepsTheLargestSavingPerResource(t *testing.T) {
	got := Counted([]Candidate{
		{ID: "a", ResourceKey: "1/r/i-1", RecommendationID: "r1", Savings: d("40")},
		{ID: "b", ResourceKey: "1/r/i-1", RecommendationID: "r2", Savings: d("55.5")}, // stop beats rightsize
		{ID: "c", ResourceKey: "1/r/i-1", RecommendationID: "r3", Savings: d("12")},
		{ID: "d", ResourceKey: "1/r/vol-1", RecommendationID: "r9", Savings: d("8")},
		{ID: "e", ResourceKey: "1/r/vol-1", RecommendationID: "r8", Savings: d("8")}, // tie: smallest recommendation ID
	})
	if len(got) != 2 || !got["b"] || !got["e"] {
		t.Errorf("counted = %v", got)
	}
}

func TestCategory(t *testing.T) {
	for _, c := range []struct{ action, resource, want string }{
		{"PurchaseSavingsPlans", "ComputeSavingsPlans", CategoryCommitment},
		{"PurchaseReservedInstances", "RdsReservedInstances", CategoryCommitment},
		{"Rightsize", "Ec2Instance", CategoryResource},
		{"Delete", "EbsVolume", CategoryResource},
	} {
		if got := CategoryOf(c.action, c.resource); got != c.want {
			t.Errorf("%s %s = %s", c.action, c.resource, got)
		}
	}
}

func days(n int, v string) []money.Decimal {
	out := make([]money.Decimal, n)
	for i := range out {
		out[i] = d(v)
	}
	return out
}

func TestClassifyAndVerify(t *testing.T) {
	ec2 := func(avg, max string, n int) map[string]Stats {
		return map[string]Stats{"CPUUtilization:Average": Summarize(days(n, avg)), "CPUUtilization:Maximum": Summarize(days(n, max))}
	}
	cases := []struct {
		resource string
		metrics  map[string]Stats
		want     string
	}{
		{"Ec2Instance", ec2("0.8", "4.9", 14), Idle},
		{"Ec2Instance", ec2("12", "45", 14), Underutilized},
		{"Ec2Instance", ec2("12", "75", 14), Active},
		{"Ec2Instance", ec2("1", "2", 6), Unknown}, // not enough days
		{"EbsVolume", map[string]Stats{"VolumeReadOps:Sum": Summarize(days(14, "0")), "VolumeWriteOps:Sum": Summarize(days(14, "0"))}, Idle},
		{"RdsDbInstance", map[string]Stats{"DatabaseConnections:Maximum": Summarize(days(14, "3")), "CPUUtilization:Average": Summarize(days(14, "35"))}, Active},
		{"LambdaFunction", map[string]Stats{"Invocations:Sum": Summarize(days(14, "0"))}, Idle},
		{"EcsService", nil, Unknown},
	}
	for _, c := range cases {
		if got := Classify(c.resource, c.metrics); got != c.want {
			t.Errorf("%s %v = %s, want %s", c.resource, c.metrics, got, c.want)
		}
	}
	for _, c := range []struct{ action, class, want string }{
		{"Stop", Idle, Confirmed}, {"Stop", Underutilized, Contradicted}, {"Delete", Active, Contradicted},
		{"Rightsize", Underutilized, Confirmed}, {"Rightsize", Active, Contradicted}, {"MigrateToGraviton", Idle, Unverified},
		{"Rightsize", Unknown, Unverified},
	} {
		if got := Verify(c.action, c.class); got != c.want {
			t.Errorf("Verify(%s, %s) = %s", c.action, c.class, got)
		}
	}
	if Risk(false, false) != "high" || Risk(true, true) != "medium" || Risk(true, false) != "low" {
		t.Error("risk levels")
	}
}

func TestQueriesAndSummaries(t *testing.T) {
	q := Queries("RdsDbInstance", "db-ABC", "arn:aws:rds:ap-southeast-1:111122223333:db:orders-prod")
	if len(q) != 2 || q[0].Dimensions["DBInstanceIdentifier"] != "orders-prod" {
		t.Errorf("rds = %+v", q)
	}
	l := Queries("LambdaFunction", "fn", "arn:aws:lambda:ap-southeast-1:111122223333:function:resize:prod")
	if l[0].Dimensions["FunctionName"] != "resize" {
		t.Errorf("lambda = %+v", l)
	}
	if Queries("EcsService", "x", "") != nil {
		t.Error("no queries for unsupported types")
	}
	s := Summarize([]money.Decimal{d("1"), d("5"), d("3")})
	if s.Points != 3 || !s.Max.Equal(d("5")) || !s.Avg.Equal(d("3")) || !s.Sum.Equal(d("9")) {
		t.Errorf("stats = %+v", s)
	}
	if csvSafe("=HYPERLINK(1)") != "'=HYPERLINK(1)" || csvSafe("i-123") != "i-123" {
		t.Error("csv escaping")
	}
}
