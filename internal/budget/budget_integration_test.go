//go:build integration

package budget_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

func xlsx(t *testing.T, rows [][]any) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if err := f.SetSheetName("Sheet1", "Budget"); err != nil {
		t.Fatal(err)
	}
	for r, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, r+1)
		if err := f.SetSheetRow("Budget", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func createUser(t *testing.T, e dbtest.Env, tenant tenancy.ID, email string) string {
	t.Helper()
	var id string
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		u, err := q.CreateUser(context.Background(), dbgen.CreateUserParams{Email: email, DisplayName: email})
		id = u.UserID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func eventTypes(t *testing.T, e dbtest.Env, tenant tenancy.ID) map[string]int {
	t.Helper()
	out := map[string]int{}
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListPendingOutboxEvents(context.Background(), 1000)
		for _, r := range rows {
			out[r.EventType]++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestImportApproveAndThresholds(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	maker := identity.Actor{UserID: createUser(t, e, tenant, "analyst@example.com"), RequestID: "r1"}
	checker := identity.Actor{UserID: createUser(t, e, tenant, "finance@example.com"), RequestID: "r2"}
	ids := &identity.Service{Pool: e.App}
	svc := &budget.Service{Pool: e.App, Identity: ids}
	ids.RegisterKind(identity.KindBudgetVersion, svc.ApprovalKind())
	now := time.Date(2027, 3, 20, 12, 0, 0, 0, time.UTC)

	file := xlsx(t, [][]any{
		{"dimension", "value", "month", "amount", "thresholds"},
		{"total", "", "2027-03", "1000", "50,100"},
		{"service", "Amazon EC2", "2027-03", "100", ""},
		{"service", "Amazon S3", "2027-04", "100", ""},
	})
	v, err := svc.Import(ctx, tenant, maker, budget.ImportInput{Name: "FY27", Filename: `C:\plans\fy27.xlsx`, Data: file})
	if err != nil {
		t.Fatal(err)
	}
	if v.No != 1 || v.Status != "draft" || v.LineCount != 3 || v.TotalAmount.String() != "1200" || v.SourceFilename != "fy27.xlsx" {
		t.Fatalf("version = %+v", v)
	}
	if _, err := svc.Import(ctx, tenant, maker, budget.ImportInput{Name: "bad", Filename: "x.xlsx",
		Data: xlsx(t, [][]any{{"dimension", "month", "amount"}, {"planet", "2027-03", "1"}})}); !errors.As(err, new(*budget.InvalidFileError)) {
		t.Fatalf("invalid file: %v", err)
	}

	// Maker-checker: only the importer submits; the importer never decides.
	if _, err := svc.Submit(ctx, tenant, checker, v.ID); !errors.Is(err, budget.ErrNotCreator) {
		t.Fatalf("submit by another user: %v", err)
	}
	req, err := svc.Submit(ctx, tenant, maker, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Submit(ctx, tenant, maker, v.ID); !errors.Is(err, budget.ErrState) {
		t.Fatalf("second submit: %v", err)
	}
	approverPerms := rbac.PermissionsOf([]rbac.Role{rbac.Approver})
	if _, err := ids.Decide(ctx, tenant, maker, approverPerms, req.ID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("self approval: %v", err)
	}
	adminPerms := rbac.PermissionsOf([]rbac.Role{rbac.TenantAdmin})
	if _, err := ids.Decide(ctx, tenant, checker, adminPerms, req.ID, true, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("tenant admin approving a budget: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, checker, approverPerms, req.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	got, lines, err := svc.Version(ctx, tenant, v.ID)
	if err != nil || got.Status != "approved" || got.ApprovedAt == nil || len(lines) != 3 || lines[0].Thresholds[1] != 100 {
		t.Fatalf("approved version = %+v, %+v, %v", got, lines, err)
	}

	// Cost of March: 600 in total, 150 of it EC2.
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id,
		     sub_account_name, service_code, service_name, region_id, charge_category, usage_type, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2027-03-01', '2027-03-05', '111111111111', '222222222222', 'app', 'AmazonEC2', 'Amazon EC2',
		         'ap-southeast-1', 'Usage', 'BoxUsage', 'USD', 150, 150, 150, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-10', '111111111111', '222222222222', 'app', 'AmazonS3', 'Amazon S3',
		         'ap-southeast-1', 'Usage', 'Storage', 'USD', 450, 450, 450, 1, 'run-1')`,
	)
	ev := &budget.Evaluator{Pool: e.App}
	n, err := ev.Evaluate(ctx, tenant, now)
	if err != nil || n != 2 {
		t.Fatalf("evaluate = %d, %v", n, err)
	}
	if n, err := ev.Evaluate(ctx, tenant, now); err != nil || n != 0 {
		t.Fatalf("second evaluation = %d, %v", n, err)
	}
	st, err := svc.Status(ctx, tenant, now, now)
	if err != nil || st.Version == nil || len(st.Lines) != 2 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if st.Lines[0].Actual.String() != "600" || st.Lines[0].Percent.String() != "60" || st.Lines[1].Percent.String() != "150" {
		t.Errorf("status lines = %+v", st.Lines)
	}
	// Data through 10 March: 600 / 10 × 31 days.
	if st.Lines[0].Forecast == nil || st.Lines[0].Forecast.String() != "1860" {
		t.Errorf("forecast = %v", st.Lines[0].Forecast)
	}

	types := eventTypes(t, e, tenant)
	if types["approval.requested"] != 1 || types["approval.decided"] != 1 || types["budget.version_approved"] != 1 ||
		types["budget.threshold_crossed"] != 2 {
		t.Errorf("events = %v", types)
	}

	// A second approved version supersedes the first.
	v2, err := svc.Import(ctx, tenant, maker, budget.ImportInput{Name: "FY27 rev", Filename: "r.xlsx", Data: file})
	if err != nil || v2.No != 2 {
		t.Fatalf("v2 = %+v, %v", v2, err)
	}
	req2, err := svc.Submit(ctx, tenant, maker, v2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Decide(ctx, tenant, checker, approverPerms, req2.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	list, err := svc.Versions(ctx, tenant)
	if err != nil || len(list) != 2 || list[0].Status != "approved" || list[1].Status != "superseded" {
		t.Fatalf("versions = %+v, %v", list, err)
	}
}
