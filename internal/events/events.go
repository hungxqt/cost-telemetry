// Package events is the transactional outbox of business events (ADR-0003 §2).
//
// Emit writes an event in the transaction of the change that caused it and
// enqueues a dispatch job in the same transaction, so an event exists if and
// only if its change committed. The dispatch job hands each pending event to
// the routers (notification channels) and, when configured, publishes it to
// the cell's EventBridge bus. Delivery is at least once: consumers deduplicate
// on the event ID.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Event types.
const (
	AnomalyDetected        = "anomaly.detected"
	BudgetThresholdCrossed = "budget.threshold_crossed"
	BudgetVersionApproved  = "budget.version_approved"
	ApprovalRequested      = "approval.requested"
	ApprovalDecided        = "approval.decided"
	IngestRunFailed        = "ingest.run_failed"
	SourceUnhealthy        = "ingest.source_unhealthy"
	NotificationTest       = "notification.test"
	FindingsRefreshed      = "optimization.findings_refreshed"
	OwnerRequested         = "optimization.owner_requested"
	ActionApproved         = "optimization.action_approved"
	PeriodLocked           = "chargeback.period_locked"
	PeriodRestated         = "chargeback.period_restated"
	ReportReady            = "report.ready"
	TicketAssigned         = "ticket.assigned"
	TicketSLABreached      = "ticket.sla_breached"
	SavingsCheck           = "ticket.savings_check"

	// Optimization Playbooks (ADR-0017).
	PlanReady             = "optimization.plan_ready"
	ExecutionRequested    = "optimization.execution_requested"
	ExecutionFinished     = "optimization.execution_finished"
	ExecutionVerified     = "optimization.execution_verified"
	RemediationKillSwitch = "remediation.kill_switch"
)

// Severities, in increasing order.
const (
	Info     = "info"
	Warning  = "warning"
	Critical = "critical"
)

// SeverityRank orders severities; unknown values rank lowest.
func SeverityRank(s string) int {
	switch s {
	case Warning:
		return 1
	case Critical:
		return 2
	default:
		return 0
	}
}

// DispatchKind is the job that dispatches pending events of a tenant.
const DispatchKind = "events.dispatch"

// Event is a business event to emit. Payload must not contain secrets.
type Event struct {
	Type        string
	Severity    string // default info
	SubjectType string
	SubjectID   string
	Payload     any
}

var typePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// Emit records e in the transaction of q (from db.InTenant) and enqueues a
// dispatch job. It returns the event ID.
func Emit(ctx context.Context, q *dbgen.Queries, e Event) (string, error) {
	if !typePattern.MatchString(e.Type) {
		return "", fmt.Errorf("events: invalid type %q", e.Type)
	}
	if e.Severity == "" {
		e.Severity = Info
	}
	payload := []byte("{}")
	if e.Payload != nil {
		var err error
		if payload, err = json.Marshal(e.Payload); err != nil {
			return "", fmt.Errorf("events: encode %s: %w", e.Type, err)
		}
	}
	row, err := q.InsertOutboxEvent(ctx, dbgen.InsertOutboxEventParams{
		EventType: e.Type, Severity: e.Severity, SubjectType: e.SubjectType, SubjectID: e.SubjectID, Payload: payload,
	})
	if err != nil {
		return "", fmt.Errorf("events: record %s: %w", e.Type, err)
	}
	if _, _, err := jobs.Enqueue(ctx, q, DispatchKind, struct{}{}, jobs.Options{MaxAttempts: 20, DedupeKey: "dispatch"}); err != nil {
		return "", err
	}
	return row.EventID, nil
}

// Envelope is an event as consumers see it: the body of webhooks and the
// detail of EventBridge events.
type Envelope struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	TenantID    string          `json:"tenant_id"`
	Severity    string          `json:"severity"`
	SubjectType string          `json:"subject_type,omitempty"`
	SubjectID   string          `json:"subject_id,omitempty"`
	OccurredAt  time.Time       `json:"occurred_at"`
	Data        json.RawMessage `json:"data"`
}

// FromRow converts an outbox row.
func FromRow(tenant tenancy.ID, r dbgen.CtOutboxEvent) Envelope {
	return Envelope{ID: r.EventID, Type: r.EventType, TenantID: tenant.String(), Severity: r.Severity,
		SubjectType: r.SubjectType, SubjectID: r.SubjectID, OccurredAt: r.OccurredAt.UTC(), Data: r.Payload}
}

// Router turns an event into work in the dispatch transaction, for example
// one notification delivery per matching channel.
type Router interface {
	Route(ctx context.Context, q *dbgen.Queries, e Envelope) error
}

// Publisher sends events outside the cell's database, before they are marked
// dispatched. A failure retries the whole batch, so it must be idempotent
// for consumers (they see the same event ID again).
type Publisher interface {
	Publish(ctx context.Context, batch []Envelope) error
}

// Dispatcher handles DispatchKind jobs.
type Dispatcher struct {
	Pool      *pgxpool.Pool
	Routers   []Router
	Publisher Publisher // optional
	Logger    *slog.Logger
	// BatchSize is the number of events per transaction; default 100.
	BatchSize int
}

// Handle dispatches every pending event of the job's tenant.
func (d *Dispatcher) Handle(ctx context.Context, _ jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	size := d.BatchSize
	if size <= 0 {
		size = 100
	}
	for range 50 {
		n, err := d.batch(ctx, tenant, size)
		if err != nil {
			return err
		}
		if n < size {
			return nil
		}
	}
	return nil
}

// batch dispatches up to size events in one transaction. The rows stay
// locked while they are published, so a concurrent dispatcher skips them.
func (d *Dispatcher) batch(ctx context.Context, tenant tenancy.ID, size int) (int, error) {
	n := 0
	err := db.InTenant(ctx, d.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListPendingOutboxEvents(ctx, int32(size)) //nolint:gosec // small, positive
		if err != nil {
			return err
		}
		n = len(rows)
		if n == 0 {
			return nil
		}
		batch := make([]Envelope, 0, n)
		ids := make([]string, 0, n)
		for _, r := range rows {
			env := FromRow(tenant, r)
			for _, rt := range d.Routers {
				if err := rt.Route(ctx, q, env); err != nil {
					return fmt.Errorf("events: route %s %s: %w", env.Type, env.ID, err)
				}
			}
			batch = append(batch, env)
			ids = append(ids, r.EventID)
		}
		if d.Publisher != nil {
			if err := d.Publisher.Publish(ctx, batch); err != nil {
				return fmt.Errorf("events: publish: %w", err)
			}
		}
		return q.MarkOutboxDispatched(ctx, ids)
	})
	if err == nil && n > 0 && d.Logger != nil {
		d.Logger.InfoContext(ctx, "events dispatched", slog.String("tenant_id", tenant.String()), slog.Int("events", n))
	}
	return n, err
}

// ErrPublish wraps publisher failures that should be retried.
var ErrPublish = errors.New("events: publish failed")
