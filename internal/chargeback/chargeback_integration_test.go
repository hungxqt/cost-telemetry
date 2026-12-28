//go:build integration

package chargeback_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func newUser(t *testing.T, e dbtest.Env, tenant tenancy.ID, email string) identity.Actor {
	t.Helper()
	var id string
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		u, err := q.CreateUser(context.Background(), dbgen.CreateUserParams{Email: email, DisplayName: email})
		id = u.UserID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return identity.Actor{UserID: id, RequestID: "req-" + email}
}

func dec(s string) money.Decimal {
	v, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestCloseApproveRestateReproducesEveryVersion(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id,
		     sub_account_name, service_code, service_name, region_id, charge_category, usage_type, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2027-03-01', '2027-03-10', '999999999999', '111111111111', 'app', 'AmazonEC2', 'Amazon EC2',
		         'ap-southeast-1', 'Usage', 'BoxUsage', 'USD', 600.004, 500.004, 700, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-11', '999999999999', '111111111111', 'app', 'AmazonS3', 'Amazon S3',
		         'ap-southeast-1', 'Usage', 'Storage', 'USD', 100, 100, 100, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-12', '999999999999', '222222222222', 'data', 'AmazonRDS', 'Amazon RDS',
		         'ap-southeast-1', 'Usage', 'Instance', 'USD', 300, 250, 300, 1, 'run-1')`,
		`INSERT INTO ct.cost_reconciliation (source_id, billing_period, currency, reference, reference_amount, mart_amount,
		     difference, difference_ratio, within_tolerance, run_id)
		 VALUES ('payer', '2027-03-01', 'USD', 'cost_explorer', 1000, 1000.004, 0.004, 0.000004, true, 'run-1')`)
	analyst := newUser(t, e, tenant, "analyst@example.com")
	approver := newUser(t, e, tenant, "finance@example.com")
	ids := &identity.Service{Pool: e.App}
	now := time.Date(2027, 4, 10, 8, 0, 0, 0, time.UTC)
	svc := &chargeback.Service{Pool: e.App, Identity: ids, Now: func() time.Time { return now }}
	ids.RegisterKind(identity.KindPeriodVersion, svc.ApprovalKind())
	period := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	approverPerms := rbac.PermissionsOf([]rbac.Role{rbac.Approver})

	for _, c := range []chargeback.CostCenter{{ID: "ENG", Name: "Engineering", GLAccount: "6100", Active: true},
		{ID: "FIN", Name: "Finance", GLAccount: "6200", Active: true}} {
		if _, err := svc.SaveCostCenter(ctx, tenant, analyst, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SetMapping(ctx, tenant, analyst, chargeback.Mapping{Dimension: "sub_account_id",
		Values: []chargeback.MappingValue{{Value: "111111111111", CostCenterID: "ENG"}, {Value: "x", CostCenterID: "NOPE"}}}); !errors.Is(err, chargeback.ErrInvalid) {
		t.Fatalf("unknown cost center: %v", err)
	}
	if err := svc.SetMapping(ctx, tenant, analyst, chargeback.Mapping{Dimension: "sub_account_id",
		Values: []chargeback.MappingValue{{Value: "111111111111", CostCenterID: "ENG"}}}); err != nil {
		t.Fatal(err)
	}

	// The current month cannot be closed.
	if _, _, err := svc.Request(ctx, tenant, analyst, time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC), "close", "", ""); !errors.Is(err, chargeback.ErrState) {
		t.Fatalf("open month: %v", err)
	}
	// An invoice that does not match blocks the close, unless overridden.
	if err := svc.SaveInvoice(ctx, tenant, analyst, chargeback.Invoice{SourceID: "payer", Period: "2027-03", Ref: "INV-1", Currency: "USD",
		Amount: dec("1100")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Request(ctx, tenant, analyst, period, "close", "", ""); !errors.Is(err, chargeback.ErrUnreconciled) {
		t.Fatalf("unreconciled: %v", err)
	}
	if err := svc.SaveInvoice(ctx, tenant, analyst, chargeback.Invoice{SourceID: "payer", Period: "2027-03", Ref: "INV-1", Currency: "USD",
		Amount: dec("1000")}); err != nil {
		t.Fatal(err)
	}
	p, err := svc.Period(ctx, tenant, period)
	if err != nil || !p.Ended || len(p.Reconciliation) != 1 || !p.Reconciliation[0].OK || len(p.Preview) != 2 {
		t.Fatalf("period = %+v, %v", p, err)
	}

	v1, appr, err := svc.Request(ctx, tenant, analyst, period, "close", "March close", "")
	if err != nil || v1.Version != 1 || v1.Status != "pending" || v1.LineCount != 3 {
		t.Fatalf("close = %+v, %v", v1, err)
	}
	if _, _, err := svc.Request(ctx, tenant, analyst, period, "close", "", ""); !errors.Is(err, chargeback.ErrState) {
		t.Fatalf("second pending version: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, analyst, approverPerms, appr.ID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("self approval: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, approver, rbac.PermissionsOf([]rbac.Role{rbac.TenantAdmin}), appr.ID, true, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("tenant admin approving: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, approver, approverPerms, appr.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	d1, err := svc.GetVersion(ctx, tenant, period, 1)
	if err != nil || !d1.Verified || d1.Status != "approved" || len(d1.Centers) != 2 {
		t.Fatalf("v1 = %+v, %v", d1, err)
	}
	j1, _, err := svc.Journal(ctx, tenant, period, 1, false)
	if err != nil || !strings.Contains(string(j1), "ENG,Engineering,6100,USD,600.00") || !strings.Contains(string(j1), "UNALLOCATED,,,USD,250.00") {
		t.Fatalf("journal v1:\n%s %v", j1, err)
	}

	// Versions are immutable for the application role.
	err = db.InTenantTx(ctx, e.App, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE ct.period_version_lines SET amount = 0`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("updating version lines: %v", err)
	}

	// Late data changes the mart: the locked period shows drift.
	dbtest.ExecInTenant(t, e.Owner, tenant, `UPDATE ct.mart_cost_daily SET effective_cost = effective_cost + 10 WHERE sub_account_id = '222222222222'`)
	p, err = svc.Period(ctx, tenant, period)
	if err != nil || p.Status != "locked" || len(p.Drift) != 1 || p.Drift[0].Difference.String() != "10" {
		t.Fatalf("drift = %+v, %v", p.Drift, err)
	}
	adj, err := svc.AddAdjustment(ctx, tenant, analyst, chargeback.Adjustment{Period: "2027-03", CostCenterID: "FIN", Currency: "USD",
		Amount: dec("-5"), Reason: "support credit"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Request(ctx, tenant, analyst, period, "close", "", ""); !errors.Is(err, chargeback.ErrState) {
		t.Fatalf("closing a locked period: %v", err)
	}
	if _, _, err := svc.Request(ctx, tenant, analyst, period, "restatement", "late", ""); !errors.Is(err, chargeback.ErrInvalid) {
		t.Fatalf("restatement without reason: %v", err)
	}
	v2, appr2, err := svc.Request(ctx, tenant, analyst, period, "restatement", "late RDS usage and a support credit", "")
	if err != nil || v2.Version != 2 {
		t.Fatalf("restatement = %+v, %v", v2, err)
	}
	if _, err := ids.Decide(ctx, tenant, approver, approverPerms, appr2.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteAdjustment(ctx, tenant, analyst, adj.ID); !errors.Is(err, chargeback.ErrState) {
		t.Fatalf("deleting a used adjustment: %v", err)
	}

	// Every version still reproduces its numbers and journal.
	again, err := svc.GetVersion(ctx, tenant, period, 1)
	if err != nil || !again.Verified || again.ContentHash != d1.ContentHash {
		t.Fatalf("v1 after restatement = %+v, %v", again, err)
	}
	j1again, _, err := svc.Journal(ctx, tenant, period, 1, false)
	if err != nil || string(j1again) != string(j1) {
		t.Fatalf("journal v1 changed:\n%s", j1again)
	}
	delta, name, err := svc.Journal(ctx, tenant, period, 2, true)
	if err != nil || name != "journal-2027-03-v2-delta-v1.csv" || !strings.Contains(string(delta), "FIN,Finance,6200,USD,-5.00") ||
		!strings.Contains(string(delta), "UNALLOCATED,,,USD,10.00") || strings.Contains(string(delta), "ENG") {
		t.Fatalf("delta journal:\n%s %v", delta, err)
	}
	p, err = svc.Period(ctx, tenant, period)
	if err != nil || p.CurrentVersion == nil || *p.CurrentVersion != 2 || len(p.Drift) != 0 || len(p.Versions) != 2 {
		t.Fatalf("after restatement = %+v, %v", p, err)
	}
	// A restore drill re-checks every version; a changed line is detected.
	if c, err := chargeback.VerifyVersions(ctx, e.App, tenant); err != nil || c.Checked != 2 || len(c.Failed) != 0 {
		t.Fatalf("verify = %+v, %v", c, err)
	}
	dbtest.ExecInTenant(t, e.Owner, tenant, `UPDATE ct.period_version_lines SET amount = amount + 1 WHERE version = 1 AND line_no = 1`)
	if c, err := chargeback.VerifyVersions(ctx, e.App, tenant); err != nil || len(c.Failed) != 1 || c.Failed[0] != "2027-03/v1" {
		t.Fatalf("tampered verify = %+v, %v", c, err)
	}
	entries, err := audit.Reader{Pool: e.App}.List(ctx, tenant, 0, "chargeback.", 50)
	if err != nil || len(entries) < 9 {
		t.Fatalf("audit = %d entries, %v", len(entries), err)
	}
}
