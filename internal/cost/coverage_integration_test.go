//go:build integration

package cost_test

import (
	"context"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
)

func TestCommitmentCoverageFromTheMart(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	other := e.Tenant(t, "other")
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		// Compute: 300 covered and 100 on-demand at list price; Spot and
		// purchases are not eligible. Database: 50 covered of 200.
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
		     service_code, service_name, region_id, charge_category, usage_type, pricing_category, commitment_scope, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2027-03-01', '2027-03-10', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'BoxUsage:m7g.large', 'Committed', 'compute', 'USD', 300, 210, 300, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-11', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'BoxUsage:m7g.large', 'Standard', 'compute', 'USD', 100, 100, 100, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-11', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'SpotUsage:m7g.large', 'Dynamic', 'compute', 'USD', 30, 30, 90, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-12', '9', '2', 'b', 'AmazonRDS', 'RDS', 'r', 'Usage', 'InstanceUsage:db.r7g.large', 'Committed', 'database', 'USD', 0, 30, 50, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-12', '9', '2', 'b', 'AmazonRDS', 'RDS', 'r', 'Usage', 'InstanceUsage:db.r7g.large', 'Standard', 'database', 'USD', 150, 150, 150, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-01', '9', '2', 'b', 'AmazonRDS', 'RDS', 'r', 'Purchase', 'HeavyUsage:db.r7g.large', '', '', 'USD', 40, 0, 0, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-13', '9', '1', 'a', 'AmazonS3', 'S3', 'r', 'Usage', 'TimedStorage-ByteHrs', 'Standard', '', 'USD', 25, 25, 25, 1, 'run-1'),
		        ('payer', '2027-02-01', '2027-02-27', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'BoxUsage:m7g.large', 'Standard', 'compute', 'USD', 999, 999, 999, 1, 'run-1')`)

	svc := &cost.Service{Pool: e.App}
	got, err := svc.CommitmentCoverage(ctx, tenant, time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got.Month != "2027-03" || len(got.Scopes) != 2 {
		t.Fatalf("coverage = %+v", got)
	}
	want := map[string][4]string{ // eligible, covered, coverage, on-demand billed cost
		cost.ScopeCompute:  {"400", "300", "0.75", "100"},
		cost.ScopeDatabase: {"200", "50", "0.25", "150"},
	}
	for _, s := range got.Scopes {
		w, ok := want[s.Scope]
		if !ok || s.Currency != "USD" || s.Coverage == nil {
			t.Errorf("unexpected scope %+v", s)
			continue
		}
		for i, v := range []string{s.EligibleListCost.String(), s.CoveredListCost.String(), s.Coverage.String(), s.OnDemandCost.String()} {
			if v != w[i] {
				t.Errorf("%s: field %d = %s, want %s", s.Scope, i, v, w[i])
			}
		}
	}

	// Another tenant sees nothing of it.
	empty, err := svc.CommitmentCoverage(ctx, other, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(empty.Scopes) != 0 {
		t.Errorf("tenant other: %+v, %v", empty, err)
	}
}
