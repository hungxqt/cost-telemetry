// Package fx holds exchange rates that a tenant supplies and converts cost
// totals with them on request (ADR-0014, D2).
//
// Amounts in different currencies are never added by default. A conversion
// names one immutable rate set (source, effective date, version); it keeps
// every original amount next to the converted one, applies only direct rates
// (no inverse or cross rates, which would round), and lists the currencies
// that the set cannot convert instead of dropping them. Stored amounts never
// change: a correction of rates is a new version of the set.
package fx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to callers.
var (
	ErrInvalid  = errors.New("fx: invalid request")
	ErrNotFound = errors.New("fx: rate set not found")
)

// MaxRates bounds the rates of one set.
const MaxRates = 200

// Rate converts one unit of From into Rate units of To.
type Rate struct {
	From string        `json:"from_currency"`
	To   string        `json:"to_currency"`
	Rate money.Decimal `json:"rate"`
}

// RateSet is an immutable set of rates.
type RateSet struct {
	ID            string    `json:"rate_set_id"`
	Name          string    `json:"name"`
	EffectiveDate string    `json:"effective_date"` // YYYY-MM-DD
	Version       int       `json:"version"`
	Source        string    `json:"source"`
	Note          string    `json:"note,omitempty"`
	CreatedBy     *string   `json:"created_by,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	Rates         []Rate    `json:"rates,omitempty"`
}

func fromRow(r dbgen.CtFxRateSet) RateSet {
	return RateSet{ID: r.RateSetID, Name: r.Name, EffectiveDate: r.EffectiveDate.Format(time.DateOnly), Version: int(r.Version),
		Source: r.Source, Note: r.Note, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt}
}

// CreateInput is a new rate set. Creating a set with the name and effective
// date of an existing one makes its next version.
type CreateInput struct {
	Name          string `json:"name"`
	EffectiveDate string `json:"effective_date"`
	Source        string `json:"source"`
	Note          string `json:"note"`
	Rates         []Rate `json:"rates"`
}

var (
	namePattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate checks the input and returns the effective date.
func (in *CreateInput) Validate() (time.Time, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !namePattern.MatchString(in.Name) {
		return time.Time{}, invalid("name must be 1 to 64 lower-case letters, digits, '.', '_' or '-'")
	}
	day, err := time.Parse(time.DateOnly, in.EffectiveDate)
	if err != nil {
		return time.Time{}, invalid("effective_date must be YYYY-MM-DD")
	}
	in.Source = strings.TrimSpace(in.Source)
	if len(in.Source) < 2 || len(in.Source) > 200 {
		return time.Time{}, invalid("source must say where the rates come from (2 to 200 characters)")
	}
	if len(in.Note) > 1000 {
		return time.Time{}, invalid("note must have at most 1000 characters")
	}
	if len(in.Rates) == 0 || len(in.Rates) > MaxRates {
		return time.Time{}, invalid("a rate set has 1 to %d rates", MaxRates)
	}
	seen := map[string]bool{}
	for i, r := range in.Rates {
		r.From, r.To = strings.ToUpper(strings.TrimSpace(r.From)), strings.ToUpper(strings.TrimSpace(r.To))
		if !currencyPattern.MatchString(r.From) || !currencyPattern.MatchString(r.To) || r.From == r.To {
			return time.Time{}, invalid("rate %d: currencies must be two different ISO 4217 codes", i+1)
		}
		if r.Rate.Sign() <= 0 {
			return time.Time{}, invalid("rate %d: the rate must be positive", i+1)
		}
		if r.Rate.Round(18, money.HalfEven).Cmp(r.Rate) != 0 {
			return time.Time{}, invalid("rate %d: at most 18 decimal places", i+1)
		}
		if r.Rate.Cmp(money.FromInt(1_000_000_000)) >= 0 {
			return time.Time{}, invalid("rate %d: the rate is too large", i+1)
		}
		key := r.From + r.To
		if seen[key] {
			return time.Time{}, invalid("rate %d: %s to %s appears twice", i+1, r.From, r.To)
		}
		seen[key] = true
		in.Rates[i] = r
	}
	return day, nil
}

// Actor is who creates a rate set.
type Actor struct {
	Type      string // audit.ActorUser or audit.ActorOperator
	ID        string
	RequestID string
}

// Service manages rate sets and conversions.
type Service struct {
	Pool *pgxpool.Pool
	Cost *cost.Service
}

// Create stores a new rate set, or the next version of an existing one.
func (s *Service) Create(ctx context.Context, tenant tenancy.ID, actor Actor, in CreateInput) (RateSet, error) {
	day, err := in.Validate()
	if err != nil {
		return RateSet{}, err
	}
	var out RateSet
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		version, err := q.NextFXRateSetVersion(ctx, dbgen.NextFXRateSetVersionParams{Name: in.Name, EffectiveDate: day})
		if err != nil {
			return err
		}
		var by *string
		if actor.Type == audit.ActorUser && actor.ID != "" {
			id := actor.ID
			by = &id
		}
		row, err := q.CreateFXRateSet(ctx, dbgen.CreateFXRateSetParams{Name: in.Name, EffectiveDate: day, Version: version,
			Source: in.Source, Note: in.Note, CreatedBy: by})
		if db.IsUniqueViolation(err) {
			return invalid("another version of %s for %s was created at the same time; try again", in.Name, in.EffectiveDate)
		}
		if err != nil {
			return err
		}
		out = fromRow(row)
		for _, r := range in.Rates {
			if err := q.CreateFXRate(ctx, dbgen.CreateFXRateParams{RateSetID: row.RateSetID, FromCurrency: r.From,
				ToCurrency: r.To, Rate: r.Rate}); err != nil {
				return err
			}
		}
		out.Rates = in.Rates
		t := actor.Type
		if t == "" {
			t = audit.ActorUser
		}
		return audit.Record(ctx, q, audit.Event{ActorType: t, ActorID: actor.ID, Action: "fx_rate_set.created",
			TargetType: "fx_rate_set", TargetID: row.RateSetID, RequestID: actor.RequestID, Details: map[string]any{
				"name": in.Name, "effective_date": in.EffectiveDate, "version": version, "source": in.Source, "rates": len(in.Rates),
			}})
	})
	return out, err
}

// List returns the latest rate sets, newest effective date first, without
// their rates.
func (s *Service) List(ctx context.Context, tenant tenancy.ID) ([]RateSet, error) {
	out := []RateSet{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListFXRateSets(ctx, 200)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, fromRow(r))
		}
		return nil
	})
	return out, err
}

// Get returns a rate set with its rates.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID, id string) (RateSet, error) {
	var out RateSet
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		out, err = get(ctx, q, id)
		return err
	})
	return out, err
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func get(ctx context.Context, q *dbgen.Queries, id string) (RateSet, error) {
	if !uuidPattern.MatchString(id) {
		return RateSet{}, ErrNotFound
	}
	row, err := q.GetFXRateSet(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return RateSet{}, ErrNotFound
	}
	if err != nil {
		return RateSet{}, err
	}
	out := fromRow(row)
	rates, err := q.ListFXRates(ctx, id)
	if err != nil {
		return RateSet{}, err
	}
	out.Rates = make([]Rate, 0, len(rates))
	for _, r := range rates {
		out.Rates = append(out.Rates, Rate{From: r.FromCurrency, To: r.ToCurrency, Rate: r.Rate})
	}
	return out, nil
}

// ConvertInput selects the costs to convert.
type ConvertInput struct {
	Month     time.Time // first day of the month
	Metric    string
	Provider  string // "" for every provider
	To        string
	RateSetID string
}

// Line is the total of one original currency.
type Line struct {
	Currency  string         `json:"currency"`
	Amount    money.Decimal  `json:"amount"`              // original, never changed
	Rate      *money.Decimal `json:"rate,omitempty"`      // nil when the set has no rate
	Converted *money.Decimal `json:"converted,omitempty"` // Amount × Rate, exact
}

// Conversion is a month's cost converted into one currency.
type Conversion struct {
	Month    string        `json:"month"`
	Metric   string        `json:"metric"`
	Provider string        `json:"provider"`
	To       string        `json:"to_currency"`
	RateSet  RateSet       `json:"rate_set"`
	Lines    []Line        `json:"lines"`
	Missing  []string      `json:"missing"`  // currencies without a rate to To
	Total    money.Decimal `json:"total"`    // sum of the converted lines
	Complete bool          `json:"complete"` // false when a currency is missing
}

// Convert converts the month's totals with one rate set.
func (s *Service) Convert(ctx context.Context, tenant tenancy.ID, in ConvertInput) (Conversion, error) {
	in.To = strings.ToUpper(strings.TrimSpace(in.To))
	if !currencyPattern.MatchString(in.To) {
		return Conversion{}, invalid("to must be an ISO 4217 currency code")
	}
	var set RateSet
	if err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		set, err = get(ctx, q, in.RateSetID)
		return err
	}); err != nil {
		return Conversion{}, err
	}
	month := time.Date(in.Month.Year(), in.Month.Month(), 1, 0, 0, 0, 0, time.UTC)
	q := semantic.Query{Metric: in.Metric, Start: month, End: month.AddDate(0, 1, 0), Granularity: semantic.Total}
	if in.Provider != "" {
		q.Filters = []semantic.Filter{{Dimension: "provider", Values: []string{in.Provider}}}
	}
	res, err := s.Cost.Query(ctx, tenant, q)
	if err != nil {
		return Conversion{}, err
	}
	return convert(month, res.Query.Metric, in.Provider, in.To, set, res.Totals), nil
}

func convert(month time.Time, metric, prov, to string, set RateSet, totals map[string]money.Decimal) Conversion {
	rates := map[string]money.Decimal{}
	for _, r := range set.Rates {
		if r.To == to {
			rates[r.From] = r.Rate
		}
	}
	out := Conversion{Month: month.Format("2006-01"), Metric: metric, Provider: prov, To: to, Lines: []Line{}, Missing: []string{},
		Complete: true}
	set.Rates = nil
	out.RateSet = set
	currencies := make([]string, 0, len(totals))
	for c := range totals {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	for _, c := range currencies {
		l := Line{Currency: c, Amount: totals[c]}
		rate, ok := rates[c]
		if c == to {
			rate, ok = money.FromInt(1), true
		}
		if ok {
			v := l.Amount.Mul(rate)
			l.Rate, l.Converted = &rate, &v
			out.Total = out.Total.Add(v)
		} else {
			out.Missing = append(out.Missing, c)
			out.Complete = false
		}
		out.Lines = append(out.Lines, l)
	}
	return out
}
