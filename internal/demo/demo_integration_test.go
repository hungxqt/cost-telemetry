//go:build integration

package demo_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/demo"
)

func TestSeedBuildsAnAuditedDemoTenant(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "demo")
	period := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	seeder := demo.NewSeeder(e.Owner, nil)
	if _, err := seeder.Seed(ctx, demo.Options{Tenant: tenant, Period: period}); !errors.Is(err, demo.ErrNoCostData) {
		t.Fatalf("seed without cost data: %v", err)
	}

	var rows []string
	services := []string{"AmazonEC2|Amazon Elastic Compute Cloud", "AmazonRDS|Amazon Relational Database Service", "AmazonS3|Amazon Simple Storage Service"}
	for a := 1; a <= 6; a++ {
		for i, svc := range services {
			code, name, _ := strings.Cut(svc, "|")
			rows = append(rows, fmt.Sprintf(`('payer', '2026-10-01', '2026-10-%02d', '999999999999', '21000000000%d', 'workload-%d', '%s', '%s',
			  'ap-southeast-1', 'Usage', 'Usage', 'USD', %d, %d, %d, 1, 'run-1')`, 10+i, a, a, code, name, 100*a+10*i, 100*a+10*i, 100*a+10*i))
		}
	}
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id,
		     sub_account_name, service_code, service_name, region_id, charge_category, usage_type, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id) VALUES `+strings.Join(rows, ",\n"))

	res, err := seeder.Seed(ctx, demo.Options{Tenant: tenant, Period: period, Now: func() time.Time { return time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Users) != 4 || res.CostCenters != 4 || res.Mapped != 5 || res.Unmapped != 1 || res.Version != 1 ||
		res.Budget == "" || len(res.Tickets) != 3 || len(res.Reports) != 2 {
		t.Errorf("result = %+v", res)
	}

	// The period is locked by an approved version whose content hash holds.
	detail, err := seeder.Chargeback.Period(ctx, tenant, period)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != "locked" || detail.CurrentVersion == nil || *detail.CurrentVersion != 1 || len(detail.Reconciliation) != 1 || !detail.Reconciliation[0].OK {
		t.Errorf("period = status %s, version %v, reconciliation %+v", detail.Status, detail.CurrentVersion, detail.Reconciliation)
	}
	if check, err := chargeback.VerifyVersions(ctx, e.Owner, tenant); err != nil || len(check.Failed) != 0 {
		t.Errorf("version hashes: %+v, %v", check, err)
	}

	// The approver role and the budget were approved by someone else.
	users, err := seeder.Identity.ListUsers(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, u := range users {
		roles[u.Email] = strings.Join(u.Roles, ",")
	}
	if roles[demo.Approver.Email] != "approver" || roles[demo.Analyst.Email] != "finops_analyst,operations" {
		t.Errorf("roles = %v", roles)
	}
	versions, err := seeder.Budgets.Versions(ctx, tenant)
	if err != nil || len(versions) != 1 || versions[0].Status != "approved" {
		t.Errorf("budget versions = %+v, %v", versions, err)
	}

	// Every step is in the audit chain, and the chain is intact.
	v, err := audit.Verify(ctx, e.Owner, tenant)
	if err != nil || !v.Valid || v.Events < 20 {
		t.Errorf("audit = %+v, %v", v, err)
	}

	// A second run changes nothing.
	if _, err := seeder.Seed(ctx, demo.Options{Tenant: tenant, Period: period}); !errors.Is(err, demo.ErrSeeded) {
		t.Errorf("second seed: %v", err)
	}
}
