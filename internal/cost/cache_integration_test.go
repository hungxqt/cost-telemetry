//go:build integration

package cost_test

import (
	"context"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
)

func TestCachedQueriesFollowTheMartVersion(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	other := e.Tenant(t, "other")
	for _, tn := range []string{"acme", "other"} {
		tid := tenant
		if tn == "other" {
			tid = other
		}
		dbtest.ExecInTenant(t, e.Owner, tid,
			`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
			 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
			`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
			     service_code, service_name, region_id, charge_category, usage_type, currency, billed_cost, effective_cost, list_cost, line_items, run_id)
			 VALUES ('payer', '2027-03-01', '2027-03-10', '999999999999', '111111111111', 'app', 'AmazonEC2', 'Amazon EC2', 'ap-southeast-1',
			         'Usage', 'BoxUsage', 'USD', 100, 100, 100, 1, 'run-1')`,
			`INSERT INTO ct.source_partitions (source_id, billing_period, execution_id, row_count, run_id)
			 VALUES ('payer', '2027-03-01', 'exec-1', 1, 'run-1')`)
	}
	dbtest.ExecInTenant(t, e.Owner, other, `UPDATE ct.mart_cost_daily SET billed_cost = 7`)
	svc := &cost.Service{Pool: e.App, Cache: &cost.Cache{MaxEntries: 16, VersionTTL: -1}}
	q := semantic.Query{Metric: "billed_cost", Start: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC),
		Granularity: semantic.Total}
	total := func(tn string) string {
		t.Helper()
		id := tenant
		if tn == "other" {
			id = other
		}
		r, err := svc.Query(ctx, id, q)
		if err != nil {
			t.Fatal(err)
		}
		return r.Totals["USD"].String()
	}
	if total("acme") != "100" || total("other") != "7" {
		t.Fatal("the cache key must include the tenant")
	}
	// A change without a period load is not seen (the pipeline always records the load)...
	dbtest.ExecInTenant(t, e.Owner, tenant, `UPDATE ct.mart_cost_daily SET billed_cost = 150`)
	if got := total("acme"); got != "100" {
		t.Fatalf("served %s before the version changed", got)
	}
	// ...and a load changes the version, so the next query reads the mart again.
	dbtest.ExecInTenant(t, e.Owner, tenant, `UPDATE ct.source_partitions SET run_id = 'run-2', processed_at = now() + interval '1 second'`)
	if got := total("acme"); got != "150" {
		t.Fatalf("after a load: %s", got)
	}
	if hits, misses := svc.Cache.Stats(); hits != 1 || misses != 3 {
		t.Errorf("hits %d, misses %d", hits, misses)
	}
}
