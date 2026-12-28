// Package demo fills a tenant that already has cost data with the workflow
// data a demonstration needs: users, cost centers and a mapping, an invoice
// and an adjustment, a closed and approved billing period, an approved
// budget, tickets and monthly reports.
//
// Every change goes through the same services as the API, so it is audited
// and maker-checker applies: a second administrator grants the approver role,
// and the approver approves the period close and the budget.
package demo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

// Person is a demo user. All addresses use example.com (RFC 2606).
type Person struct {
	Email string
	Name  string
	Roles []string
}

// People of the demo tenant.
var (
	Admin    = Person{Email: "avery.admin@example.com", Name: "Avery Admin", Roles: []string{"tenant_admin"}}
	Security = Person{Email: "sam.lee@example.com", Name: "Sam Lee", Roles: []string{"tenant_admin"}}
	Analyst  = Person{Email: "maria.nguyen@example.com", Name: "Maria Nguyen", Roles: []string{"finops_analyst", "operations"}}
	Approver = Person{Email: "david.tran@example.com", Name: "David Tran", Roles: []string{"approver"}}
)

// ErrSeeded is returned when the tenant already has the demo users.
var ErrSeeded = errors.New("demo: the tenant already has demo data")

// ErrNoCostData is returned when the period has no cost data to work with.
var ErrNoCostData = errors.New("demo: the billing period has no cost data; run the ingest pipeline first")

// costCenters are the demo cost centers with their GL accounts.
var costCenters = []chargeback.CostCenter{
	{ID: "ENG", Name: "Engineering", GLAccount: "6100", Active: true},
	{ID: "DATA", Name: "Data Platform", GLAccount: "6200", Active: true},
	{ID: "OPS", Name: "Operations", GLAccount: "6300", Active: true},
	{ID: "SALES", Name: "Sales", GLAccount: "6400", Active: true},
}

// Options of Seed.
type Options struct {
	Tenant tenancy.ID
	// Period is the billing period to close (first day of a month, UTC). It
	// must have ended; the default is the month before Now.
	Period time.Time
	Now    func() time.Time
	Logger *slog.Logger
}

// Result summarizes what Seed created.
type Result struct {
	Period      string   `json:"billing_period"`
	Users       []string `json:"users"`
	CostCenters int      `json:"cost_centers"`
	Mapped      int      `json:"mapped_accounts"`
	Unmapped    int      `json:"unmapped_accounts"`
	Version     int32    `json:"closed_version"`
	Budget      string   `json:"budget_version_id"`
	Tickets     []int64  `json:"tickets"`
	Reports     []string `json:"reports"`
}

// Seeder holds the services Seed uses.
type Seeder struct {
	Pool       *pgxpool.Pool
	Identity   *identity.Service
	Cost       *cost.Service
	Chargeback *chargeback.Service
	Budgets    *budget.Service
	Tickets    *ticket.Service
	Reports    *report.Service
}

// NewSeeder wires the services on pool the way cmd/api does.
func NewSeeder(pool *pgxpool.Pool, logger *slog.Logger) *Seeder {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ids := &identity.Service{Pool: pool}
	budgets := &budget.Service{Pool: pool, Identity: ids, Logger: logger}
	ids.RegisterKind(identity.KindBudgetVersion, budgets.ApprovalKind())
	optimizer := &optimize.Service{Pool: pool, Identity: ids}
	ids.RegisterKind(identity.KindOptimizationAction, optimizer.ApprovalKind())
	charges := &chargeback.Service{Pool: pool, Identity: ids}
	ids.RegisterKind(identity.KindPeriodVersion, charges.ApprovalKind())
	return &Seeder{
		Pool: pool, Identity: ids, Cost: &cost.Service{Pool: pool}, Chargeback: charges, Budgets: budgets,
		Tickets: &ticket.Service{Pool: pool, Actions: optimizer, Logger: logger}, Reports: &report.Service{Pool: pool},
	}
}

type member struct {
	Person
	actor identity.Actor
	perms map[rbac.Permission]bool
}

func (s *Seeder) member(p Person, userID, requestID string) member {
	roles := make([]rbac.Role, 0, len(p.Roles))
	for _, r := range p.Roles {
		roles = append(roles, rbac.Role(r))
	}
	return member{Person: p, actor: identity.Actor{UserID: userID, RequestID: requestID}, perms: rbac.PermissionsOf(roles)}
}

// Seed creates the demo data. It refuses a tenant that already has the demo
// users, so running it twice changes nothing.
func (s *Seeder) Seed(ctx context.Context, opts Options) (Result, error) {
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	period := opts.Period
	if period.IsZero() {
		period = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	}
	if period != time.Date(period.Year(), period.Month(), 1, 0, 0, 0, 0, time.UTC) || now.Before(period.AddDate(0, 1, 0)) {
		return Result{}, fmt.Errorf("demo: period %s must be a month that has ended", period.Format("2006-01"))
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	tenant := opts.Tenant
	req := "demo-seed-" + now.Format("20060102T150405")
	res := Result{Period: period.Format("2006-01")}

	users, err := s.Identity.ListUsers(ctx, tenant)
	if err != nil {
		return Result{}, err
	}
	for _, u := range users {
		if u.Email == Analyst.Email {
			return Result{}, ErrSeeded
		}
	}
	accounts, err := s.Cost.DimensionValues(ctx, tenant, "account", period, period.AddDate(0, 1, 0), 1000)
	if err != nil {
		return Result{}, err
	}
	if len(accounts) == 0 {
		return Result{}, ErrNoCostData
	}

	// People: the first administrator is bootstrapped by the operator; the
	// other users go through the normal flow, so the approver role needs the
	// second administrator's approval.
	adminID, err := identity.BootstrapAdmin(ctx, s.Pool, tenant, "operator:demo-seed", Admin.Email, Admin.Name)
	if err != nil {
		return Result{}, fmt.Errorf("demo: administrator: %w", err)
	}
	admin := s.member(Admin, adminID, req)
	securityID, err := identity.BootstrapAdmin(ctx, s.Pool, tenant, "operator:demo-seed", Security.Email, Security.Name)
	if err != nil {
		return Result{}, fmt.Errorf("demo: second administrator: %w", err)
	}
	security := s.member(Security, securityID, req)
	analystUser, _, err := s.Identity.CreateUser(ctx, tenant, admin.actor, Analyst.Email, Analyst.Name, Analyst.Roles)
	if err != nil {
		return Result{}, fmt.Errorf("demo: analyst: %w", err)
	}
	analyst := s.member(Analyst, analystUser.ID, req)
	approverUser, change, err := s.Identity.CreateUser(ctx, tenant, admin.actor, Approver.Email, Approver.Name, Approver.Roles)
	if err != nil {
		return Result{}, fmt.Errorf("demo: approver: %w", err)
	}
	if change.Approval != nil {
		if _, err := s.Identity.Decide(ctx, tenant, security.actor, security.perms, change.Approval.ID, true,
			"Finance approver for the demo"); err != nil {
			return Result{}, fmt.Errorf("demo: approve the approver role: %w", err)
		}
	}
	approver := s.member(Approver, approverUser.ID, req)
	res.Users = []string{Admin.Email, Security.Email, Analyst.Email, Approver.Email}
	logger.InfoContext(ctx, "demo users ready", slog.Any("users", res.Users))

	// Chargeback: cost centers, a mapping of most accounts (the rest stays
	// unallocated), an invoice that matches the mart and an adjustment.
	for _, c := range costCenters {
		if _, err := s.Chargeback.SaveCostCenter(ctx, tenant, analyst.actor, c); err != nil {
			return Result{}, fmt.Errorf("demo: cost center %s: %w", c.ID, err)
		}
	}
	res.CostCenters = len(costCenters)
	mapping := chargeback.Mapping{Dimension: chargeback.DefaultDimension}
	for i, a := range accounts {
		if i%6 == 5 {
			res.Unmapped++
			continue
		}
		mapping.Values = append(mapping.Values, chargeback.MappingValue{Value: a.Value, CostCenterID: costCenters[i%len(costCenters)].ID})
	}
	res.Mapped = len(mapping.Values)
	if err := s.Chargeback.SetMapping(ctx, tenant, analyst.actor, mapping); err != nil {
		return Result{}, fmt.Errorf("demo: mapping: %w", err)
	}
	detail, err := s.Chargeback.Period(ctx, tenant, period)
	if err != nil {
		return Result{}, err
	}
	for i, r := range detail.Reconciliation {
		inv := chargeback.Invoice{SourceID: r.SourceID, Period: res.Period, Currency: r.Currency, Amount: r.MartBilled,
			Ref: fmt.Sprintf("INV-%s-%03d", period.Format("2006-01"), i+1)}
		if err := s.Chargeback.SaveInvoice(ctx, tenant, analyst.actor, inv); err != nil {
			return Result{}, fmt.Errorf("demo: invoice: %w", err)
		}
	}
	credit, _ := money.Parse("-250.00")
	if _, err := s.Chargeback.AddAdjustment(ctx, tenant, analyst.actor, chargeback.Adjustment{
		Period: res.Period, CostCenterID: "SALES", Currency: currencyOf(detail), Amount: credit, Reason: "Enterprise support credit",
	}); err != nil {
		return Result{}, fmt.Errorf("demo: adjustment: %w", err)
	}
	version, approval, err := s.Chargeback.Request(ctx, tenant, analyst.actor, period, "close", "Monthly close", "")
	if err != nil {
		return Result{}, fmt.Errorf("demo: request the period close: %w", err)
	}
	if _, err := s.Identity.Decide(ctx, tenant, approver.actor, approver.perms, approval.ID, true, "Reconciled with the invoice"); err != nil {
		return Result{}, fmt.Errorf("demo: approve the period close: %w", err)
	}
	res.Version = version.Version
	logger.InfoContext(ctx, "demo period closed", slog.String("billing_period", res.Period), slog.Int("version", int(version.Version)))

	// Budget: the closed month and the two after it, by total and by the
	// three largest services, sized from the closed month so that one service
	// runs over budget.
	data, err := s.budgetFile(ctx, tenant, period)
	if err != nil {
		return Result{}, err
	}
	v, err := s.Budgets.Import(ctx, tenant, analyst.actor, budget.ImportInput{
		Name: "FY plan " + period.Format("2006"), Metric: "billed_cost", Currency: currencyOf(detail), Filename: "demo-budget.xlsx", Data: data,
	})
	if err != nil {
		return Result{}, fmt.Errorf("demo: budget import: %w", err)
	}
	budgetApproval, err := s.Budgets.Submit(ctx, tenant, analyst.actor, v.ID)
	if err != nil {
		return Result{}, fmt.Errorf("demo: budget submit: %w", err)
	}
	if _, err := s.Identity.Decide(ctx, tenant, approver.actor, approver.perms, budgetApproval.ID, true, "Within the annual plan"); err != nil {
		return Result{}, fmt.Errorf("demo: approve the budget: %w", err)
	}
	res.Budget = v.ID

	// Tickets: one in progress with a comment and a checked item, two open.
	for i, in := range []ticket.CreateInput{
		{Title: "Investigate S3 cost increase in data-platform", Description: "Storage cost rose 18% month over month; check lifecycle rules and replication.",
			Priority: "p1", AssigneeID: analyst.actor.UserID, Locale: "en"},
		{Title: "Rightsize idle EC2 instances in analytics", Priority: "p2", AssigneeID: analyst.actor.UserID, Locale: "en"},
		{Title: "Tag untagged resources for chargeback", Priority: "p3", Locale: "en"},
	} {
		tk, err := s.Tickets.Create(ctx, tenant, analyst.actor, in)
		if err != nil {
			return Result{}, fmt.Errorf("demo: ticket: %w", err)
		}
		if i == 0 {
			status := "in_progress"
			if _, err := s.Tickets.Apply(ctx, tenant, analyst.actor, analyst.perms, tk.ID, ticket.Update{
				Status: &status, Comment: "Lifecycle rule missing on the raw-events bucket; preparing a change.",
			}); err != nil {
				return Result{}, fmt.Errorf("demo: ticket update: %w", err)
			}
			if _, err := s.Tickets.SetItem(ctx, tenant, analyst.actor, analyst.perms, tk.ID, 1, true); err != nil {
				return Result{}, fmt.Errorf("demo: ticket checklist: %w", err)
			}
		}
		res.Tickets = append(res.Tickets, tk.No)
	}

	// Reports: the worker generates them from the queued jobs.
	for _, locale := range []string{"en", "vi"} {
		r, err := s.Reports.Request(ctx, tenant, analyst.actor, "monthly", period, nil, locale)
		if err != nil {
			return Result{}, fmt.Errorf("demo: report: %w", err)
		}
		res.Reports = append(res.Reports, r.ID)
	}
	logger.InfoContext(ctx, "demo data ready", slog.String("tenant_id", tenant.String()))
	return res, nil
}

// currencyOf returns the currency of the period's largest reconciliation
// line, USD when there is none.
func currencyOf(d chargeback.PeriodDetail) string {
	best, cur := money.Decimal{}, "USD"
	for _, r := range d.Reconciliation {
		if r.MartBilled.Cmp(best) > 0 {
			best, cur = r.MartBilled, r.Currency
		}
	}
	return cur
}

// budgetFile builds a budget import file from the billed cost of period: a
// total line and lines for the three largest services by usage (fees such as
// Savings Plans purchases are not services to budget).
func (s *Seeder) budgetFile(ctx context.Context, tenant tenancy.ID, period time.Time) ([]byte, error) {
	end := period.AddDate(0, 1, 0)
	all, err := s.Cost.Query(ctx, tenant, semantic.Query{Metric: "billed_cost", Start: period, End: end, Granularity: semantic.Total})
	if err != nil {
		return nil, err
	}
	r, err := s.Cost.Query(ctx, tenant, semantic.Query{Metric: "billed_cost", Start: period, End: end,
		Granularity: semantic.Total, GroupBy: []string{"service"}, Limit: 3,
		Filters: []semantic.Filter{{Dimension: "charge_category", Values: []string{"Usage"}}}})
	if err != nil {
		return nil, err
	}
	var total money.Decimal
	for _, v := range all.Totals {
		if v.Cmp(total) > 0 {
			total = v
		}
	}
	type line struct {
		dimension, value string
		amount           money.Decimal
	}
	var lines []line
	factors := []string{"0.92", "1.08", "1.15"} // the largest service runs over budget
	for _, sr := range r.Series {
		if sr.Other || len(lines) >= len(factors) {
			continue
		}
		f, _ := money.Parse(factors[len(lines)])
		lines = append(lines, line{"service", sr.Key[0], sr.Total.Mul(f).Round(0, money.HalfAwayFromZero)})
	}
	if total.Sign() <= 0 {
		return nil, ErrNoCostData
	}
	f, _ := money.Parse("1.04")
	lines = append([]line{{"total", "", total.Mul(f).Round(0, money.HalfAwayFromZero)}}, lines...)

	x := excelize.NewFile()
	defer func() { _ = x.Close() }()
	const sheet = "Budget"
	if err := x.SetSheetName("Sheet1", sheet); err != nil {
		return nil, err
	}
	row := 1
	set := func(values ...string) error {
		for c, v := range values {
			cell, _ := excelize.CoordinatesToCellName(c+1, row)
			if err := x.SetCellStr(sheet, cell, v); err != nil {
				return err
			}
		}
		row++
		return nil
	}
	if err := set("dimension", "value", "month", "amount", "thresholds"); err != nil {
		return nil, err
	}
	for m := 0; m < 3; m++ {
		month := period.AddDate(0, m, 0).Format("2006-01")
		for _, l := range lines {
			if err := set(l.dimension, l.value, month, l.amount.StringFixed(2, money.HalfAwayFromZero), "80,100"); err != nil {
				return nil, err
			}
		}
	}
	var buf bytes.Buffer
	if err := x.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
