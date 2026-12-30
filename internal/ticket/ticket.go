// Package ticket tracks operational tickets (F12): a lifecycle with SLA by
// priority, a checklist that must be complete before closing, a timeline,
// and for tickets of optimization actions, checks of the result after D+1,
// D+7 and D+30 and a rollback.
package ticket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Job kinds and settings.
const (
	SLAKind      = "ticket.sla"
	FollowupKind = "ticket.followup"
	SLASetting   = "tickets.sla"
)

// Errors returned to the API.
var (
	ErrInvalid   = errors.New("ticket: invalid request")
	ErrNotFound  = errors.New("ticket: not found")
	ErrState     = errors.New("ticket: not allowed in the current state")
	ErrForbidden = errors.New("ticket: only the assignee or ticket managers may do this")
)

// Target is the SLA of one priority, in hours from creation.
type Target struct {
	ResponseHours int `json:"response_hours"`
	ResolveHours  int `json:"resolve_hours"`
}

// DefaultSLA applies until the tenant sets tickets.sla. Hours are calendar
// hours (24/7).
var DefaultSLA = map[string]Target{"p1": {1, 8}, "p2": {4, 24}, "p3": {8, 72}, "p4": {24, 168}}

// Priorities in decreasing urgency.
var Priorities = []string{"p1", "p2", "p3", "p4"}

// FollowupDays are the checks after an action ticket is resolved.
var FollowupDays = []int32{1, 7, 30}

var defaultChecklist = map[string][2][]string{
	"action": {
		{"Đã ghi mã change ticket của khách", "Đã xác nhận phương án rollback", "Đã báo owner của tài nguyên", "Đã kiểm tra tài nguyên sau thay đổi"},
		{"Customer change ticket recorded", "Rollback plan confirmed", "Resource owner informed", "Resource checked after the change"},
	},
	"anomaly": {
		{"Đã xác định nguyên nhân", "Đã báo owner liên quan", "Đã xử lý hoặc chấp nhận mức chi phí mới"},
		{"Cause identified", "Owner informed", "Cost fixed or new level accepted"},
	},
	"general": {{"Đã xử lý yêu cầu"}, {"Request handled"}},
}

// Ticket is a ticket with, in detail views, its checklist, timeline and follow-ups.
type Ticket struct {
	ID               string     `json:"ticket_id"`
	No               int64      `json:"ticket_no"`
	Title            string     `json:"title"`
	Description      string     `json:"description"`
	Kind             string     `json:"kind"`
	Priority         string     `json:"priority"`
	Status           string     `json:"status"`
	AssigneeID       *string    `json:"assignee_id,omitempty"`
	AssigneeEmail    string     `json:"assignee_email,omitempty"`
	ActionID         *string    `json:"action_id,omitempty"`
	AnomalyID        *string    `json:"anomaly_id,omitempty"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ResponseDueAt    time.Time  `json:"response_due_at"`
	ResolveDueAt     time.Time  `json:"resolve_due_at"`
	FirstResponseAt  *time.Time `json:"first_response_at,omitempty"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
	ClosedAt         *time.Time `json:"closed_at,omitempty"`
	ResponseBreached bool       `json:"response_breached"`
	ResolveBreached  bool       `json:"resolve_breached"`
	Checklist        []Item     `json:"checklist,omitempty"`
	Events           []Event    `json:"events,omitempty"`
	Followups        []Followup `json:"followups,omitempty"`
}

// Item is a checklist item.
type Item struct {
	No     int32      `json:"item_no"`
	Text   string     `json:"text"`
	DoneBy *string    `json:"done_by,omitempty"`
	DoneAt *time.Time `json:"done_at,omitempty"`
}

// Event is an entry of the timeline.
type Event struct {
	Kind       string          `json:"kind"`
	ActorID    *string         `json:"actor_id,omitempty"`
	ActorEmail string          `json:"actor_email,omitempty"`
	Body       string          `json:"body,omitempty"`
	Data       json.RawMessage `json:"data"`
	CreatedAt  time.Time       `json:"created_at"`
}

// Followup is a check after D+1, D+7 or D+30.
type Followup struct {
	Day       int32           `json:"day"`
	DueAt     time.Time       `json:"due_at"`
	Status    string          `json:"status"`
	Observed  json.RawMessage `json:"observed"`
	CheckedAt *time.Time      `json:"checked_at,omitempty"`
}

func fromRow(r dbgen.ListTicketsRow) Ticket {
	t := Ticket{ID: r.TicketID, Title: r.Title, Description: r.Description, Kind: r.Kind, Priority: r.Priority, Status: r.Status,
		AssigneeID: r.AssigneeID, AssigneeEmail: r.AssigneeEmail, ActionID: r.ActionID, AnomalyID: r.AnomalyID, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ResponseDueAt: r.ResponseDueAt, ResolveDueAt: r.ResolveDueAt,
		FirstResponseAt: r.FirstResponseAt, ResolvedAt: r.ResolvedAt, ClosedAt: r.ClosedAt, ResponseBreached: r.ResponseBreached,
		ResolveBreached: r.ResolveBreached}
	if r.TicketNo != nil {
		t.No = *r.TicketNo
	}
	return t
}

// ActionOutcomes records the rollback of an action (optimize.Service).
type ActionOutcomes interface {
	RecordOutcome(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, o optimize.Outcome) error
}

// Service implements tickets.
type Service struct {
	Pool    *pgxpool.Pool
	Actions ActionOutcomes
	Logger  *slog.Logger
	Now     func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func record(ctx context.Context, q *dbgen.Queries, actor identity.Actor, action, id string, details map[string]any) error {
	return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: action, TargetType: "ticket",
		TargetID: id, RequestID: actor.RequestID, Details: details})
}

func timeline(ctx context.Context, q *dbgen.Queries, id, kind string, actor *string, body string, data map[string]any) error {
	raw := []byte("{}")
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	return q.InsertTicketEvent(ctx, dbgen.InsertTicketEventParams{TicketID: id, Kind: kind, ActorID: actor, Body: body, Data: raw})
}

func sla(ctx context.Context, q *dbgen.Queries) map[string]Target {
	out := map[string]Target{}
	for k, v := range DefaultSLA {
		out[k] = v
	}
	row, err := q.GetTenantSetting(ctx, SLASetting)
	if err != nil {
		return out
	}
	var custom map[string]Target
	if json.Unmarshal(row.Value, &custom) == nil {
		for k, v := range custom {
			if _, ok := out[k]; ok && v.ResponseHours > 0 && v.ResolveHours >= v.ResponseHours {
				out[k] = v
			}
		}
	}
	return out
}

// GetSLA returns the SLA targets of the tenant.
func (s *Service) GetSLA(ctx context.Context, tenant tenancy.ID) (map[string]Target, error) {
	var out map[string]Target
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		out = sla(ctx, q)
		return nil
	})
	return out, err
}

// SetSLA stores SLA targets; they apply to tickets created afterwards.
func (s *Service) SetSLA(ctx context.Context, tenant tenancy.ID, actor identity.Actor, targets map[string]Target) error {
	for _, p := range Priorities {
		t, ok := targets[p]
		if !ok || t.ResponseHours < 1 || t.ResolveHours < t.ResponseHours || t.ResolveHours > 24*90 {
			return fmt.Errorf("%w: each of p1-p4 needs 1 <= response_hours <= resolve_hours <= 2160", ErrInvalid)
		}
	}
	raw, _ := json.Marshal(targets)
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: SLASetting, Value: raw}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: "tickets.sla_saved",
			TargetType: "tenant_setting", TargetID: SLASetting, RequestID: actor.RequestID, Details: map[string]any{"targets": targets}})
	})
}

// CreateInput is a new ticket.
type CreateInput struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Priority    string   `json:"priority"`
	AssigneeID  string   `json:"assignee_id"`
	ActionID    string   `json:"action_id"`
	AnomalyID   string   `json:"anomaly_id"`
	Checklist   []string `json:"checklist"`
	Locale      string   `json:"locale"`
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Create opens a ticket. A ticket of an action needs an approved or
// implemented action; the default checklist depends on the kind.
func (s *Service) Create(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in CreateInput) (Ticket, error) {
	in.Title = strings.TrimSpace(in.Title)
	kind := "general"
	switch {
	case in.ActionID != "" && in.AnomalyID != "":
		return Ticket{}, fmt.Errorf("%w: link an action or an anomaly, not both", ErrInvalid)
	case in.ActionID != "":
		kind = "action"
	case in.AnomalyID != "":
		kind = "anomaly"
	}
	if len(in.Title) < 3 || len(in.Title) > 200 || len(in.Description) > 5000 || !slices.Contains(Priorities, in.Priority) {
		return Ticket{}, fmt.Errorf("%w: title 3-200 characters, description at most 5000, priority p1-p4", ErrInvalid)
	}
	items := in.Checklist
	if len(items) == 0 {
		lang := 0
		if in.Locale == "en" {
			lang = 1
		}
		items = defaultChecklist[kind][lang]
	}
	if len(items) > 20 {
		return Ticket{}, fmt.Errorf("%w: at most 20 checklist items", ErrInvalid)
	}
	for _, it := range items {
		if t := strings.TrimSpace(it); t == "" || len(t) > 300 {
			return Ticket{}, fmt.Errorf("%w: checklist items must have 1-300 characters", ErrInvalid)
		}
	}
	var out Ticket
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if kind == "action" {
			info, err := q.TicketActionInfo(ctx, in.ActionID)
			if db.IsNotFound(err) {
				return fmt.Errorf("%w: unknown action", ErrInvalid)
			}
			if err != nil {
				return err
			}
			if info.ActionStatus != "approved" && info.ActionStatus != "implemented" {
				return fmt.Errorf("%w: the action must be approved first", ErrState)
			}
			// An action with a playbook plan gets the plan's steps as its
			// checklist (ADR-0017), unless the caller gave one.
			if len(in.Checklist) == 0 {
				plan, err := q.GetCurrentPlanOfAction(ctx, in.ActionID)
				switch {
				case err == nil && plan.PlanHash != nil:
					var rendered playbook.Rendered
					if json.Unmarshal(plan.Rendered, &rendered) == nil {
						if list := playbook.Checklist(rendered, plan.Reversibility, in.Locale); len(list) > 0 {
							items = list
						}
					}
				case err != nil && !db.IsNotFound(err):
					return err
				}
			}
		}
		now := s.now()
		target := sla(ctx, q)[in.Priority]
		row, err := q.InsertTicket(ctx, dbgen.InsertTicketParams{Title: in.Title, Description: in.Description, Kind: kind,
			Priority: in.Priority, AssigneeID: nullable(in.AssigneeID), ActionID: nullable(in.ActionID), AnomalyID: nullable(in.AnomalyID),
			CreatedBy: actor.UserID, ResponseDueAt: now.Add(time.Duration(target.ResponseHours) * time.Hour),
			ResolveDueAt: now.Add(time.Duration(target.ResolveHours) * time.Hour)})
		if err != nil {
			if strings.Contains(err.Error(), "tickets_one_per_action") {
				return fmt.Errorf("%w: the action already has an open ticket", ErrState)
			}
			if strings.Contains(err.Error(), "SQLSTATE 23503") {
				return fmt.Errorf("%w: unknown assignee, action or anomaly", ErrInvalid)
			}
			return err
		}
		for i, it := range items {
			if err := q.InsertChecklistItem(ctx, dbgen.InsertChecklistItemParams{TicketID: row.TicketID, ItemNo: int32(i + 1),
				Text: strings.TrimSpace(it)}); err != nil {
				return err
			}
		}
		if err := timeline(ctx, q, row.TicketID, "created", &actor.UserID, in.Title, map[string]any{"priority": in.Priority}); err != nil {
			return err
		}
		if err := record(ctx, q, actor, "tickets.created", row.TicketID, map[string]any{"kind": kind, "priority": in.Priority,
			"action_id": in.ActionID, "anomaly_id": in.AnomalyID}); err != nil {
			return err
		}
		out = Ticket{ID: row.TicketID, Title: row.Title, Kind: kind, Priority: row.Priority, Status: row.Status, AssigneeID: row.AssigneeID,
			CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt, ResponseDueAt: row.ResponseDueAt, ResolveDueAt: row.ResolveDueAt}
		if row.TicketNo != nil {
			out.No = *row.TicketNo
		}
		if row.AssigneeID != nil {
			return assigned(ctx, q, out)
		}
		return nil
	})
	return out, err
}

func assigned(ctx context.Context, q *dbgen.Queries, t Ticket) error {
	_, err := events.Emit(ctx, q, events.Event{Type: events.TicketAssigned, SubjectType: "ticket", SubjectID: t.ID,
		Payload: map[string]any{"ticket_id": t.ID, "ticket_no": t.No, "title": t.Title, "priority": t.Priority, "assignee_id": t.AssigneeID,
			"resolve_due_at": t.ResolveDueAt}})
	return err
}

// List returns tickets with the given statuses (all when empty), only the
// actor's when mine is set.
func (s *Service) List(ctx context.Context, tenant tenancy.ID, statuses []string, assignee string) ([]Ticket, error) {
	if statuses == nil {
		statuses = []string{}
	}
	out := []Ticket{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListTickets(ctx, dbgen.ListTicketsParams{Statuses: statuses, AssigneeID: nullable(assignee), MaxRows: 500})
		for _, r := range rows {
			out = append(out, fromRow(r))
		}
		return err
	})
	return out, err
}

func detail(ctx context.Context, q *dbgen.Queries, id string) (Ticket, error) {
	rows, err := q.ListTickets(ctx, dbgen.ListTicketsParams{Statuses: []string{}, TicketID: &id, MaxRows: 1})
	if err != nil {
		return Ticket{}, err
	}
	if len(rows) == 0 {
		return Ticket{}, ErrNotFound
	}
	t := fromRow(rows[0])
	items, err := q.ListChecklist(ctx, id)
	if err != nil {
		return t, err
	}
	t.Checklist = []Item{}
	for _, it := range items {
		t.Checklist = append(t.Checklist, Item{No: it.ItemNo, Text: it.Text, DoneBy: it.DoneBy, DoneAt: it.DoneAt})
	}
	evs, err := q.ListTicketEvents(ctx, id)
	if err != nil {
		return t, err
	}
	t.Events = []Event{}
	for _, e := range evs {
		t.Events = append(t.Events, Event{Kind: e.Kind, ActorID: e.ActorID, ActorEmail: e.ActorEmail, Body: e.Body, Data: e.Data, CreatedAt: e.CreatedAt})
	}
	fs, err := q.ListFollowups(ctx, id)
	t.Followups = []Followup{}
	for _, f := range fs {
		t.Followups = append(t.Followups, Followup{Day: f.Day, DueAt: f.DueAt, Status: f.Status, Observed: f.Observed, CheckedAt: f.CheckedAt})
	}
	return t, err
}

// Get returns a ticket with its checklist, timeline and follow-ups.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID, id string) (Ticket, error) {
	var out Ticket
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		out, err = detail(ctx, q, id)
		return err
	})
	return out, err
}

// Update is a change of a ticket. Nil fields are unchanged; AssigneeID ""
// unassigns.
type Update struct {
	Status     *string `json:"status"`
	AssigneeID *string `json:"assignee_id"`
	Comment    string  `json:"comment"`
}

var transitions = map[string][]string{
	"open":        {"in_progress", "resolved", "cancelled"},
	"in_progress": {"open", "resolved", "cancelled"},
	"resolved":    {"in_progress", "closed"},
}

// managerOnly are the changes the assignee cannot make without tickets:manage.
var managerOnly = []string{"cancelled", "closed"}

// Apply changes status, assignee or adds a comment. Ticket managers may do
// anything; others (tickets:respond) only work on tickets assigned to them.
func (s *Service) Apply(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, u Update) (Ticket, error) {
	u.Comment = strings.TrimSpace(u.Comment)
	if len(u.Comment) > 5000 || (u.Status == nil && u.AssigneeID == nil && u.Comment == "") {
		return Ticket{}, fmt.Errorf("%w: give a status, an assignee or a comment (at most 5000 characters)", ErrInvalid)
	}
	manager := perms[rbac.TicketsManage]
	var out Ticket
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		t, err := q.GetTicketForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		mine := t.AssigneeID != nil && *t.AssigneeID == actor.UserID
		if !manager && (!mine || u.AssigneeID != nil || (u.Status != nil && slices.Contains(managerOnly, *u.Status))) {
			return ErrForbidden
		}
		if u.Status != nil && *u.Status != t.Status {
			next := *u.Status
			if !slices.Contains(transitions[t.Status], next) {
				return fmt.Errorf("%w: %s → %s is not allowed", ErrState, t.Status, next)
			}
			if next == "closed" {
				n, err := q.CountOpenChecklist(ctx, id)
				if err != nil {
					return err
				}
				if n > 0 {
					return fmt.Errorf("%w: %d checklist items are not done", ErrState, n)
				}
			}
			if next == "resolved" && t.ActionID != nil {
				info, err := q.TicketActionInfo(ctx, *t.ActionID)
				if err != nil {
					return err
				}
				if info.ActionStatus != "implemented" {
					return fmt.Errorf("%w: record the action as implemented first (Optimization)", ErrState)
				}
			}
			if err := q.SetTicketStatus(ctx, dbgen.SetTicketStatusParams{Status: next, TicketID: id}); err != nil {
				return err
			}
			if err := timeline(ctx, q, id, "status", &actor.UserID, "", map[string]any{"from": t.Status, "to": next}); err != nil {
				return err
			}
			if err := followups(ctx, q, t, next, s.now()); err != nil {
				return err
			}
			if err := record(ctx, q, actor, "tickets.status_changed", id, map[string]any{"from": t.Status, "to": next}); err != nil {
				return err
			}
		}
		if u.AssigneeID != nil {
			a := nullable(*u.AssigneeID)
			if err := q.SetTicketAssignee(ctx, dbgen.SetTicketAssigneeParams{AssigneeID: a, TicketID: id}); err != nil {
				if strings.Contains(err.Error(), "SQLSTATE 23503") {
					return fmt.Errorf("%w: unknown assignee", ErrInvalid)
				}
				return err
			}
			if err := timeline(ctx, q, id, "assigned", &actor.UserID, "", map[string]any{"assignee_id": a}); err != nil {
				return err
			}
			if err := record(ctx, q, actor, "tickets.assigned", id, map[string]any{"assignee_id": a}); err != nil {
				return err
			}
		}
		if u.Comment != "" {
			if err := timeline(ctx, q, id, "comment", &actor.UserID, u.Comment, nil); err != nil {
				return err
			}
			if actor.UserID != t.CreatedBy {
				if err := q.SetTicketResponded(ctx, id); err != nil {
					return err
				}
			}
		}
		out, err = detail(ctx, q, id)
		if err == nil && u.AssigneeID != nil && out.AssigneeID != nil {
			err = assigned(ctx, q, out)
		}
		return err
	})
	return out, err
}

// followups plans the D+1/D+7/D+30 checks when an action ticket is
// resolved, and cancels them when it is reopened or cancelled.
func followups(ctx context.Context, q *dbgen.Queries, t dbgen.CtTicket, next string, now time.Time) error {
	if t.ActionID == nil {
		return nil
	}
	switch next {
	case "resolved":
		for _, d := range FollowupDays {
			if err := q.InsertFollowup(ctx, dbgen.InsertFollowupParams{TicketID: t.TicketID, Day: d,
				DueAt: now.Add(time.Duration(d) * 24 * time.Hour)}); err != nil {
				return err
			}
		}
	case "in_progress", "open", "cancelled", "rolled_back":
		return q.CancelFollowups(ctx, t.TicketID)
	}
	return nil
}

// SetItem marks a checklist item done or not done.
func (s *Service) SetItem(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, no int32, done bool) (Ticket, error) {
	var out Ticket
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		t, err := q.GetTicketForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !perms[rbac.TicketsManage] && (t.AssigneeID == nil || *t.AssigneeID != actor.UserID) {
			return ErrForbidden
		}
		if slices.Contains([]string{"closed", "cancelled", "rolled_back"}, t.Status) {
			return ErrState
		}
		var by *string
		if done {
			by = &actor.UserID
		}
		n, err := q.SetChecklistItem(ctx, dbgen.SetChecklistItemParams{DoneBy: by, TicketID: id, ItemNo: no})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if err := timeline(ctx, q, id, "checklist", &actor.UserID, "", map[string]any{"item_no": no, "done": done}); err != nil {
			return err
		}
		out, err = detail(ctx, q, id)
		return err
	})
	return out, err
}

// Rollback records that the change of an action ticket was reverted: the
// action is marked rolled back (its finding is open again), follow-ups stop,
// and the ticket ends as rolled_back.
func (s *Service) Rollback(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id, reason string) (Ticket, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) < 5 || len(reason) > 1000 {
		return Ticket{}, fmt.Errorf("%w: a reason of 5-1000 characters is required", ErrInvalid)
	}
	if !perms[rbac.TicketsManage] || !perms[rbac.ActionsImplement] {
		return Ticket{}, fmt.Errorf("%w: rollback needs tickets:manage and actions:implement", ErrForbidden)
	}
	var actionID string
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		t, err := q.GetTicketForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if t.ActionID == nil || !slices.Contains([]string{"in_progress", "resolved", "closed"}, t.Status) {
			return fmt.Errorf("%w: only an action ticket that is in progress, resolved or closed can be rolled back", ErrState)
		}
		info, err := q.TicketActionInfo(ctx, *t.ActionID)
		if err != nil {
			return err
		}
		if info.ActionStatus == "implemented" {
			actionID = info.ActionID
		}
		return nil
	})
	if err != nil {
		return Ticket{}, err
	}
	// The action has its own transaction; if the ticket update below fails,
	// a retry finds the action already rolled back and skips this step.
	if actionID != "" && s.Actions != nil {
		if err := s.Actions.RecordOutcome(ctx, tenant, actor, actionID, optimize.Outcome{Status: "rolled_back", Note: reason}); err != nil {
			return Ticket{}, err
		}
	}
	var out Ticket
	err = db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		t, err := q.GetTicketForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if err := q.SetTicketStatus(ctx, dbgen.SetTicketStatusParams{Status: "rolled_back", TicketID: id}); err != nil {
			return err
		}
		if err := followups(ctx, q, t, "rolled_back", s.now()); err != nil {
			return err
		}
		if err := timeline(ctx, q, id, "status", &actor.UserID, reason, map[string]any{"from": t.Status, "to": "rolled_back"}); err != nil {
			return err
		}
		if err := record(ctx, q, actor, "tickets.rolled_back", id, map[string]any{"reason": reason, "action_id": t.ActionID}); err != nil {
			return err
		}
		out, err = detail(ctx, q, id)
		return err
	})
	return out, err
}

// ---------------------------------------------------------------- worker

// Worker runs the SLA and follow-up jobs.
type Worker struct {
	Pool   *pgxpool.Pool
	Logger *slog.Logger
	Now    func() time.Time
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// HandleSLA marks tickets whose response or resolution is late and emits
// ticket.sla_breached once for each.
func (w *Worker) HandleSLA(ctx context.Context, _ jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	now := w.now()
	return db.InTenant(ctx, w.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListSLABreaches(ctx, now)
		if err != nil {
			return err
		}
		for _, t := range rows {
			response := t.FirstResponseAt == nil && !t.ResponseDueAt.After(now) && !t.ResponseBreached
			resolve := !t.ResolveDueAt.After(now) && !t.ResolveBreached
			if err := q.MarkTicketBreached(ctx, dbgen.MarkTicketBreachedParams{Response: response, Resolve: resolve, TicketID: t.TicketID}); err != nil {
				return err
			}
			target := "resolve"
			if response {
				target = "response"
			}
			if err := timeline(ctx, q, t.TicketID, "sla_breached", nil, "", map[string]any{"response": response, "resolve": resolve}); err != nil {
				return err
			}
			severity := events.Warning
			if t.Priority == "p1" {
				severity = events.Critical
			}
			no := int64(0)
			if t.TicketNo != nil {
				no = *t.TicketNo
			}
			if _, err := events.Emit(ctx, q, events.Event{Type: events.TicketSLABreached, Severity: severity, SubjectType: "ticket",
				SubjectID: t.TicketID, Payload: map[string]any{"ticket_id": t.TicketID, "ticket_no": no, "title": t.Title,
					"priority": t.Priority, "target": target, "due_at": map[bool]time.Time{true: t.ResponseDueAt, false: t.ResolveDueAt}[response]}}); err != nil {
				return err
			}
		}
		return nil
	})
}

// serviceOf maps a resource type of Cost Optimization Hub to the service
// code of its cost in the mart.
var serviceOf = map[string]string{
	"Ec2Instance": "AmazonEC2", "EbsVolume": "AmazonEC2", "Ec2AutoScalingGroup": "AmazonEC2",
	"RdsDbInstance": "AmazonRDS", "RdsDbInstanceStorage": "AmazonRDS", "LambdaFunction": "AWSLambda",
	"EcsService": "AmazonECS",
}

// Observation is what a follow-up found. Costs are the daily average of the
// action's account and service before and after the change, so other
// workloads of that service also move them.
type Observation struct {
	Day              int32          `json:"day"`
	FindingActive    bool           `json:"finding_active"`
	FindingStatus    string         `json:"finding_status"`
	ServiceCode      string         `json:"service_code,omitempty"`
	Currency         string         `json:"currency"`
	BaselineDaily    *money.Decimal `json:"baseline_daily,omitempty"`
	ObservedDaily    *money.Decimal `json:"observed_daily,omitempty"`
	RealizedDaily    *money.Decimal `json:"realized_daily,omitempty"`
	ExpectedDaily    money.Decimal  `json:"expected_daily"`
	RealizedPercent  *money.Decimal `json:"realized_percent,omitempty"`
	ObservedDays     int            `json:"observed_days"`
	SavingsShortfall bool           `json:"savings_shortfall"`
	Note             string         `json:"note,omitempty"`
	// Set when the action has a playbook plan (ADR-0017): the comparison is
	// narrowed to the Region and the usage types the change moves, and the
	// cost the change adds is reported apart. Realized savings and incurred
	// cost are never added together or to the estimate.
	Region        string         `json:"region,omitempty"`
	UsageTypes    []string       `json:"usage_types,omitempty"`
	IncurredDaily *money.Decimal `json:"incurred_daily,omitempty"`
}

func average(rows []dbgen.AccountServiceDailyCostRow) (*money.Decimal, int) {
	if len(rows) == 0 {
		return nil, 0
	}
	var sum money.Decimal
	for _, r := range rows {
		sum = sum.Add(r.EffectiveCost)
	}
	avg, err := sum.Div(money.FromInt(int64(len(rows))), 4, money.HalfEven)
	if err != nil {
		return nil, 0
	}
	return &avg, len(rows)
}

// Observe compares the cost before and after the change.
func Observe(day int32, info dbgen.TicketActionInfoRow, before, after []dbgen.AccountServiceDailyCostRow) Observation {
	return observe(day, info, serviceOf[info.ResourceType], before, after)
}

func observe(day int32, info dbgen.TicketActionInfoRow, service string, before, after []dbgen.AccountServiceDailyCostRow) Observation {
	o := Observation{Day: day, FindingActive: info.FindingActive, FindingStatus: info.FindingStatus, ServiceCode: service,
		Currency: info.Currency}
	o.ExpectedDaily, _ = info.MonthlySavings.Div(money.FromInt(30), 4, money.HalfEven)
	o.BaselineDaily, _ = average(before)
	o.ObservedDaily, o.ObservedDays = average(after)
	switch {
	case o.ServiceCode == "":
		o.Note = "no cost comparison for this resource type"
	case o.BaselineDaily == nil || o.ObservedDaily == nil:
		o.Note = "not enough cost data yet"
	default:
		r := o.BaselineDaily.Sub(*o.ObservedDaily)
		o.RealizedDaily = &r
		if !o.ExpectedDaily.IsZero() {
			p, err := r.Mul(money.FromInt(100)).Div(o.ExpectedDaily, 1, money.HalfEven)
			if err == nil {
				o.RealizedPercent = &p
				o.SavingsShortfall = day == 30 && p.Cmp(money.FromInt(50)) < 0
			}
		}
	}
	return o
}

// HandleFollowups runs the due follow-ups of a tenant.
func (w *Worker) HandleFollowups(ctx context.Context, _ jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	now := w.now()
	return db.InTenant(ctx, w.Pool, tenant, func(q *dbgen.Queries) error {
		due, err := q.ListDueFollowups(ctx, now)
		if err != nil {
			return err
		}
		for _, f := range due {
			if f.ActionID == nil {
				continue
			}
			info, err := q.TicketActionInfo(ctx, *f.ActionID)
			if err != nil {
				return err
			}
			start := f.DueAt.Add(-time.Duration(f.Day) * 24 * time.Hour)
			day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
			var before, after []dbgen.AccountServiceDailyCostRow
			planned, err := planObservation(ctx, q, f.Day, info, day, now)
			if err != nil {
				return err
			}
			if planned != nil {
				if err := w.recordFollowup(ctx, q, f.TicketID, f.Day, info, *planned); err != nil {
					return err
				}
				continue
			}
			if svc := serviceOf[info.ResourceType]; svc != "" {
				if before, err = q.AccountServiceDailyCost(ctx, dbgen.AccountServiceDailyCostParams{SubAccountID: info.AccountID, ServiceCode: svc,
					StartDate: day.AddDate(0, 0, -14), EndDate: day}); err != nil {
					return err
				}
				if after, err = q.AccountServiceDailyCost(ctx, dbgen.AccountServiceDailyCostParams{SubAccountID: info.AccountID, ServiceCode: svc,
					StartDate: day.AddDate(0, 0, 1), EndDate: now}); err != nil {
					return err
				}
			}
			if err := w.recordFollowup(ctx, q, f.TicketID, f.Day, info, Observe(f.Day, info, before, after)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *Worker) recordFollowup(ctx context.Context, q *dbgen.Queries, ticketID string, day int32, info dbgen.TicketActionInfoRow, o Observation) error {
	raw, _ := json.Marshal(o)
	if err := q.SetFollowupDone(ctx, dbgen.SetFollowupDoneParams{Observed: raw, TicketID: ticketID, Day: day}); err != nil {
		return err
	}
	if err := q.InsertTicketEvent(ctx, dbgen.InsertTicketEventParams{TicketID: ticketID, Kind: "follow_up",
		Body: fmt.Sprintf("D+%d", day), Data: raw}); err != nil {
		return err
	}
	if !o.SavingsShortfall {
		return nil
	}
	_, err := events.Emit(ctx, q, events.Event{Type: events.SavingsCheck, Severity: events.Warning, SubjectType: "ticket",
		SubjectID: ticketID, Payload: map[string]any{"ticket_id": ticketID, "action_id": info.ActionID,
			"resource_id": info.ResourceID, "account_id": info.AccountID, "expected_daily": o.ExpectedDaily,
			"realized_daily": o.RealizedDaily, "realized_percent": o.RealizedPercent, "currency": o.Currency}})
	return err
}

// planObservation is the follow-up of an action with a playbook plan. The
// plan names the service and the usage types its change moves, so the
// comparison leaves out the rest of the account's cost for that service; it
// is still not the cost of the one resource, which the cost data does not
// carry. It returns nil when the action has no plan or the plan names no
// cost filter: the comparison by account and service applies then.
func planObservation(ctx context.Context, q *dbgen.Queries, day int32, info dbgen.TicketActionInfoRow, changed, now time.Time) (*Observation, error) {
	plan, err := q.GetCurrentPlanOfAction(ctx, info.ActionID)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var (
		rendered playbook.Rendered
		savings  playbook.Savings
	)
	if json.Unmarshal(plan.Rendered, &rendered) != nil || json.Unmarshal(plan.Savings, &savings) != nil || rendered.Verification.Cost == nil {
		return nil, nil
	}
	filter := rendered.Verification.Cost
	daily := func(patterns []string, from, to time.Time) ([]dbgen.AccountServiceDailyCostRow, error) {
		rows, err := q.AccountUsageDailyCost(ctx, dbgen.AccountUsageDailyCostParams{SubAccountID: plan.AccountID, ServiceCode: filter.ServiceCode,
			RegionID: plan.Region, Patterns: patterns, StartDate: from, EndDate: to})
		out := make([]dbgen.AccountServiceDailyCostRow, 0, len(rows))
		for _, r := range rows {
			out = append(out, dbgen.AccountServiceDailyCostRow(r))
		}
		return out, err
	}
	before, err := daily(filter.Usage, changed.AddDate(0, 0, -14), changed)
	if err != nil {
		return nil, err
	}
	after, err := daily(filter.Usage, changed.AddDate(0, 0, 1), now)
	if err != nil {
		return nil, err
	}
	if savings.NoSavings {
		// The playbook is a preparation step: it is not expected to save.
		info.MonthlySavings = money.Decimal{}
	}
	o := observe(day, info, filter.ServiceCode, before, after)
	o.Region, o.UsageTypes = plan.Region, filter.Usage
	if savings.NoSavings {
		o.Note = "this playbook saves nothing by itself"
	}
	if len(filter.Incurred) > 0 {
		was, err := daily(filter.Incurred, changed.AddDate(0, 0, -14), changed)
		if err != nil {
			return nil, err
		}
		is, err := daily(filter.Incurred, changed.AddDate(0, 0, 1), now)
		if err != nil {
			return nil, err
		}
		if observed, n := average(is); n > 0 {
			incurred := *observed
			if base, _ := average(was); base != nil {
				incurred = incurred.Sub(*base)
			}
			o.IncurredDaily = &incurred
		}
	}
	return &o, nil
}
