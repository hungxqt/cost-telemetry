//go:build integration

package report_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func TestGenerateAndSchedule(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
		     service_code, service_name, region_id, charge_category, usage_type, currency, billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2027-02-01', '2027-02-10', '999999999999', '111111111111', 'app', 'AmazonEC2', 'Amazon EC2', 'ap-southeast-1',
		         'Usage', 'BoxUsage', 'USD', 900, 800, 1000, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-10', '999999999999', '111111111111', 'app', 'AmazonEC2', 'Amazon EC2', 'ap-southeast-1',
		         'Usage', 'BoxUsage', 'USD', 1100, 1000, 1200, 1, 'run-1')`)
	var user string
	if err := db.InTenant(ctx, e.App, tenant, func(q *dbgen.Queries) error {
		u, err := q.CreateUser(ctx, dbgen.CreateUserParams{Email: "analyst@example.com"})
		user = u.UserID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	actor := identity.Actor{UserID: user, RequestID: "r1"}
	now := time.Date(2027, 4, 6, 2, 0, 0, 0, time.UTC)
	svc := &report.Service{Pool: e.App}
	gen := &report.Generator{Pool: e.App, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now },
		Sources: report.Sources{Budgets: &budget.Service{Pool: e.App}, Anomalies: &anomaly.Service{Pool: e.App},
			Findings: &optimize.Service{Pool: e.App}, Chargeback: &chargeback.Service{Pool: e.App}}}
	jctx := tenancy.WithID(ctx, tenant)
	period := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)

	v := int32(1)
	if _, err := svc.Request(ctx, tenant, actor, "chargeback", period, &v, "vi"); err == nil {
		t.Fatal("a chargeback report needs an approved version")
	}
	r, err := svc.Request(ctx, tenant, actor, "monthly", period, nil, "en")
	if err != nil || r.Status != "pending" {
		t.Fatalf("request = %+v, %v", r, err)
	}
	payload, _ := json.Marshal(map[string]string{"report_id": r.ID})
	if err := gen.Handle(jctx, jobs.Job{Payload: payload, Attempt: 1, MaxAttempts: 3}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, tenant, r.ID)
	if err != nil || got.Status != "ready" || len(got.Files) != 3 {
		t.Fatalf("report = %+v, %v", got, err)
	}
	for _, f := range got.Files {
		file, err := svc.File(ctx, tenant, r.ID, f.Name)
		sum := sha256.Sum256(file.Content)
		if err != nil || hex.EncodeToString(sum[:]) != f.SHA256 || file.Size != len(file.Content) {
			t.Errorf("%s: stored hash does not match", f.Name)
		}
	}
	if c, err := report.VerifyFiles(ctx, e.App, tenant); err != nil || c.Checked != 3 || len(c.Failed) != 0 {
		t.Fatalf("verify = %+v, %v", c, err)
	}
	dbtest.ExecInTenant(t, e.Owner, tenant, `UPDATE ct.report_files SET content = content || '\x00'::bytea WHERE name = 'report.pdf'`)
	if c, err := report.VerifyFiles(ctx, e.App, tenant); err != nil || len(c.Failed) != 1 {
		t.Fatalf("tampered verify = %+v, %v", c, err)
	}
	var events int
	if err := db.InTenantTx(ctx, e.App, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM ct.outbox_events WHERE event_type = 'report.ready'`).Scan(&events)
	}); err != nil || events != 1 {
		t.Fatalf("report.ready events = %d, %v", events, err)
	}

	// The schedule creates the previous month's report once, on or after its day.
	if err := svc.SetSchedule(ctx, tenant, actor, report.Schedule{Enabled: true, Day: 7, Locale: "vi"}); err != nil {
		t.Fatal(err)
	}
	if err := gen.HandleSchedule(jctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(48 * time.Hour)
	for range 2 {
		if err := gen.HandleSchedule(jctx, jobs.Job{}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.List(ctx, tenant)
	scheduled := 0
	for _, x := range list {
		if x.RequestedBy == nil && x.Period == "2027-03" {
			scheduled++
		}
	}
	if err != nil || scheduled != 1 {
		t.Fatalf("scheduled reports = %d, %v", scheduled, err)
	}
}
