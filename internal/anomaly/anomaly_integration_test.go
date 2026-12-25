//go:build integration

package anomaly_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// seed writes daily usage: EC2 100 and S3 50 per day for 20 days before
// spike, EC2 1500 (BoxUsage 1450 + EBS 50) on spike, and a partial day after.
func seed(t *testing.T, e dbtest.Env, tenant tenancy.ID, spike time.Time) {
	t.Helper()
	var values []string
	row := func(d time.Time, service, usage string, amount string) {
		values = append(values, fmt.Sprintf(`('payer', '%s', '%s', '111111111111', '222222222222', 'app', '%s', '%s',
			'ap-southeast-1', 'Usage', '%s', 'USD', %s, %s, %s, 1, 'run-1')`,
			time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), d.Format("2006-01-02"),
			service, service, usage, amount, amount, amount))
	}
	for i := 20; i >= 1; i-- {
		d := spike.AddDate(0, 0, -i)
		row(d, "AmazonEC2", "BoxUsage", "90")
		row(d, "AmazonEC2", "EBS", "10")
		row(d, "AmazonS3", "Storage", "50")
	}
	row(spike, "AmazonEC2", "BoxUsage", "1450")
	row(spike, "AmazonEC2", "EBS", "50")
	row(spike, "AmazonS3", "Storage", "50")
	row(spike.AddDate(0, 0, 1), "AmazonS3", "Storage", "5") // incomplete latest day: never evaluated
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id,
		     sub_account_name, service_code, service_name, region_id, charge_category, usage_type, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id) VALUES `+strings.Join(values, ",\n"),
	)
}

type fakeCAD struct{ calls int }

func (f *fakeCAD) GetAnomalies(_ context.Context, in *ce.GetAnomaliesInput, _ ...func(*ce.Options)) (*ce.GetAnomaliesOutput, error) {
	f.calls++
	return &ce.GetAnomaliesOutput{Anomalies: []cetypes.Anomaly{{
		AnomalyId: aws.String("cad-1"), AnomalyStartDate: aws.String("2027-03-14"), DimensionValue: aws.String("AmazonRDS"),
		Impact: &cetypes.Impact{TotalImpact: 1234.5600000001, TotalActualSpend: aws.Float64(1534.56), TotalExpectedSpend: aws.Float64(300),
			TotalImpactPercentage: aws.Float64(411.52)},
		RootCauses: []cetypes.RootCause{{Service: aws.String("Amazon Relational Database Service"), Region: aws.String("ap-southeast-1"),
			Impact: &cetypes.RootCauseImpact{Contribution: 1200.1}}},
	}}}, nil
}

func pending(t *testing.T, e dbtest.Env, tenant tenancy.ID) []dbgen.CtOutboxEvent {
	t.Helper()
	var rows []dbgen.CtOutboxEvent
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.ListPendingOutboxEvents(context.Background(), 100)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRulesAndCostAnomalyDetection(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	spike := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
	seed(t, e, tenant, spike)
	cad := &fakeCAD{}
	d := &anomaly.Detector{Pool: e.App, Now: func() time.Time { return spike.AddDate(0, 0, 2) },
		CAD: func(context.Context, tenancy.ID, dbgen.CtDataSource) (anomaly.CADAPI, error) { return cad, nil }}

	n, err := d.EvaluateRules(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	// total, service AmazonEC2 and account 222222222222: same spike, three rules.
	if n != 3 {
		t.Fatalf("new anomalies = %d", n)
	}
	svc := &anomaly.Service{Pool: e.App}
	list, err := svc.List(ctx, tenant, spike.AddDate(0, 0, -30), spike.AddDate(0, 0, 5), []string{"open"}, 100)
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	var ec2 anomaly.Anomaly
	for _, a := range list {
		if a.Dimension == "service" {
			ec2 = a
		}
		if a.UsageDate != "2027-03-15" || a.Severity != anomaly.SeverityCritical {
			t.Errorf("anomaly = %+v", a)
		}
	}
	if ec2.Value != "AmazonEC2" && ec2.Value != "Amazon EC2" {
		t.Fatalf("service anomaly = %+v", ec2)
	}
	if ec2.Expected.String() != "100" || ec2.Actual.String() != "1500" || ec2.Impact.String() != "1400" || ec2.ImpactPercent.String() != "1400" {
		t.Errorf("measures = %+v", ec2)
	}
	var contrib []anomaly.Contributor
	if err := json.Unmarshal(ec2.Contributors, &contrib); err != nil || len(contrib) != 2 || contrib[0].Value != "BoxUsage" ||
		contrib[0].Impact.String() != "1360" || contrib[1].Value != "EBS" {
		t.Errorf("contributors = %s, %v", ec2.Contributors, err)
	}
	if got := len(pending(t, e, tenant)); got != 3 {
		t.Errorf("events after first run = %d", got)
	}

	// The next run finds the same anomalies and emits nothing new.
	if n, err := d.EvaluateRules(ctx, tenant); err != nil || n != 0 {
		t.Fatalf("second run = %d, %v", n, err)
	}
	if got := len(pending(t, e, tenant)); got != 3 {
		t.Errorf("events after second run = %d", got)
	}

	// Cost Anomaly Detection: doubles become decimals by their shortest text.
	m, err := d.ImportCAD(ctx, tenant, cad)
	if err != nil || m != 1 {
		t.Fatalf("CAD import = %d, %v", m, err)
	}
	list, _ = svc.List(ctx, tenant, spike.AddDate(0, 0, -30), spike.AddDate(0, 0, 5), []string{"open"}, 100)
	var fromCAD *anomaly.Anomaly
	for i := range list {
		if list[i].Source == anomaly.SourceCAD {
			fromCAD = &list[i]
		}
	}
	if fromCAD == nil || fromCAD.Value != "Amazon Relational Database Service" || fromCAD.Impact.String() != "1234.56" ||
		fromCAD.Severity != anomaly.SeverityCritical {
		t.Fatalf("CAD anomaly = %+v", fromCAD)
	}

	// Triage, then rules: an analyst raises the service threshold above the spike.
	actor := "00000000-0000-0000-0000-000000000001"
	a, err := svc.SetStatus(ctx, tenant, actor, "req", ec2.ID, "acknowledged", "planned load test")
	if err != nil || a.Status != "acknowledged" || a.StatusNote == nil {
		t.Fatalf("set status = %+v, %v", a, err)
	}
	if _, err := svc.SetStatus(ctx, tenant, actor, "req", ec2.ID, "closed", ""); err == nil {
		t.Error("unknown status accepted")
	}
	rules, defaults, err := svc.Rules(ctx, tenant)
	if err != nil || !defaults || len(rules) != 3 {
		t.Fatalf("rules = %+v, %v, %v", rules, defaults, err)
	}
	rules = rules[1:2]
	if err := svc.SetRules(ctx, tenant, actor, "req", rules); err != nil {
		t.Fatal(err)
	}
	if rules, defaults, _ = svc.Rules(ctx, tenant); defaults || len(rules) != 1 || rules[0].ID != "service" {
		t.Errorf("stored rules = %+v", rules)
	}
}
