//go:build integration

package governance_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/lake"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func azureSource(tenant tenancy.ID) provider.Source {
	return provider.Source{Tenant: tenant, Row: dbgen.CtDataSource{SourceID: "azure-ea", Kind: string(provider.KindAzureFOCUS),
		Provider: string(provider.Azure)}, Azure: &dbgen.CtDataSourceAzure{}}
}

func TestPolicyIsVersionedAuditedAndPerTenant(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	other := e.Tenant(t, "other")
	svc := &governance.Service{Pool: e.App, Region: "ap-southeast-1"}
	enforcer := &governance.Enforcer{Pool: e.App, Region: "ap-southeast-1"}

	st, err := svc.Get(ctx, tenant)
	if err != nil || st.Policy.Version != 0 || st.ProcessingRegion != "ap-southeast-1" {
		t.Fatalf("defaults: %+v, %v", st, err)
	}
	var pe *provider.Error
	if err := enforcer.Allow(ctx, azureSource(tenant)); !errors.As(err, &pe) || pe.Status != provider.StatusPolicyBlocked {
		t.Fatalf("Azure must be blocked by default: %v", err)
	}

	actor := governance.Actor{Type: audit.ActorOperator, ID: "ops"}
	in := governance.Input{AllowedProviders: []string{"aws", "azure"}, RawRetentionDays: 400, AggregateRetentionMonths: 37,
		AIProcessing: false, Reason: "finance approved Azure data", ExpectedVersion: 1}
	if _, err := svc.Set(ctx, tenant, actor, in); !errors.Is(err, governance.ErrConflict) {
		t.Fatalf("stale version: %v", err)
	}
	in.ExpectedVersion = 0
	p, err := svc.Set(ctx, tenant, actor, in)
	if err != nil || p.Version != 1 || !p.Allows(provider.Azure) || p.AIProcessing {
		t.Fatalf("set: %+v, %v", p, err)
	}
	// A second writer that read the defaults loses.
	if _, err := svc.Set(ctx, tenant, actor, in); !errors.Is(err, governance.ErrConflict) {
		t.Fatalf("concurrent first write: %v", err)
	}
	in.ExpectedVersion, in.AIProcessing = 1, true
	if p, err = svc.Set(ctx, tenant, actor, in); err != nil || p.Version != 2 {
		t.Fatalf("update: %+v, %v", p, err)
	}
	if err := enforcer.Allow(ctx, azureSource(tenant)); err != nil {
		t.Fatalf("Azure allowed: %v", err)
	}
	// The other tenant keeps the defaults.
	if err := enforcer.Allow(ctx, azureSource(other)); !errors.As(err, &pe) || pe.Code != "transfer_not_allowed" {
		t.Fatalf("other tenant: %v", err)
	}
	var changes int
	if err := db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
		allowed, err := governance.AIProcessingAllowed(ctx, q)
		if err != nil || !allowed {
			t.Errorf("AI processing: %v, %v", allowed, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner := dbtest.Open(t, e.AdminURL)
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM ct.audit_events WHERE tenant_id = 'acme' AND action = 'data_policy.updated'`).Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("audited changes = %d, %v", changes, err)
	}
}

func put(t *testing.T, s blob.Store, key string) {
	t.Helper()
	if err := s.Put(context.Background(), key, bytes.NewReader([]byte("x")), 1); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionRemovesExpiredRawFilesAndAggregates(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	root, err := blob.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lk, err := lake.ForTenant(root, tenant)
	if err != nil {
		t.Fatal(err)
	}
	s := lk.Store()
	// Policy defaults: raw files 400 days, aggregates 37 months. On
	// 2027-03-15 raw files of periods that ended before 2026-02-08 go, and
	// aggregates before February 2024.
	put(t, s, "bronze/payer/cur2/billing_period=2026-01/d1/part-0.parquet")
	put(t, s, "bronze/payer/cur2/billing_period=2026-02/d2/part-0.parquet")
	oldGold := "gold/runs/run-1/mart_cost_daily/source=payer/billing_period=2024-01/part-0.parquet"
	newGold := "gold/runs/run-1/mart_cost_daily/source=payer/billing_period=2024-02/part-0.parquet"
	put(t, s, oldGold)
	put(t, s, newGold)
	if err := lk.Publish(ctx, &lake.Manifest{RunID: "run-1", SchemaVersion: lake.SchemaVersion, Files: []lake.File{
		{Table: lake.TableMartCostDaily, SourceID: "payer", BillingPeriod: "2024-01", Key: oldGold, SHA256: "a", RunID: "run-1"},
		{Table: lake.TableMartCostDaily, SourceID: "payer", BillingPeriod: "2024-02", Key: newGold, SHA256: "b", RunID: "run-1"},
	}}); err != nil {
		t.Fatal(err)
	}
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
		     service_code, service_name, region_id, charge_category, usage_type, pricing_category, commitment_scope, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2024-01-01', '2024-01-10', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'u', 'Standard', '', 'USD', 1, 1, 1, 1, 'run-1'),
		        ('payer', '2024-02-01', '2024-02-10', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'u', 'Standard', '', 'USD', 2, 2, 2, 1, 'run-1')`)

	r := &governance.Retainer{Pool: e.App, Lake: root, Now: func() time.Time { return time.Date(2027, 3, 15, 8, 0, 0, 0, time.UTC) }}
	res, err := r.Pass(ctx, tenant, "run-9")
	if err != nil {
		t.Fatal(err)
	}
	if res.RawObjectsDeleted != 1 || res.GoldFilesRemoved != 1 || res.MartRowsDeleted != 1 {
		t.Fatalf("result %+v", res)
	}
	cur, err := lk.Current(ctx)
	if err != nil || cur.RunID != "run-9-retention" || len(cur.Files) != 1 || cur.Files[0].BillingPeriod != "2024-02" {
		t.Fatalf("published manifest %+v, %v", cur, err)
	}
	left, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range left {
		if o.Key == oldGold || o.Key == "bronze/payer/cur2/billing_period=2026-01/d1/part-0.parquet" {
			t.Errorf("%s was not deleted", o.Key)
		}
	}
	var rows int
	if err := db.InTenantTx(ctx, e.App, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM ct.mart_cost_daily`).Scan(&rows)
	}); err != nil || rows != 1 {
		t.Fatalf("mart rows %d, %v", rows, err)
	}

	// A second pass removes nothing and publishes nothing.
	res, err = r.Pass(ctx, tenant, "run-10")
	if err != nil || res.RawObjectsDeleted != 0 || res.GoldFilesRemoved != 0 || res.MartRowsDeleted != 0 {
		t.Fatalf("second pass %+v, %v", res, err)
	}
	if cur, _ = lk.Current(ctx); cur.RunID != "run-9-retention" {
		t.Fatalf("second pass published %s", cur.RunID)
	}
	st, err := (&governance.Service{Pool: e.App}).Get(ctx, tenant)
	if err != nil || st.Retention == nil || st.Retention.RunID != "run-10" || st.Retention.Status != "succeeded" {
		t.Fatalf("last retention %+v, %v", st.Retention, err)
	}
}
