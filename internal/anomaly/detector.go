package anomaly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ce "github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Sources of anomalies.
const (
	SourceRule = "rule"
	SourceCAD  = "aws_cad"
)

// CADAPI is the subset of the Cost Explorer client used for Cost Anomaly Detection.
type CADAPI interface {
	GetAnomalies(ctx context.Context, in *ce.GetAnomaliesInput, opts ...func(*ce.Options)) (*ce.GetAnomaliesOutput, error)
}

// Detector runs after the mart of a pipeline run is built.
type Detector struct {
	Pool *pgxpool.Pool
	// CAD returns the Cost Anomaly Detection client of a data source, or nil
	// to skip the source (for example file:// sources in local development).
	CAD    func(ctx context.Context, tenant tenancy.ID, src dbgen.CtDataSource) (CADAPI, error)
	Logger *slog.Logger
	// EvaluateDays is the number of latest complete days re-evaluated by each
	// run, because late cost data can still change them; default 3.
	EvaluateDays int
	// CADLookbackDays is how far back Cost Anomaly Detection is read; default 14.
	CADLookbackDays int
	Now             func() time.Time
}

// Name implements the pipeline's analyzer.
func (d *Detector) Name() string { return "anomaly" }

func (d *Detector) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// Analyze evaluates the rules and imports Cost Anomaly Detection. Errors from
// Cost Explorer are warnings; database errors fail the step.
func (d *Detector) Analyze(ctx context.Context, tenant tenancy.ID, runID string, sources []dbgen.CtDataSource) ([]string, error) {
	n, err := d.EvaluateRules(ctx, tenant)
	if err != nil {
		return nil, fmt.Errorf("anomaly rules: %w", err)
	}
	var warnings []string
	if d.CAD != nil {
		for _, src := range sources {
			client, err := d.CAD(ctx, tenant, src)
			if err == nil && client != nil {
				var m int
				m, err = d.ImportCAD(ctx, tenant, client)
				n += m
			}
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("source %s: cost anomaly detection: %v", src.SourceID, err))
			}
		}
	}
	if d.Logger != nil {
		d.Logger.InfoContext(ctx, "anomalies evaluated", slog.String("tenant_id", tenant.String()),
			slog.String("run_id", runID), slog.Int("new_anomalies", n))
	}
	return warnings, nil
}

// LoadRules returns the tenant's rules, or the defaults when it has none.
func LoadRules(ctx context.Context, q *dbgen.Queries) ([]Rule, error) {
	rows, err := q.ListAnomalyRules(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return DefaultRules(), nil
	}
	out := make([]Rule, 0, len(rows))
	for _, r := range rows {
		out = append(out, Rule{ID: r.RuleID, Dimension: r.Dimension, Metric: r.Metric, BaselineDays: int(r.BaselineDays),
			MinIncreasePercent: r.MinIncreasePercent, MinIncreaseAmount: r.MinIncreaseAmount,
			CriticalAmount: r.CriticalAmount, Enabled: r.Enabled})
	}
	return out, nil
}

var usageOnly = semantic.Filter{Dimension: "charge_category", Values: []string{"Usage"}}

// EvaluateRules evaluates every enabled rule on the latest complete days and
// returns the number of new anomalies. The latest usage date in the mart is
// treated as incomplete and skipped.
func (d *Detector) EvaluateRules(ctx context.Context, tenant tenancy.ID) (int, error) {
	evalDays := d.EvaluateDays
	if evalDays <= 0 {
		evalDays = 3
	}
	created := 0
	err := db.InTenantTx(ctx, d.Pool, tenant, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		rules, err := LoadRules(ctx, q)
		if err != nil {
			return err
		}
		// Each provider is evaluated on its own days: exports arrive at
		// different times, so the latest day of one provider says nothing
		// about another. The latest day of a provider is incomplete.
		latest, err := latestUsageDays(ctx, tx)
		if err != nil {
			return err
		}
		for _, pl := range latest {
			to := pl.day.AddDate(0, 0, -1)
			from := to.AddDate(0, 0, -(evalDays - 1))
			byProvider := semantic.Filter{Dimension: "provider", Values: []string{pl.provider}}
			for _, rule := range rules {
				if !rule.Enabled {
					continue
				}
				points, err := readPoints(ctx, tx, rule.Metric, rule.Dimension, from.AddDate(0, 0, -rule.BaselineDays), to,
					[]semantic.Filter{usageOnly, byProvider})
				if err != nil {
					return err
				}
				if !enoughHistory(points, from.AddDate(0, 0, -rule.BaselineDays), from) {
					continue
				}
				for _, f := range Detect(rule, points, from, to) {
					contrib, err := d.contributors(ctx, tx, f, byProvider)
					if err != nil {
						return err
					}
					isNew, err := record(ctx, q, recordInput{
						Source: SourceRule, Key: rule.ID, Provider: pl.provider, Dimension: rule.Dimension, Value: f.Value, Date: f.Date,
						Currency: f.Currency, Metric: rule.Metric, Expected: f.Expected, Actual: f.Actual, Impact: f.Impact,
						Percent: f.ImpactPercent, Severity: f.Severity, Contributors: contrib,
					})
					if err != nil {
						return err
					}
					if isNew {
						created++
					}
				}
			}
		}
		return nil
	})
	return created, err
}

func readPoints(ctx context.Context, tx pgx.Tx, metric, dimension string, from, to time.Time, filters []semantic.Filter) ([]Point, error) {
	c, err := semantic.SeriesSQL(metric, dimension, semantic.Day, from, to.AddDate(0, 0, 1), filters)
	if err != nil {
		return nil, err
	}
	rows, err := cost.ReadSeries(ctx, tx, c)
	if err != nil {
		return nil, err
	}
	out := make([]Point, 0, len(rows))
	for _, r := range rows {
		out = append(out, Point{Date: r.Period, Value: r.Value, Currency: r.Currency, Amount: r.Amount})
	}
	return out, nil
}

func (d *Detector) contributors(ctx context.Context, tx pgx.Tx, f Finding, extra ...semantic.Filter) ([]Contributor, error) {
	dim := contributorDimension(f.Rule.Dimension)
	filters := append([]semantic.Filter{usageOnly}, extra...)
	if f.Rule.Dimension != "" {
		filters = append(filters, semantic.Filter{Dimension: f.Rule.Dimension, Values: []string{f.Value}})
	}
	points, err := readPoints(ctx, tx, f.Rule.Metric, dim, f.Date.AddDate(0, 0, -f.Rule.BaselineDays), f.Date, filters)
	if err != nil {
		return nil, err
	}
	return Contributors(dim, points, f.Date, f.Rule.BaselineDays, f.Currency, 5), nil
}

type recordInput struct {
	Source, Key, Provider    string
	Dimension, Value         string
	Date                     time.Time
	Currency, Metric         string
	Expected, Actual, Impact money.Decimal
	Percent                  *money.Decimal
	Severity                 string
	Contributors             []Contributor
}

// record inserts a new anomaly, or updates the measures of a known one. It
// emits anomaly.detected for a new anomaly and when an open one escalates
// from warning to critical. It reports whether the anomaly is new.
func record(ctx context.Context, q *dbgen.Queries, in recordInput) (bool, error) {
	if in.Contributors == nil {
		in.Contributors = []Contributor{}
	}
	contrib, err := json.Marshal(in.Contributors)
	if err != nil {
		return false, err
	}
	expected, actual, impact := in.Expected.Round(10, money.HalfEven), in.Actual.Round(10, money.HalfEven), in.Impact.Round(10, money.HalfEven)
	var pct *money.Decimal
	if in.Percent != nil {
		p := in.Percent.Round(4, money.HalfEven)
		pct = &p
	}
	if in.Provider == "" {
		in.Provider = "aws"
	}
	existing, err := q.GetAnomalyByKey(ctx, dbgen.GetAnomalyByKeyParams{Source: in.Source, SourceKey: in.Key, Provider: in.Provider,
		DimensionValue: in.Value, UsageDate: in.Date, Currency: in.Currency})
	var id string
	escalated := false
	switch {
	case err == nil:
		id = existing.AnomalyID
		severity := in.Severity
		if existing.Severity == SeverityCritical {
			severity = SeverityCritical // never downgrade what was already reported
		}
		escalated = existing.Severity == SeverityWarning && severity == SeverityCritical && existing.Status == "open"
		in.Severity = severity
		if err := q.UpdateAnomalyMeasure(ctx, dbgen.UpdateAnomalyMeasureParams{AnomalyID: id, ExpectedAmount: expected,
			ActualAmount: actual, ImpactAmount: impact, ImpactPercent: pct, Severity: severity, Contributors: contrib}); err != nil {
			return false, err
		}
		if !escalated || existing.DuplicateOf != nil {
			return false, nil
		}
	case db.IsNotFound(err):
		// Another detector (a rule, or the provider's own detection) may
		// already have reported this day and value: link instead of a
		// second alert.
		var dup *string
		same, ferr := q.FindSameAnomaly(ctx, dbgen.FindSameAnomalyParams{Provider: in.Provider, UsageDate: in.Date,
			Currency: in.Currency, DimensionValue: in.Value, Source: in.Source, SourceKey: in.Key})
		switch {
		case ferr == nil:
			dup = &same
		case !db.IsNotFound(ferr):
			return false, ferr
		}
		id, err = q.InsertAnomaly(ctx, dbgen.InsertAnomalyParams{Source: in.Source, SourceKey: in.Key, Provider: in.Provider,
			Dimension: in.Dimension, DimensionValue: in.Value, UsageDate: in.Date, Currency: in.Currency, Metric: in.Metric,
			ExpectedAmount: expected, ActualAmount: actual, ImpactAmount: impact, ImpactPercent: pct, Severity: in.Severity,
			Contributors: contrib, DuplicateOf: dup})
		if err != nil {
			return false, err
		}
		if dup != nil {
			return false, nil
		}
	default:
		return false, err
	}
	top := in.Contributors
	if len(top) > 3 {
		top = top[:3]
	}
	_, err = events.Emit(ctx, q, events.Event{Type: events.AnomalyDetected, Severity: in.Severity, SubjectType: "anomaly", SubjectID: id,
		Payload: map[string]any{
			"anomaly_id": id, "source": in.Source, "rule_id": in.Key, "provider": in.Provider, "dimension": in.Dimension, "value": in.Value,
			"usage_date": in.Date.Format("2006-01-02"), "currency": in.Currency, "metric": in.Metric,
			"expected": expected.Round(2, money.HalfEven), "actual": actual.Round(2, money.HalfEven),
			"impact": impact.Round(2, money.HalfEven), "impact_percent": pct, "escalated": escalated, "contributors": top,
		}})
	return !escalated, err
}

// ImportCAD reads recent anomalies of Cost Anomaly Detection and records them.
// Amounts arrive as IEEE doubles; they become decimals through their shortest
// round-trip text (ADR-0011).
func (d *Detector) ImportCAD(ctx context.Context, tenant tenancy.ID, client CADAPI) (int, error) {
	lookback := d.CADLookbackDays
	if lookback <= 0 {
		lookback = 14
	}
	start := d.now().AddDate(0, 0, -lookback).Format("2006-01-02")
	in := &ce.GetAnomaliesInput{DateInterval: &cetypes.AnomalyDateInterval{StartDate: aws.String(start)}, MaxResults: aws.Int32(100)}
	var all []cetypes.Anomaly
	for page := 0; page < 10; page++ {
		out, err := client.GetAnomalies(ctx, in)
		if err != nil {
			return 0, err
		}
		all = append(all, out.Anomalies...)
		if out.NextPageToken == nil || *out.NextPageToken == "" {
			break
		}
		in.NextPageToken = out.NextPageToken
	}
	if len(all) == 0 {
		return 0, nil
	}
	created := 0
	err := db.InTenant(ctx, d.Pool, tenant, func(q *dbgen.Queries) error {
		rules, err := LoadRules(ctx, q)
		if err != nil {
			return err
		}
		critical := DefaultRules()[0].CriticalAmount
		for _, r := range rules {
			if r.ID == "total" {
				critical = r.CriticalAmount
			}
		}
		for _, a := range all {
			rec, ok := fromCAD(a, critical)
			if !ok {
				continue
			}
			isNew, err := record(ctx, q, rec)
			if err != nil {
				return err
			}
			if isNew {
				created++
			}
		}
		return nil
	})
	return created, err
}

// shortest parses the shortest round-trip text of a double.
func shortest(text string) money.Decimal {
	v, err := money.Parse(text)
	if err != nil {
		return money.Decimal{}
	}
	return v.Round(10, money.HalfAwayFromZero)
}

func fromCAD(a cetypes.Anomaly, critical money.Decimal) (recordInput, bool) {
	id := aws.ToString(a.AnomalyId)
	startText := aws.ToString(a.AnomalyStartDate)
	if id == "" || len(startText) < 10 || a.Impact == nil {
		return recordInput{}, false
	}
	date, err := time.Parse("2006-01-02", startText[:10])
	if err != nil {
		return recordInput{}, false
	}
	impact := shortest(strconv.FormatFloat(a.Impact.TotalImpact, 'g', -1, 64))
	actual := shortest(strconv.FormatFloat(aws.ToFloat64(a.Impact.TotalActualSpend), 'g', -1, 64))
	expected := shortest(strconv.FormatFloat(aws.ToFloat64(a.Impact.TotalExpectedSpend), 'g', -1, 64))
	var pct *money.Decimal
	if a.Impact.TotalImpactPercentage != nil {
		p := shortest(strconv.FormatFloat(*a.Impact.TotalImpactPercentage, 'g', -1, 64))
		pct = &p
	}
	rec := recordInput{Source: SourceCAD, Key: id, Provider: "aws", Dimension: "monitor", Value: aws.ToString(a.DimensionValue), Date: date,
		Currency: "USD", Metric: "billed_cost", Expected: expected, Actual: actual, Impact: impact, Percent: pct,
		Severity: SeverityWarning, Contributors: []Contributor{}}
	if len(a.RootCauses) > 0 && aws.ToString(a.RootCauses[0].Service) != "" {
		rec.Dimension, rec.Value = "service", aws.ToString(a.RootCauses[0].Service)
	}
	for _, rc := range a.RootCauses {
		value := aws.ToString(rc.Service)
		for _, extra := range []string{aws.ToString(rc.UsageType), aws.ToString(rc.Region), aws.ToString(rc.LinkedAccount)} {
			if extra != "" {
				value += " / " + extra
			}
		}
		var contribution money.Decimal
		if rc.Impact != nil {
			contribution = shortest(strconv.FormatFloat(rc.Impact.Contribution, 'g', -1, 64)).Round(2, money.HalfEven)
		}
		rec.Contributors = append(rec.Contributors, Contributor{Dimension: "root_cause", Value: value, Impact: contribution})
		if len(rec.Contributors) == 5 {
			break
		}
	}
	if len(rec.Value) > 512 {
		rec.Value = rec.Value[:512]
	}
	if critical.Sign() > 0 && impact.Cmp(critical) >= 0 {
		rec.Severity = SeverityCritical
	}
	return rec, true
}

// ErrNotFound is returned for an unknown anomaly.
var ErrNotFound = errors.New("anomaly: not found")

type providerDay struct {
	provider string
	day      time.Time
}

// latestUsageDays returns the latest usage day of each provider in the mart.
func latestUsageDays(ctx context.Context, tx pgx.Tx) ([]providerDay, error) {
	rows, err := tx.Query(ctx, `SELECT provider, max(usage_date) FROM ct.mart_cost_daily
WHERE charge_category = 'Usage' GROUP BY provider ORDER BY provider`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []providerDay
	for rows.Next() {
		var p providerDay
		if err := rows.Scan(&p.provider, &p.day); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// enoughHistory reports whether the provider has data on at least half of
// the baseline days: a provider connected yesterday has no baseline, and
// every day would look like a spike.
func enoughHistory(points []Point, from, to time.Time) bool {
	days := map[time.Time]bool{}
	for _, p := range points {
		if !p.Date.Before(from) && p.Date.Before(to) {
			days[p.Date] = true
		}
	}
	need := int(to.Sub(from).Hours()/24) / 2
	return len(days) >= max(need, 1)
}
