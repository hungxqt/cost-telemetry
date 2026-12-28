package cost

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Point is the amount of one period of a series.
type Point struct {
	Period string        `json:"period"` // YYYY-MM-DD; the first day for months
	Amount money.Decimal `json:"amount"`
}

// Series is one group of a query result.
type Series struct {
	Key      []string      `json:"key"`   // values of the group_by dimensions
	Other    bool          `json:"other"` // sum of the groups beyond the limit
	Currency string        `json:"currency"`
	Total    money.Decimal `json:"total"`
	Points   []Point       `json:"points"`
}

// Result is the answer to a semantic query.
type Result struct {
	Query  semantic.Query           `json:"query"`
	Series []Series                 `json:"series"`
	Totals map[string]money.Decimal `json:"totals"` // by currency
}

// Service reads the cost mart of a tenant.
type Service struct {
	Pool *pgxpool.Pool
	// Cache, when set, keeps query results until the tenant's mart changes.
	Cache *Cache
}

// Query runs a semantic query in the tenant's context.
func (s *Service) Query(ctx context.Context, tenant tenancy.ID, q semantic.Query) (Result, error) {
	c, err := q.Compile()
	if err != nil {
		return Result{}, err
	}
	if err := q.Normalize(); err != nil {
		return Result{}, err
	}
	return cached(ctx, s, tenant, fmt.Sprintf("query|%s|%v", c.SQL, c.Args), func(ctx context.Context) (Result, error) {
		return s.query(ctx, tenant, q, c)
	})
}

func (s *Service) query(ctx context.Context, tenant tenancy.ID, q semantic.Query, c semantic.Compiled) (Result, error) {
	res := Result{Query: q, Totals: map[string]money.Decimal{}, Series: []Series{}}
	index := map[string]int{}
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, c.SQL, c.Args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				period           time.Time
				g1, g2, currency string
				amount           money.Decimal
				other            bool
			)
			if err := rows.Scan(&period, &g1, &g2, &currency, &amount, &other); err != nil {
				return err
			}
			key := groupKey(len(q.GroupBy), g1, g2)
			id := fmt.Sprintf("%s|%t|%q", currency, other, key)
			i, ok := index[id]
			if !ok {
				i = len(res.Series)
				index[id] = i
				res.Series = append(res.Series, Series{Key: key, Other: other, Currency: currency, Points: []Point{}})
			}
			sr := &res.Series[i]
			sr.Points = append(sr.Points, Point{Period: period.Format("2006-01-02"), Amount: amount})
			sr.Total = sr.Total.Add(amount)
			res.Totals[currency] = res.Totals[currency].Add(amount)
		}
		return rows.Err()
	})
	if err != nil {
		return Result{}, fmt.Errorf("cost: query: %w", err)
	}
	sort.SliceStable(res.Series, func(i, j int) bool {
		a, b := res.Series[i], res.Series[j]
		if a.Currency != b.Currency {
			return a.Currency < b.Currency
		}
		if a.Other != b.Other {
			return !a.Other
		}
		return a.Total.Cmp(b.Total) > 0
	})
	return res, nil
}

func groupKey(n int, g1, g2 string) []string {
	switch n {
	case 0:
		return []string{}
	case 1:
		return []string{g1}
	default:
		return []string{g1, g2}
	}
}

// Value is a dimension value with its billed cost in the range.
type Value struct {
	Value  string        `json:"value"`
	Amount money.Decimal `json:"amount"`
}

// DimensionValues lists the values of a dimension, most costly first.
func (s *Service) DimensionValues(ctx context.Context, tenant tenancy.ID, dimension string, start, end time.Time, limit int) ([]Value, error) {
	c, err := semantic.DimensionValuesSQL(dimension, start, end, limit)
	if err != nil {
		return nil, err
	}
	return cached(ctx, s, tenant, fmt.Sprintf("values|%s|%v", c.SQL, c.Args), func(ctx context.Context) ([]Value, error) {
		return s.dimensionValues(ctx, tenant, c)
	})
}

func (s *Service) dimensionValues(ctx context.Context, tenant tenancy.ID, c semantic.Compiled) ([]Value, error) {
	out := []Value{}
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, c.SQL, c.Args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v Value
			if err := rows.Scan(&v.Value, &v.Amount); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

// Item is a named amount in an overview ranking.
type Item struct {
	Key    string        `json:"key"`
	Label  string        `json:"label,omitempty"`
	Amount money.Decimal `json:"amount"`
}

// Freshness describes how current the mart is.
type Freshness struct {
	LastRunID       string     `json:"last_run_id,omitempty"`
	LastRunStatus   string     `json:"last_run_status,omitempty"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastSuccessAt   *time.Time `json:"last_success_at,omitempty"`
	DataThroughDate string     `json:"data_through_date,omitempty"` // latest usage date in the mart
}

// ReconciliationItem is the latest check of one billing period.
type ReconciliationItem struct {
	SourceID        string         `json:"source_id"`
	BillingPeriod   string         `json:"billing_period"`
	Currency        string         `json:"currency"`
	Reference       string         `json:"reference"`
	ReferenceAmount money.Decimal  `json:"reference_amount"`
	MartAmount      money.Decimal  `json:"mart_amount"`
	DifferenceRatio *money.Decimal `json:"difference_ratio,omitempty"`
	WithinTolerance bool           `json:"within_tolerance"`
	Assurance       string         `json:"assurance"`
	Reconciled      bool           `json:"reconciled"` // within tolerance of an independent reference
	CostBasis       string         `json:"cost_basis"`
	PeriodBasis     string         `json:"period_basis"`
	CheckedAt       time.Time      `json:"checked_at"`
}

// Overview is the content of the overview screen for one month.
type Overview struct {
	Month                   string               `json:"month"`    // YYYY-MM
	Provider                string               `json:"provider"` // "" for every provider
	Metric                  string               `json:"metric"`
	Currency                string               `json:"currency"`
	Currencies              []string             `json:"currencies"`
	MonthToDate             money.Decimal        `json:"month_to_date"`
	PreviousMonthSamePeriod money.Decimal        `json:"previous_month_same_period"`
	PreviousMonth           money.Decimal        `json:"previous_month"`
	Daily                   []Point              `json:"daily"`
	TopServices             []Item               `json:"top_services"`
	TopAccounts             []Item               `json:"top_accounts"`
	ByChargeCategory        []Item               `json:"by_charge_category"`
	ByProvider              []Item               `json:"by_provider"`
	ByServiceCategory       []Item               `json:"by_service_category"`
	Freshness               Freshness            `json:"freshness"`
	Reconciliation          []ReconciliationItem `json:"reconciliation"`
}

// ErrNoData is returned when the mart has no rows for the requested month.
var ErrNoData = errors.New("cost: no cost data for the month")

// Overview builds the overview of month (first day, UTC) for metric. When
// currency is empty, the currency with the largest amount is used: amounts
// of different currencies are never added. provider limits it to one data
// provider; "" covers every provider of the chosen currency.
func (s *Service) Overview(ctx context.Context, tenant tenancy.ID, month time.Time, metric, currency, provider string) (Overview, error) {
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	key := fmt.Sprintf("overview|%s|%s|%s|%s", month.Format("2006-01"), metric, currency, provider)
	return cached(ctx, s, tenant, key, func(ctx context.Context) (Overview, error) {
		return s.overview(ctx, tenant, month, metric, currency, provider)
	})
}

func (s *Service) overview(ctx context.Context, tenant tenancy.ID, month time.Time, metric, currency, provider string) (Overview, error) {
	next := month.AddDate(0, 1, 0)
	prev := month.AddDate(0, -1, 0)
	ov := Overview{Month: month.Format("2006-01"), Provider: provider, Metric: metric, Daily: []Point{}, TopServices: []Item{},
		TopAccounts: []Item{}, ByChargeCategory: []Item{}, ByProvider: []Item{}, ByServiceCategory: []Item{},
		Reconciliation: []ReconciliationItem{}, Currencies: []string{}}
	var filters []semantic.Filter
	if provider != "" {
		filters = []semantic.Filter{{Dimension: "provider", Values: []string{provider}}}
	}

	// The parts are independent queries; running them at the same time keeps
	// the latency of the overview close to that of its slowest query.
	var (
		daily, prevRes, services, accounts, categories, providers, svcCats Result
		wg                                                                 sync.WaitGroup
		mu                                                                 sync.Mutex
		firstErr                                                           error
	)
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	query := func(out *Result, q semantic.Query) {
		run(func() error {
			r, err := s.Query(ctx, tenant, q)
			*out = r
			return err
		})
	}
	query(&daily, semantic.Query{Metric: metric, Start: month, End: next, Granularity: semantic.Day, Filters: filters})
	query(&prevRes, semantic.Query{Metric: metric, Start: prev, End: month, Granularity: semantic.Day, Filters: filters})
	for _, x := range []struct {
		out   *Result
		dim   string
		limit int
	}{{&services, "service", 5}, {&accounts, "account", 5}, {&categories, "charge_category", 10},
		{&providers, "provider", 10}, {&svcCats, "service_category", 10}} {
		query(x.out, semantic.Query{Metric: metric, Start: month, End: next, Granularity: semantic.Total, GroupBy: []string{x.dim},
			Limit: x.limit, Filters: filters})
	}
	run(func() (err error) {
		ov.Freshness, err = s.Freshness(ctx, tenant)
		return err
	})
	run(func() (err error) {
		ov.Reconciliation, err = s.Reconciliation(ctx, tenant, month.AddDate(0, -12, 0))
		return err
	})
	wg.Wait()
	if firstErr != nil {
		return Overview{}, firstErr
	}

	ov.Metric = daily.Query.Metric
	for c := range daily.Totals {
		ov.Currencies = append(ov.Currencies, c)
	}
	sort.Slice(ov.Currencies, func(i, j int) bool {
		return daily.Totals[ov.Currencies[i]].Cmp(daily.Totals[ov.Currencies[j]]) > 0
	})
	if len(ov.Currencies) == 0 {
		return Overview{}, ErrNoData
	}
	if currency == "" {
		currency = ov.Currencies[0]
	}
	ov.Currency = currency
	var lastDay time.Time
	for _, sr := range daily.Series {
		if sr.Currency != currency {
			continue
		}
		ov.Daily = sr.Points
		ov.MonthToDate = sr.Total
		if n := len(sr.Points); n > 0 {
			lastDay, _ = time.Parse("2006-01-02", sr.Points[n-1].Period)
		}
	}
	for _, sr := range prevRes.Series {
		if sr.Currency != currency {
			continue
		}
		ov.PreviousMonth = sr.Total
		for _, p := range sr.Points {
			d, _ := time.Parse("2006-01-02", p.Period)
			if !lastDay.IsZero() && d.Day() <= lastDay.Day() {
				ov.PreviousMonthSamePeriod = ov.PreviousMonthSamePeriod.Add(p.Amount)
			}
		}
	}
	ranking := func(r Result) []Item {
		items := []Item{}
		for _, sr := range r.Series {
			if sr.Currency != currency {
				continue
			}
			key := sr.Key[0]
			if sr.Other {
				key = "other"
			}
			items = append(items, Item{Key: key, Amount: sr.Total})
		}
		return items
	}
	ov.TopServices, ov.TopAccounts, ov.ByChargeCategory = ranking(services), ranking(accounts), ranking(categories)
	ov.ByProvider, ov.ByServiceCategory = ranking(providers), ranking(svcCats)
	if err := s.accountNames(ctx, tenant, month, next, ov.TopAccounts); err != nil {
		return Overview{}, err
	}
	return ov, nil
}
func (s *Service) accountNames(ctx context.Context, tenant tenancy.ID, start, end time.Time, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	key := fmt.Sprintf("names|%s|%s", start.Format("2006-01-02"), end.Format("2006-01-02"))
	names, err := cached(ctx, s, tenant, key, func(ctx context.Context) (map[string]string, error) {
		names := map[string]string{}
		err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT DISTINCT ON (sub_account_id) sub_account_id, sub_account_name
FROM ct.mart_cost_daily WHERE usage_date >= $1 AND usage_date < $2 AND sub_account_name <> ''
ORDER BY sub_account_id, usage_date DESC`, start, end)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, name string
				if err := rows.Scan(&id, &name); err != nil {
					return err
				}
				names[id] = name
			}
			return rows.Err()
		})
		return names, err
	})
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Label = names[items[i].Key]
	}
	return nil
}

// Freshness reports the latest runs and the latest usage date in the mart.
func (s *Service) Freshness(ctx context.Context, tenant tenancy.ID) (Freshness, error) {
	var f Freshness
	err := db.InTenantTx(ctx, s.Pool, tenant, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		runs, err := q.ListIngestRuns(ctx, 1)
		if err != nil {
			return err
		}
		if len(runs) == 1 {
			f.LastRunID, f.LastRunStatus = runs[0].RunID, runs[0].Status
			started := runs[0].StartedAt
			f.LastRunAt = &started
		}
		ok, err := q.LatestSucceededIngestRun(ctx)
		switch {
		case err == nil:
			f.LastSuccessAt = ok.FinishedAt
		case !db.IsNotFound(err):
			return err
		}
		var through *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(usage_date) FROM ct.mart_cost_daily`).Scan(&through); err != nil {
			return err
		}
		if through != nil {
			f.DataThroughDate = through.Format("2006-01-02")
		}
		return nil
	})
	return f, err
}

// Reconciliation lists reconciliation results from billing period from.
func (s *Service) Reconciliation(ctx context.Context, tenant tenancy.ID, from time.Time) ([]ReconciliationItem, error) {
	out := []ReconciliationItem{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListReconciliation(ctx, from)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, ReconciliationItem{
				SourceID: r.SourceID, BillingPeriod: r.BillingPeriod.Format("2006-01"), Currency: r.Currency,
				Reference: r.Reference, ReferenceAmount: r.ReferenceAmount, MartAmount: r.MartAmount,
				DifferenceRatio: r.DifferenceRatio, WithinTolerance: r.WithinTolerance, CheckedAt: r.CheckedAt,
				Assurance: r.Assurance, Reconciled: r.WithinTolerance && Reconciled(r.Assurance, ReconPassed),
				CostBasis: r.CostBasis, PeriodBasis: r.PeriodBasis,
			})
		}
		return nil
	})
	return out, err
}
