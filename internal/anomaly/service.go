package anomaly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Anomaly is an anomaly as shown to users.
type Anomaly struct {
	ID              string          `json:"anomaly_id"`
	Source          string          `json:"source"`
	SourceKey       string          `json:"source_key"`
	Provider        string          `json:"provider"`
	DuplicateOf     *string         `json:"duplicate_of,omitempty"` // the anomaly another detector reported first
	Dimension       string          `json:"dimension"`
	Value           string          `json:"value"`
	UsageDate       string          `json:"usage_date"`
	Currency        string          `json:"currency"`
	Metric          string          `json:"metric"`
	Expected        money.Decimal   `json:"expected"`
	Actual          money.Decimal   `json:"actual"`
	Impact          money.Decimal   `json:"impact"`
	ImpactPercent   *money.Decimal  `json:"impact_percent,omitempty"`
	Severity        string          `json:"severity"`
	Contributors    json.RawMessage `json:"contributors"`
	Status          string          `json:"status"`
	StatusNote      *string         `json:"status_note,omitempty"`
	StatusBy        *string         `json:"status_by,omitempty"`
	StatusAt        *time.Time      `json:"status_at,omitempty"`
	FirstDetectedAt time.Time       `json:"first_detected_at"`
	LastDetectedAt  time.Time       `json:"last_detected_at"`
}

func toAnomaly(r dbgen.CtAnomaly) Anomaly {
	return Anomaly{ID: r.AnomalyID, Source: r.Source, SourceKey: r.SourceKey, Provider: r.Provider, DuplicateOf: r.DuplicateOf,
		Dimension: r.Dimension, Value: r.DimensionValue,
		UsageDate: r.UsageDate.Format("2006-01-02"), Currency: r.Currency, Metric: r.Metric,
		Expected: r.ExpectedAmount.Round(2, money.HalfEven), Actual: r.ActualAmount.Round(2, money.HalfEven),
		Impact: r.ImpactAmount.Round(2, money.HalfEven), ImpactPercent: r.ImpactPercent, Severity: r.Severity,
		Contributors: r.Contributors, Status: r.Status, StatusNote: r.StatusNote, StatusBy: r.StatusBy, StatusAt: r.StatusAt,
		FirstDetectedAt: r.FirstDetectedAt, LastDetectedAt: r.LastDetectedAt}
}

// Statuses of an anomaly.
var Statuses = []string{"open", "acknowledged", "resolved", "dismissed"}

// ErrInvalid wraps invalid input.
var ErrInvalid = errors.New("anomaly: invalid request")

// Service serves the anomaly API.
type Service struct {
	Pool *pgxpool.Pool
}

// List returns anomalies of [from, to) with the given statuses, most recent first.
func (s *Service) List(ctx context.Context, tenant tenancy.ID, from, to time.Time, statuses []string, limit int) ([]Anomaly, error) {
	for _, st := range statuses {
		if !slices.Contains(Statuses, st) {
			return nil, fmt.Errorf("%w: unknown status %q", ErrInvalid, st)
		}
	}
	out := []Anomaly{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListAnomalies(ctx, dbgen.ListAnomaliesParams{FromDate: from, ToDate: to, Statuses: statuses,
			MaxRows: int32(min(max(limit, 1), 500))})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, toAnomaly(r))
		}
		return nil
	})
	return out, err
}

// SetStatus records a triage decision on an anomaly.
func (s *Service) SetStatus(ctx context.Context, tenant tenancy.ID, actorID, requestID, id, status, note string) (Anomaly, error) {
	if !slices.Contains(Statuses, status) {
		return Anomaly{}, fmt.Errorf("%w: status must be one of %v", ErrInvalid, Statuses)
	}
	if len(note) > 1000 {
		return Anomaly{}, fmt.Errorf("%w: note is too long", ErrInvalid)
	}
	var out Anomaly
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var n *string
		if note != "" {
			n = &note
		}
		row, err := q.SetAnomalyStatus(ctx, dbgen.SetAnomalyStatusParams{AnomalyID: id, Status: status, StatusNote: n, StatusBy: &actorID})
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = toAnomaly(row)
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actorID, Action: "anomalies.status_changed",
			TargetType: "anomaly", TargetID: id, RequestID: requestID, Details: map[string]any{"status": status, "note": note}})
	})
	return out, err
}

// Rules returns the tenant's rules (the defaults when none are stored) and
// whether they are the defaults.
func (s *Service) Rules(ctx context.Context, tenant tenancy.ID) ([]Rule, bool, error) {
	var (
		rules    []Rule
		defaults bool
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListAnomalyRules(ctx)
		if err != nil {
			return err
		}
		defaults = len(rows) == 0
		rules, err = LoadRules(ctx, q)
		return err
	})
	return rules, defaults, err
}

// SetRules replaces the tenant's rules. An empty list restores the defaults.
func (s *Service) SetRules(ctx context.Context, tenant tenancy.ID, actorID, requestID string, rules []Rule) error {
	if err := ValidateRules(rules); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.DeleteAnomalyRules(ctx); err != nil {
			return err
		}
		for _, r := range rules {
			if err := q.InsertAnomalyRule(ctx, dbgen.InsertAnomalyRuleParams{RuleID: r.ID, Dimension: r.Dimension, Metric: r.Metric,
				BaselineDays: int32(r.BaselineDays), MinIncreasePercent: r.MinIncreasePercent, //nolint:gosec // validated
				MinIncreaseAmount: r.MinIncreaseAmount, CriticalAmount: r.CriticalAmount, Enabled: r.Enabled}); err != nil {
				return err
			}
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actorID, Action: "anomalies.rules_changed",
			TargetType: "tenant", TargetID: tenant.String(), RequestID: requestID, Details: map[string]any{"rules": rules}})
	})
}
