package cost

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Commitment scopes of the mart (column commitment_scope).
const (
	ScopeCompute  = "compute"
	ScopeDatabase = "database"
)

// ScopeCoverage is the commitment coverage of one scope in one currency.
// Amounts compare the usage at its on-demand price (list cost), so covered
// and on-demand usage are measured on the same basis. Spot usage is not
// eligible and is left out.
type ScopeCoverage struct {
	// Provider is the data provider: each provider defines its own eligible
	// usage (ADR-0014), so providers are never added together.
	Provider string `json:"provider"`
	Scope    string `json:"scope"`
	Currency string `json:"currency"`
	// EligibleListCost is the on-demand price of the usage that commitments
	// can cover: covered plus on-demand.
	EligibleListCost money.Decimal `json:"eligible_list_cost"`
	// CoveredListCost is the on-demand price of the usage that a Savings Plan
	// or a reservation covered.
	CoveredListCost money.Decimal `json:"covered_list_cost"`
	// Coverage is CoveredListCost / EligibleListCost, rounded half away from
	// zero to four decimals; nil when nothing was eligible.
	Coverage *money.Decimal `json:"coverage,omitempty"`
	// OnDemandCost is the billed cost of the eligible usage that ran at
	// on-demand prices: the spend a commitment could have discounted.
	OnDemandCost money.Decimal `json:"on_demand_cost"`
}

// Coverage is the commitment coverage of one month.
type Coverage struct {
	Month  string          `json:"month"` // YYYY-MM
	Scopes []ScopeCoverage `json:"scopes"`
}

// CommitmentCoverage reports, for month (first day, UTC), how much of the
// compute and database usage that commitments can cover they covered.
func (s *Service) CommitmentCoverage(ctx context.Context, tenant tenancy.ID, month time.Time) (Coverage, error) {
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	return cached(ctx, s, tenant, "coverage|"+month.Format("2006-01"), func(ctx context.Context) (Coverage, error) {
		return s.coverage(ctx, tenant, month)
	})
}

func (s *Service) coverage(ctx context.Context, tenant tenancy.ID, month time.Time) (Coverage, error) {
	out := Coverage{Month: month.Format("2006-01"), Scopes: []ScopeCoverage{}}
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT provider, commitment_scope, currency,
       coalesce(sum(list_cost) FILTER (WHERE pricing_category IN ('Standard', 'Committed')), 0),
       coalesce(sum(list_cost) FILTER (WHERE pricing_category = 'Committed'), 0),
       coalesce(sum(billed_cost) FILTER (WHERE pricing_category = 'Standard'), 0)
FROM ct.mart_cost_daily
WHERE usage_date >= $1 AND usage_date < $2 AND commitment_scope <> ''
GROUP BY provider, commitment_scope, currency
ORDER BY provider, commitment_scope, currency`, month, month.AddDate(0, 1, 0))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c ScopeCoverage
			if err := rows.Scan(&c.Provider, &c.Scope, &c.Currency, &c.EligibleListCost, &c.CoveredListCost, &c.OnDemandCost); err != nil {
				return err
			}
			out.Scopes = append(out.Scopes, c)
		}
		return rows.Err()
	})
	if err != nil {
		return Coverage{}, fmt.Errorf("cost: coverage: %w", err)
	}
	for i := range out.Scopes {
		if err := out.Scopes[i].computeRatio(); err != nil {
			return Coverage{}, err
		}
	}
	return out, nil
}

func (c *ScopeCoverage) computeRatio() error {
	if c.EligibleListCost.Sign() <= 0 {
		c.Coverage = nil
		return nil
	}
	r, err := c.CoveredListCost.Div(c.EligibleListCost, 4, money.HalfAwayFromZero)
	if err != nil {
		return fmt.Errorf("cost: coverage of %s: %w", c.Scope, err)
	}
	c.Coverage = &r
	return nil
}
