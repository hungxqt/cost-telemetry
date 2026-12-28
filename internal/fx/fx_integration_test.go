//go:build integration

package fx_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/fx"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

func dec(t *testing.T, s string) money.Decimal {
	t.Helper()
	d, err := money.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRateSetsAreImmutableVersionedAndConvertExactly(t *testing.T) {
	e := dbtest.New(t)
	ctx := context.Background()
	tenant := e.Tenant(t, "acme")
	other := e.Tenant(t, "other")
	svc := &fx.Service{Pool: e.App, Cost: &cost.Service{Pool: e.App}}
	actor := fx.Actor{Type: audit.ActorOperator, ID: "finance"}
	in := fx.CreateInput{Name: "treasury", EffectiveDate: "2027-03-31", Source: "treasury month-end publication",
		Rates: []fx.Rate{{From: "EUR", To: "USD", Rate: dec(t, "1.0825")}}}
	v1, err := svc.Create(ctx, tenant, actor, in)
	if err != nil || v1.Version != 1 {
		t.Fatalf("v1: %+v, %v", v1, err)
	}
	// A correction is a new version; the first one stays as it was.
	in.Rates = []fx.Rate{{From: "EUR", To: "USD", Rate: dec(t, "1.0830")}}
	v2, err := svc.Create(ctx, tenant, actor, in)
	if err != nil || v2.Version != 2 {
		t.Fatalf("v2: %+v, %v", v2, err)
	}
	got, err := svc.Get(ctx, tenant, v1.ID)
	if err != nil || len(got.Rates) != 1 || got.Rates[0].Rate.String() != "1.0825" {
		t.Fatalf("v1 after correction: %+v, %v", got, err)
	}
	// The application role can neither change nor delete rates.
	for _, stmt := range []string{`UPDATE ct.fx_rates SET rate = 2`, `DELETE FROM ct.fx_rates`, `UPDATE ct.fx_rate_sets SET source = 'x'`} {
		err := db.InTenantTx(ctx, e.App, tenant, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", stmt, err)
		}
	}
	// Other tenants see none of it.
	if _, err := svc.Get(ctx, other, v1.ID); !errors.Is(err, fx.ErrNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
	if sets, err := svc.List(ctx, other); err != nil || len(sets) != 0 {
		t.Fatalf("other tenant list: %+v, %v", sets, err)
	}

	dbtest.ExecInTenant(t, e.Owner, tenant,
		`INSERT INTO ct.data_sources (source_id, kind, display_name, export_uri, external_id)
		 VALUES ('payer', 'aws_cur2', 'Payer', 'file:///exports/payer', 'external-id-0123456789')`,
		`INSERT INTO ct.mart_cost_daily (source_id, billing_period, usage_date, billing_account_id, sub_account_id, sub_account_name,
		     service_code, service_name, region_id, charge_category, usage_type, pricing_category, commitment_scope, currency,
		     billed_cost, effective_cost, list_cost, line_items, run_id)
		 VALUES ('payer', '2027-03-01', '2027-03-10', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'u', 'Standard', '', 'USD', 1000.0000000001, 1, 1, 1, 'run-1'),
		        ('payer', '2027-03-01', '2027-03-11', '9', '1', 'a', 'AmazonEC2', 'EC2', 'r', 'Usage', 'u', 'Standard', '', 'EUR', 200.10, 1, 1, 1, 'run-1')`)
	c, err := svc.Convert(ctx, tenant, fx.ConvertInput{Month: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Metric: "billed_cost",
		To: "USD", RateSetID: v2.ID})
	if err != nil {
		t.Fatal(err)
	}
	// 1000.0000000001 + 200.10 × 1.0830 = 1216.7083000001.
	if !c.Complete || c.Total.String() != "1216.7083000001" || len(c.Lines) != 2 || c.RateSet.Version != 2 {
		t.Fatalf("conversion %+v", c)
	}
	for _, l := range c.Lines {
		if l.Currency == "EUR" && l.Amount.String() != "200.1" {
			t.Errorf("EUR original %s", l.Amount)
		}
	}
	// No rate to JPY: nothing is converted and both currencies are listed.
	c, err = svc.Convert(ctx, tenant, fx.ConvertInput{Month: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), To: "JPY", RateSetID: v2.ID})
	if err != nil || c.Complete || len(c.Missing) != 2 || !c.Total.IsZero() {
		t.Fatalf("JPY conversion %+v, %v", c, err)
	}
}
