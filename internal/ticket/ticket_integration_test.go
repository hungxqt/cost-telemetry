//go:build integration

package ticket_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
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

func count(t *testing.T, e dbtest.Env, tenant tenancy.ID, eventType string) int {
	t.Helper()
	var n int
	if err := db.InTenantTx(context.Background(), e.App, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM ct.outbox_events WHERE event_type = $1`, eventType).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTicketLifecycleSLAFollowupsAndRollback(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	analyst := newUser(t, e, tenant, "analyst@example.com")
	ops := newUser(t, e, tenant, "ops@example.com")
	owner := newUser(t, e, tenant, "owner@example.com")
	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		// 10 a day before the change, 9 a day after it.
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
		     service_code, service_name, region_id, charge_category, usage_type, currency, billed_cost, effective_cost, list_cost, line_items, run_id)
		 SELECT 'payer', date_trunc('month', d)::date, d::date, '999999999999', '111111111111', 'app', 'AmazonEC2', 'Amazon EC2',
		        'ap-southeast-1', 'Usage', 'BoxUsage', 'USD', 0, CASE WHEN d < '2027-03-15' THEN 10 ELSE 9 END, 0, 1, 'run-1'
		 FROM generate_series('2027-03-01'::date, '2027-04-20'::date, '1 day') AS d WHERE d <> '2027-03-15'`,
		`INSERT INTO ct.findings (finding_id, source, source_id, recommendation_id, resource_key, category, account_id, region,
		     resource_id, resource_type, action_type, currency, monthly_cost, monthly_savings, status)
		 VALUES ('00000000-0000-0000-0000-0000000000f1', 'aws_coh', 'payer', 'rec-1', '111111111111/ap-southeast-1/i-0abc',
		         'resource', '111111111111', 'ap-southeast-1', 'i-0abc', 'Ec2Instance', 'Stop', 'USD', 300, 90, 'accepted')`,
		`INSERT INTO ct.actions (action_id, finding_id, summary, risk, reversible, status, proposed_by)
		 VALUES ('00000000-0000-0000-0000-0000000000a1', '00000000-0000-0000-0000-0000000000f1', 'stop i-0abc', 'low', true,
		         'approved', '`+analyst.UserID+`')`)
	now := time.Date(2027, 3, 15, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	optimizer := &optimize.Service{Pool: e.App}
	svc := &ticket.Service{Pool: e.App, Actions: optimizer, Now: clock}
	worker := &ticket.Worker{Pool: e.App, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: clock}
	jctx := tenancy.WithID(ctx, tenant)
	manager := rbac.PermissionsOf([]rbac.Role{rbac.Operations})
	responder := rbac.PermissionsOf([]rbac.Role{rbac.AppOwner})

	general, err := svc.Create(ctx, tenant, analyst, ticket.CreateInput{Title: "Review tag policy", Priority: "p1", AssigneeID: owner.UserID})
	if err != nil || general.Kind != "general" || !general.ResponseDueAt.Equal(now.Add(time.Hour)) || count(t, e, tenant, "ticket.assigned") != 1 {
		t.Fatalf("general = %+v, %v", general, err)
	}
	at, err := svc.Create(ctx, tenant, analyst, ticket.CreateInput{Title: "Stop i-0abc", Priority: "p2", AssigneeID: ops.UserID,
		ActionID: "00000000-0000-0000-0000-0000000000a1", Locale: "en"})
	if err != nil || at.Kind != "action" {
		t.Fatalf("action ticket = %+v, %v", at, err)
	}
	if _, err := svc.Create(ctx, tenant, analyst, ticket.CreateInput{Title: "Again", Priority: "p3",
		ActionID: "00000000-0000-0000-0000-0000000000a1"}); !errors.Is(err, ticket.ErrState) {
		t.Fatalf("second ticket for the action: %v", err)
	}

	// Owners work only on their own tickets and cannot cancel them.
	if _, err := svc.Apply(ctx, tenant, owner, responder, at.ID, ticket.Update{Comment: "hi"}); !errors.Is(err, ticket.ErrForbidden) {
		t.Fatalf("owner on another ticket: %v", err)
	}
	cancel := "cancelled"
	if _, err := svc.Apply(ctx, tenant, owner, responder, general.ID, ticket.Update{Status: &cancel}); !errors.Is(err, ticket.ErrForbidden) {
		t.Fatalf("owner cancelling: %v", err)
	}

	// Two hours later the P1 has no response: one breach event, not repeated.
	now = now.Add(2 * time.Hour)
	for range 2 {
		if err := worker.HandleSLA(jctx, jobs.Job{}); err != nil {
			t.Fatal(err)
		}
	}
	g, err := svc.Get(ctx, tenant, general.ID)
	if err != nil || !g.ResponseBreached || g.ResolveBreached || count(t, e, tenant, "ticket.sla_breached") != 1 {
		t.Fatalf("breach = %+v, %v", g, err)
	}
	if g, err = svc.Apply(ctx, tenant, owner, responder, general.ID, ticket.Update{Comment: "looking at it"}); err != nil || g.FirstResponseAt == nil {
		t.Fatalf("owner comment = %+v, %v", g, err)
	}

	// The action ticket resolves only once the action is implemented.
	resolved := "resolved"
	if _, err := svc.Apply(ctx, tenant, ops, manager, at.ID, ticket.Update{Status: &resolved}); !errors.Is(err, ticket.ErrState) {
		t.Fatalf("resolve before implementation: %v", err)
	}
	if err := optimizer.RecordOutcome(ctx, tenant, ops, "00000000-0000-0000-0000-0000000000a1",
		optimize.Outcome{Status: "implemented", ChangeRef: "CHG-1"}); err != nil {
		t.Fatal(err)
	}
	r, err := svc.Apply(ctx, tenant, ops, manager, at.ID, ticket.Update{Status: &resolved})
	if err != nil || r.Status != "resolved" || len(r.Followups) != 3 || r.Followups[0].Status != "pending" {
		t.Fatalf("resolved = %+v, %v", r, err)
	}
	closed := "closed"
	if _, err := svc.Apply(ctx, tenant, ops, manager, at.ID, ticket.Update{Status: &closed}); !errors.Is(err, ticket.ErrState) {
		t.Fatalf("close with open checklist: %v", err)
	}

	// D+7: both early checks run; 10 → 9 a day is 1 of the expected 3 (90/30).
	now = now.Add(7*24*time.Hour + time.Hour)
	if err := worker.HandleFollowups(jctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	r, _ = svc.Get(ctx, tenant, at.ID)
	var o ticket.Observation
	if r.Followups[1].Status != "done" || json.Unmarshal(r.Followups[1].Observed, &o) != nil || o.RealizedPercent == nil ||
		o.RealizedPercent.String() != "33.3" || o.SavingsShortfall || r.Followups[2].Status != "pending" {
		t.Fatalf("D+7 = %+v (%+v)", r.Followups, o)
	}
	now = now.Add(23 * 24 * time.Hour)
	if err := worker.HandleFollowups(jctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if count(t, e, tenant, "ticket.savings_check") != 1 {
		t.Fatal("D+30 below half of the expected savings must be reported")
	}

	for _, it := range r.Checklist {
		if _, err := svc.SetItem(ctx, tenant, ops, manager, at.ID, it.No, true); err != nil {
			t.Fatal(err)
		}
	}
	if r, err = svc.Apply(ctx, tenant, ops, manager, at.ID, ticket.Update{Status: &closed}); err != nil || r.Status != "closed" {
		t.Fatalf("closed = %+v, %v", r, err)
	}
	if _, err := svc.Rollback(ctx, tenant, analyst, rbac.PermissionsOf([]rbac.Role{rbac.FinOpsAnalyst}), at.ID, "latency"); !errors.Is(err, ticket.ErrForbidden) {
		t.Fatalf("rollback without actions:implement must be refused: %v", err)
	}
	if r, err = svc.Rollback(ctx, tenant, ops, manager, at.ID, "latency went up"); err != nil || r.Status != "rolled_back" {
		t.Fatalf("rollback = %+v, %v", r, err)
	}
	var action string
	if err := db.InTenantTx(ctx, e.App, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT status FROM ct.actions WHERE action_id = '00000000-0000-0000-0000-0000000000a1'`).Scan(&action)
	}); err != nil || action != "rolled_back" {
		t.Fatalf("action = %q, %v", action, err)
	}
	// After the rollback a new ticket for the same action may be opened.
	if _, err := svc.Create(ctx, tenant, analyst, ticket.CreateInput{Title: "Redo", Priority: "p3",
		ActionID: "00000000-0000-0000-0000-0000000000a1"}); !errors.Is(err, ticket.ErrState) {
		t.Fatalf("a rolled back action is not approved any more: %v", err)
	}
}
