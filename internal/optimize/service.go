package optimize

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Errors returned to the API.
var (
	ErrInvalid   = errors.New("optimize: invalid request")
	ErrNotFound  = errors.New("optimize: not found")
	ErrState     = errors.New("optimize: not allowed in the current state")
	ErrForbidden = errors.New("optimize: only the owner of the resource or an analyst may answer")
)

// Finding is a finding as shown to users.
type Finding struct {
	ID                 string          `json:"finding_id"`
	Provider           string          `json:"provider"`
	Source             string          `json:"source"` // aws_coh, azure_advisor or gcp_recommender
	RecommendationID   string          `json:"recommendation_id"`
	Category           string          `json:"category"`
	AccountID          string          `json:"account_id"`
	Region             string          `json:"region"`
	ResourceID         string          `json:"resource_id"`
	ResourceARN        string          `json:"resource_arn,omitempty"`
	ResourceType       string          `json:"resource_type"`
	ActionType         string          `json:"action_type"`
	CurrentSummary     string          `json:"current_summary"`
	RecommendedSummary string          `json:"recommended_summary"`
	Currency           string          `json:"currency"`
	MonthlyCost        money.Decimal   `json:"monthly_cost"`
	MonthlySavings     money.Decimal   `json:"monthly_savings"`
	SavingsPercent     *money.Decimal  `json:"savings_percent,omitempty"`
	Effort             string          `json:"implementation_effort"`
	RestartNeeded      bool            `json:"restart_needed"`
	RollbackPossible   bool            `json:"rollback_possible"`
	Origin             string          `json:"origin"`
	SourceRefreshedAt  *time.Time      `json:"source_refreshed_at,omitempty"`
	Counted            bool            `json:"counted"`
	Owner              string          `json:"owner"`
	OwnerUserID        *string         `json:"owner_user_id,omitempty"`
	OwnerEmail         *string         `json:"owner_email,omitempty"`
	Classification     string          `json:"classification"`
	Verification       string          `json:"verification"`
	Evidence           json.RawMessage `json:"evidence"`
	Status             string          `json:"status"`
	StatusNote         *string         `json:"status_note,omitempty"`
	ExceptionUntil     *string         `json:"exception_until,omitempty"`
	Tags               json.RawMessage `json:"tags"`
	FirstSeenAt        time.Time       `json:"first_seen_at"`
}

func toFinding(f dbgen.CtFinding, email *string) Finding {
	var until *string
	if f.ExceptionUntil != nil {
		s := f.ExceptionUntil.Format("2006-01-02")
		until = &s
	}
	return Finding{ID: f.FindingID, Provider: f.Provider, Source: f.Source, RecommendationID: f.RecommendationID, Category: f.Category, AccountID: f.AccountID,
		Region: f.Region, ResourceID: f.ResourceID, ResourceARN: f.ResourceArn, ResourceType: f.ResourceType,
		ActionType: f.ActionType, CurrentSummary: f.CurrentSummary, RecommendedSummary: f.RecommendedSummary,
		Currency: f.Currency, MonthlyCost: f.MonthlyCost.Round(2, money.HalfEven), MonthlySavings: f.MonthlySavings.Round(2, money.HalfEven),
		SavingsPercent: f.SavingsPercent, Effort: f.ImplementationEffort, RestartNeeded: f.RestartNeeded,
		RollbackPossible: f.RollbackPossible, Origin: f.Origin, SourceRefreshedAt: f.SourceRefreshedAt, Counted: f.Counted,
		Owner: f.OwnerValue, OwnerUserID: f.OwnerUserID, OwnerEmail: email, Classification: f.Classification,
		Verification: f.Verification, Evidence: f.Evidence, Status: f.Status, StatusNote: f.StatusNote,
		ExceptionUntil: until, Tags: f.Tags, FirstSeenAt: f.FirstSeenAt}
}

// Service serves the optimization API.
type Service struct {
	Pool     *pgxpool.Pool
	Identity *identity.Service
	// Plans binds approvals and outcomes to playbook plans (ADR-0017); nil
	// when the deployment has no remediation mode.
	Plans PlanGate
}

// PlanBinding is what the approval of an action with a plan covers: the
// plan, by its hash, and the playbook version it was built from.
type PlanBinding struct {
	PlanID   string `json:"plan_id"`
	PlanHash string `json:"plan_hash"`
	Playbook string `json:"playbook"` // id@version
}

// PlanGate connects actions to their playbook plans. The action keeps its
// own lifecycle and approval flow; the gate only adds what a plan needs at
// three points, in the transaction of the action's change.
type PlanGate interface {
	// BeforeSubmit returns the binding of the action's current plan, nil
	// when the action has none, or an error when the plan cannot be approved.
	BeforeSubmit(ctx context.Context, q *dbgen.Queries, a dbgen.CtAction) (*PlanBinding, error)
	// OnApproval refuses an approval whose plan is no longer the action's
	// plan, records how long the approval is valid and returns details for
	// the audit event.
	OnApproval(ctx context.Context, q *dbgen.Queries, a dbgen.CtAction, bound *PlanBinding) (map[string]any, error)
	// AfterOutcome records what operations did as an execution of the plan
	// and asks for its verification.
	AfterOutcome(ctx context.Context, q *dbgen.Queries, actor identity.Actor, a dbgen.CtAction, o Outcome) error
}

// Filter selects findings.
type Filter struct {
	Statuses            []string
	OwnerUserID         string
	AccountID           string
	IncludeAlternatives bool
	Limit               int
}

// Statuses of a finding.
var Statuses = []string{"open", "awaiting_owner", "accepted", "rejected", "excepted", "actioned", "resolved"}

// List returns active findings, largest savings first.
func (s *Service) List(ctx context.Context, tenant tenancy.ID, f Filter) ([]Finding, error) {
	for _, st := range f.Statuses {
		if !slices.Contains(Statuses, st) {
			return nil, fmt.Errorf("%w: unknown status %q", ErrInvalid, st)
		}
	}
	if f.Statuses == nil {
		f.Statuses = []string{}
	}
	if f.Limit == 0 {
		f.Limit = 200
	}
	var owner *string
	if f.OwnerUserID != "" {
		owner = &f.OwnerUserID
	}
	out := []Finding{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListFindings(ctx, dbgen.ListFindingsParams{IncludeAlternatives: f.IncludeAlternatives, Statuses: f.Statuses,
			OwnerUserID: owner, AccountID: f.AccountID, MaxRows: int32(min(max(f.Limit, 1), 1000))})
		for _, r := range rows {
			out = append(out, toFinding(findingOf(r), r.OwnerEmail))
		}
		return err
	})
	return out, err
}

func findingOf(r dbgen.ListFindingsRow) dbgen.CtFinding {
	return dbgen.CtFinding{TenantID: r.TenantID, FindingID: r.FindingID, Source: r.Source, SourceID: r.SourceID,
		RecommendationID: r.RecommendationID, ResourceKey: r.ResourceKey, Category: r.Category, AccountID: r.AccountID,
		Region: r.Region, ResourceID: r.ResourceID, ResourceArn: r.ResourceArn, ResourceType: r.ResourceType,
		ActionType: r.ActionType, CurrentSummary: r.CurrentSummary, RecommendedSummary: r.RecommendedSummary,
		RecommendedResourceType: r.RecommendedResourceType, Currency: r.Currency, MonthlyCost: r.MonthlyCost,
		MonthlySavings: r.MonthlySavings, SavingsPercent: r.SavingsPercent, ImplementationEffort: r.ImplementationEffort,
		RestartNeeded: r.RestartNeeded, RollbackPossible: r.RollbackPossible, LookbackDays: r.LookbackDays, Tags: r.Tags,
		Origin: r.Origin, SourceRefreshedAt: r.SourceRefreshedAt, Counted: r.Counted, Active: r.Active,
		OwnerValue: r.OwnerValue, OwnerUserID: r.OwnerUserID, Classification: r.Classification,
		Verification: r.Verification, Evidence: r.Evidence, EvidenceAt: r.EvidenceAt, Status: r.Status,
		StatusNote: r.StatusNote, StatusBy: r.StatusBy, StatusAt: r.StatusAt, ExceptionUntil: r.ExceptionUntil,
		FirstSeenAt: r.FirstSeenAt, LastSeenAt: r.LastSeenAt}
}

// Alternative is another recommendation for the same resource, not counted.
type Alternative struct {
	FindingID          string        `json:"finding_id"`
	RecommendationID   string        `json:"recommendation_id"`
	ActionType         string        `json:"action_type"`
	MonthlySavings     money.Decimal `json:"monthly_savings"`
	Counted            bool          `json:"counted"`
	RecommendedSummary string        `json:"recommended_summary"`
}

// Get returns a finding and every recommendation for its resource.
func (s *Service) Get(ctx context.Context, tenant tenancy.ID, id string) (Finding, []Alternative, error) {
	var (
		f    Finding
		alts = []Alternative{}
	)
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		r, err := q.GetFinding(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		f = toFinding(dbgen.CtFinding{TenantID: r.TenantID, FindingID: r.FindingID, Source: r.Source, SourceID: r.SourceID,
			RecommendationID: r.RecommendationID, ResourceKey: r.ResourceKey, Category: r.Category, AccountID: r.AccountID,
			Region: r.Region, ResourceID: r.ResourceID, ResourceArn: r.ResourceArn, ResourceType: r.ResourceType,
			ActionType: r.ActionType, CurrentSummary: r.CurrentSummary, RecommendedSummary: r.RecommendedSummary,
			Currency: r.Currency, MonthlyCost: r.MonthlyCost, MonthlySavings: r.MonthlySavings, SavingsPercent: r.SavingsPercent,
			ImplementationEffort: r.ImplementationEffort, RestartNeeded: r.RestartNeeded, RollbackPossible: r.RollbackPossible,
			Tags: r.Tags, Origin: r.Origin, SourceRefreshedAt: r.SourceRefreshedAt, Counted: r.Counted, OwnerValue: r.OwnerValue,
			OwnerUserID: r.OwnerUserID, Classification: r.Classification, Verification: r.Verification, Evidence: r.Evidence,
			Status: r.Status, StatusNote: r.StatusNote, ExceptionUntil: r.ExceptionUntil, FirstSeenAt: r.FirstSeenAt}, r.OwnerEmail)
		rows, err := q.ListFindingsByResource(ctx, r.ResourceKey)
		for _, a := range rows {
			alts = append(alts, Alternative{FindingID: a.FindingID, RecommendationID: a.RecommendationID, ActionType: a.ActionType,
				MonthlySavings: a.MonthlySavings.Round(2, money.HalfEven), Counted: a.Counted, RecommendedSummary: a.RecommendedSummary})
		}
		return err
	})
	return f, alts, err
}

// SummaryLine is the counted savings of one category and status.
type SummaryLine struct {
	Category       string        `json:"category"`
	Status         string        `json:"status"`
	Currency       string        `json:"currency"`
	Findings       int64         `json:"findings"`
	MonthlySavings money.Decimal `json:"monthly_savings"`
}

// Summary returns counted savings by category and status. Each resource
// contributes once; commitments are listed separately because they can
// overlap with rightsizing of the same usage.
func (s *Service) Summary(ctx context.Context, tenant tenancy.ID) ([]SummaryLine, error) {
	out := []SummaryLine{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.SummarizeFindings(ctx)
		for _, r := range rows {
			out = append(out, SummaryLine{Category: r.Category, Status: r.Status, Currency: r.Currency, Findings: r.Findings,
				MonthlySavings: r.MonthlySavings.Round(2, money.HalfEven)})
		}
		return err
	})
	return out, err
}

func (s *Service) audit(ctx context.Context, q *dbgen.Queries, actor identity.Actor, action, targetType, id string, details map[string]any) error {
	return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, Action: action,
		TargetType: targetType, TargetID: id, RequestID: actor.RequestID, Details: details})
}

// RequestOwner asks the resource's owner to answer an open finding.
func (s *Service) RequestOwner(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id, note string) error {
	if len(note) > 1000 {
		return fmt.Errorf("%w: note is too long", ErrInvalid)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		f, err := q.GetFindingForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if f.Status != "open" || !f.Active {
			return ErrState
		}
		if f.OwnerUserID == nil {
			return fmt.Errorf("%w: the finding has no owner; set the owner tag or a mapping", ErrInvalid)
		}
		if err := q.SetFindingStatus(ctx, dbgen.SetFindingStatusParams{FindingID: id, Status: "awaiting_owner",
			StatusNote: nullable(note), StatusBy: &actor.UserID}); err != nil {
			return err
		}
		if err := s.audit(ctx, q, actor, "findings.owner_requested", "finding", id, map[string]any{"note": note}); err != nil {
			return err
		}
		owner, err := q.GetUser(ctx, *f.OwnerUserID)
		if err != nil {
			return err
		}
		_, err = events.Emit(ctx, q, events.Event{Type: events.OwnerRequested, SubjectType: "finding", SubjectID: id,
			Payload: map[string]any{"finding_id": id, "owner_email": owner.Email, "account_id": f.AccountID, "region": f.Region,
				"resource_type": f.ResourceType, "resource_id": f.ResourceID, "action_type": f.ActionType,
				"monthly_savings": f.MonthlySavings.Round(2, money.HalfEven), "currency": f.Currency, "summary": note}})
		return err
	})
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Response is an owner's answer to a finding.
type Response struct {
	Decision string `json:"decision"` // accept, reject, exception, reopen
	Note     string `json:"note"`
	Until    string `json:"until"` // YYYY-MM-DD, for exception
}

// Respond records an answer. Owners answer for their own resources; analysts
// (findings:manage) for any, and only they may reopen a finding.
func (s *Service) Respond(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, r Response) error {
	if len(r.Note) > 1000 {
		return fmt.Errorf("%w: note is too long", ErrInvalid)
	}
	var (
		status string
		until  *time.Time
	)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	switch r.Decision {
	case "accept":
		status = "accepted"
	case "reject":
		status = "rejected"
		if strings.TrimSpace(r.Note) == "" {
			return fmt.Errorf("%w: a rejection needs a reason", ErrInvalid)
		}
	case "exception":
		status = "excepted"
		t, err := time.Parse("2006-01-02", r.Until)
		if err != nil || !t.After(today) || t.After(today.AddDate(1, 0, 0)) {
			return fmt.Errorf("%w: until must be a date within the next year", ErrInvalid)
		}
		if strings.TrimSpace(r.Note) == "" {
			return fmt.Errorf("%w: an exception needs a reason", ErrInvalid)
		}
		until = &t
	case "reopen":
		status = "open"
		if !perms[rbac.FindingsManage] {
			return ErrForbidden
		}
	default:
		return fmt.Errorf("%w: decision must be accept, reject, exception or reopen", ErrInvalid)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		f, err := q.GetFindingForUpdate(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		isOwner := f.OwnerUserID != nil && *f.OwnerUserID == actor.UserID
		if !perms[rbac.FindingsManage] && !isOwner {
			return ErrForbidden
		}
		allowed := map[string][]string{
			"accepted": {"open", "awaiting_owner"}, "rejected": {"open", "awaiting_owner"},
			"excepted": {"open", "awaiting_owner", "accepted"}, "open": {"rejected", "excepted", "accepted"},
		}[status]
		if !slices.Contains(allowed, f.Status) || !f.Active {
			return ErrState
		}
		if err := q.SetFindingStatus(ctx, dbgen.SetFindingStatusParams{FindingID: id, Status: status, StatusNote: nullable(r.Note),
			StatusBy: &actor.UserID, ExceptionUntil: until}); err != nil {
			return err
		}
		return s.audit(ctx, q, actor, "findings."+r.Decision, "finding", id, map[string]any{
			"note": r.Note, "until": r.Until, "as_owner": isOwner, "previous_status": f.Status})
	})
}

// Owners is the owner configuration of a tenant.
type Owners struct {
	TagKey   string         `json:"tag_key"`
	Mappings []OwnerMapping `json:"mappings"`
}

// OwnerMapping maps a tag value to a user by e-mail.
type OwnerMapping struct {
	TagValue string `json:"tag_value"`
	Email    string `json:"email"`
}

// GetOwners returns the owner configuration.
func (s *Service) GetOwners(ctx context.Context, tenant tenancy.ID) (Owners, error) {
	o := Owners{Mappings: []OwnerMapping{}}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		st, err := q.GetTenantSetting(ctx, OwnerTagSetting)
		switch {
		case err == nil:
			_ = json.Unmarshal(st.Value, &o.TagKey)
		case !db.IsNotFound(err):
			return err
		}
		rows, err := q.ListOwnerMappings(ctx)
		for _, r := range rows {
			o.Mappings = append(o.Mappings, OwnerMapping{TagValue: r.TagValue, Email: r.Email})
		}
		return err
	})
	return o, err
}

// SetOwners replaces the owner configuration and re-resolves every finding's owner.
func (s *Service) SetOwners(ctx context.Context, tenant tenancy.ID, actor identity.Actor, o Owners) error {
	o.TagKey = strings.TrimSpace(o.TagKey)
	if len(o.TagKey) > 128 || len(o.Mappings) > 2000 {
		return fmt.Errorf("%w: tag key or mapping list too long", ErrInvalid)
	}
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		users, err := q.ListUserEmails(ctx)
		if err != nil {
			return err
		}
		byEmail := map[string]string{}
		for _, u := range users {
			byEmail[u.Email] = u.UserID
		}
		raw, err := json.Marshal(o.TagKey)
		if err != nil {
			return err
		}
		if _, err := q.UpsertTenantSetting(ctx, dbgen.UpsertTenantSettingParams{Key: OwnerTagSetting, Value: raw}); err != nil {
			return err
		}
		if err := q.DeleteOwnerMappings(ctx); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, m := range o.Mappings {
			v := strings.TrimSpace(m.TagValue)
			id, ok := byEmail[strings.ToLower(strings.TrimSpace(m.Email))]
			switch {
			case v == "" || len(v) > 256 || seen[v]:
				return fmt.Errorf("%w: tag value %q is empty, too long or repeated", ErrInvalid, v)
			case !ok:
				return fmt.Errorf("%w: no active user with e-mail %q", ErrInvalid, m.Email)
			}
			seen[v] = true
			if err := q.InsertOwnerMapping(ctx, dbgen.InsertOwnerMappingParams{TagValue: v, UserID: id}); err != nil {
				return err
			}
		}
		if _, err := q.ResolveFindingOwners(ctx, o.TagKey); err != nil {
			return err
		}
		return s.audit(ctx, q, actor, "findings.owners_configured", "tenant", tenant.String(),
			map[string]any{"tag_key": o.TagKey, "mappings": len(o.Mappings)})
	})
}

// ---- actions -------------------------------------------------------------------

// Action is a proposed change as shown to users.
type Action struct {
	ID                 string        `json:"action_id"`
	FindingID          string        `json:"finding_id"`
	Summary            string        `json:"summary"`
	Risk               string        `json:"risk"`
	Reversible         bool          `json:"reversible"`
	PlannedDate        *string       `json:"planned_date,omitempty"`
	Status             string        `json:"status"`
	ProposedBy         string        `json:"proposed_by"`
	ProposedByEmail    string        `json:"proposed_by_email,omitempty"`
	ProposedAt         time.Time     `json:"proposed_at"`
	ApprovalRequestID  *string       `json:"approval_request_id,omitempty"`
	ChangeRef          *string       `json:"change_ref,omitempty"`
	OutcomeNote        *string       `json:"outcome_note,omitempty"`
	OutcomeAt          *time.Time    `json:"outcome_at,omitempty"`
	AccountID          string        `json:"account_id"`
	Region             string        `json:"region"`
	ResourceID         string        `json:"resource_id"`
	ResourceType       string        `json:"resource_type"`
	ActionType         string        `json:"action_type"`
	RecommendedSummary string        `json:"recommended_summary"`
	MonthlySavings     money.Decimal `json:"monthly_savings"`
	Currency           string        `json:"currency"`
	// The action's current playbook plan and how long its approval is valid
	// (ADR-0017); unset for actions without a plan.
	PlanID        *string    `json:"plan_id,omitempty"`
	ApprovedUntil *time.Time `json:"approved_until,omitempty"`
}

func dateText(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format("2006-01-02")
	return &s
}

// ProposeInput creates an action.
type ProposeInput struct {
	Summary     string `json:"summary"`
	PlannedDate string `json:"planned_date"` // optional YYYY-MM-DD
}

// Propose creates an action for an accepted finding. Risk and reversibility
// come from the recommendation (rollback possible, restart needed).
func (s *Service) Propose(ctx context.Context, tenant tenancy.ID, actor identity.Actor, findingID string, in ProposeInput) (Action, error) {
	in.Summary = strings.TrimSpace(in.Summary)
	if in.Summary == "" || len(in.Summary) > 1000 {
		return Action{}, fmt.Errorf("%w: summary must have 1 to 1000 characters", ErrInvalid)
	}
	var planned *time.Time
	if in.PlannedDate != "" {
		t, err := time.Parse("2006-01-02", in.PlannedDate)
		if err != nil {
			return Action{}, fmt.Errorf("%w: planned_date must be YYYY-MM-DD", ErrInvalid)
		}
		planned = &t
	}
	var out Action
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		f, err := q.GetFindingForUpdate(ctx, findingID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if f.Status != "accepted" || !f.Active {
			return fmt.Errorf("%w: the owner must accept the finding first", ErrState)
		}
		a, err := q.CreateAction(ctx, dbgen.CreateActionParams{FindingID: findingID, Summary: in.Summary,
			Risk: Risk(f.RollbackPossible, f.RestartNeeded), Reversible: f.RollbackPossible, PlannedDate: planned, ProposedBy: actor.UserID})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return fmt.Errorf("%w: the finding already has an open action", ErrState)
		}
		if err != nil {
			return err
		}
		out = Action{ID: a.ActionID, FindingID: findingID, Summary: a.Summary, Risk: a.Risk, Reversible: a.Reversible,
			PlannedDate: dateText(a.PlannedDate), Status: a.Status, ProposedBy: a.ProposedBy, ProposedAt: a.ProposedAt,
			AccountID: f.AccountID, Region: f.Region, ResourceID: f.ResourceID, ResourceType: f.ResourceType, ActionType: f.ActionType,
			RecommendedSummary: f.RecommendedSummary, MonthlySavings: f.MonthlySavings.Round(2, money.HalfEven), Currency: f.Currency}
		return s.audit(ctx, q, actor, "actions.proposed", "action", a.ActionID, map[string]any{
			"finding_id": findingID, "summary": in.Summary, "risk": a.Risk, "reversible": a.Reversible})
	})
	return out, err
}

type actionPayload struct {
	ActionID  string        `json:"action_id"`
	FindingID string        `json:"finding_id"`
	Resource  string        `json:"resource"`
	Action    string        `json:"action_type"`
	Savings   money.Decimal `json:"monthly_savings"`
	Currency  string        `json:"currency"`
	Risk      string        `json:"risk"`
	// Plan is set when the action has a playbook plan: the approver decides
	// on exactly this plan.
	Plan *PlanBinding `json:"plan,omitempty"`
}

// Submit asks for approval of a proposed action; only its proposer may.
func (s *Service) Submit(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string) (identity.Approval, error) {
	var out identity.Approval
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		a, err := q.GetActionForUpdate(ctx, actionID)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if a.ProposedBy != actor.UserID {
			return fmt.Errorf("%w: only the person who proposed the action can submit it", ErrForbidden)
		}
		if a.Status != "proposed" {
			return ErrState
		}
		f, err := q.GetFindingForUpdate(ctx, a.FindingID)
		if err != nil {
			return err
		}
		var bound *PlanBinding
		if s.Plans != nil {
			if bound, err = s.Plans.BeforeSubmit(ctx, q, a); err != nil {
				return err
			}
		}
		summary := fmt.Sprintf("%s %s %s/%s: %s (%s %s/month, risk %s)", f.ActionType, f.ResourceType, f.AccountID, f.ResourceID,
			a.Summary, f.MonthlySavings.StringFixed(2, money.HalfEven), f.Currency, a.Risk)
		if bound != nil {
			summary = fmt.Sprintf("[%s, plan %s] %s", bound.Playbook, bound.PlanHash[:min(12, len(bound.PlanHash))], summary)
		}
		out, err = s.Identity.RequestApproval(ctx, q, actor, identity.KindOptimizationAction, summary, actionPayload{
			ActionID: a.ActionID, FindingID: f.FindingID, Resource: f.ResourceKey, Action: f.ActionType,
			Savings: f.MonthlySavings.Round(2, money.HalfEven), Currency: f.Currency, Risk: a.Risk, Plan: bound})
		if err != nil {
			return err
		}
		return q.SetActionSubmitted(ctx, dbgen.SetActionSubmittedParams{ActionID: actionID, ApprovalRequestID: &out.ID})
	})
	return out, err
}

// ApprovalKind is the maker-checker handler of optimization actions.
func (s *Service) ApprovalKind() identity.ApprovalKind {
	return identity.ApprovalKind{Permission: rbac.ActionsApprove, Apply: s.applyDecision}
}

func (s *Service) applyDecision(ctx context.Context, q *dbgen.Queries, actor identity.Actor, req identity.Approval, approved bool) error {
	var p actionPayload
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return err
	}
	a, err := q.GetActionForUpdate(ctx, p.ActionID)
	if err != nil {
		return err
	}
	if a.ProposedBy == actor.UserID {
		return identity.ErrSelfApproval
	}
	if a.Status != "pending_approval" || a.ApprovalRequestID == nil || *a.ApprovalRequestID != req.ID {
		return identity.ErrNotPending
	}
	status := "rejected"
	if approved {
		status = "approved"
	}
	details := map[string]any{"approval_request_id": req.ID}
	if approved && s.Plans != nil {
		bound, err := s.Plans.OnApproval(ctx, q, a, p.Plan)
		if err != nil {
			return err
		}
		for k, v := range bound {
			details[k] = v
		}
	}
	if err := q.SetActionStatus(ctx, dbgen.SetActionStatusParams{ActionID: a.ActionID, Status: status}); err != nil {
		return err
	}
	if err := s.audit(ctx, q, actor, "actions."+status, "action", a.ActionID, details); err != nil {
		return err
	}
	if !approved {
		return nil
	}
	f, err := q.GetFindingForUpdate(ctx, a.FindingID)
	if err != nil {
		return err
	}
	_, err = events.Emit(ctx, q, events.Event{Type: events.ActionApproved, SubjectType: "action", SubjectID: a.ActionID,
		Payload: map[string]any{"action_id": a.ActionID, "finding_id": f.FindingID, "account_id": f.AccountID, "region": f.Region,
			"resource_type": f.ResourceType, "resource_id": f.ResourceID, "action_type": f.ActionType, "summary": a.Summary,
			"monthly_savings": f.MonthlySavings.Round(2, money.HalfEven), "currency": f.Currency, "risk": a.Risk}})
	return err
}

// Outcome is what operations record after the customer's change process.
type Outcome struct {
	Status    string `json:"status"` // implemented, rolled_back, cancelled
	ChangeRef string `json:"change_ref"`
	Note      string `json:"note"`
}

// RecordOutcome records the result of an approved action.
func (s *Service) RecordOutcome(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, o Outcome) error {
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		a, err := ApplyOutcome(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: actor.UserID, RequestID: actor.RequestID},
			actor.UserID, actionID, o, nil)
		if err != nil {
			return err
		}
		if s.Plans != nil {
			return s.Plans.AfterOutcome(ctx, q, actor, a, o)
		}
		return nil
	})
}

// ApplyOutcome records the result of an action in the transaction of q:
// the action's status, its finding's status and the audit event. who names
// the audit actor (a user through the API, or the system after an automation
// that userID requested); userID is recorded as the person behind the outcome.
// It returns the action as it was before the change. The action's status is
// the only record of "implemented": executions are the history of how.
func ApplyOutcome(ctx context.Context, q *dbgen.Queries, who audit.Event, userID, actionID string, o Outcome, details map[string]any) (dbgen.CtAction, error) {
	if len(o.ChangeRef) > 200 || len(o.Note) > 1000 {
		return dbgen.CtAction{}, fmt.Errorf("%w: change_ref or note too long", ErrInvalid)
	}
	from := map[string]string{"implemented": "approved", "rolled_back": "implemented", "cancelled": "approved"}[o.Status]
	if from == "" {
		return dbgen.CtAction{}, fmt.Errorf("%w: status must be implemented, rolled_back or cancelled", ErrInvalid)
	}
	if o.Status == "implemented" && strings.TrimSpace(o.ChangeRef) == "" {
		return dbgen.CtAction{}, fmt.Errorf("%w: change_ref (the customer's change ticket) is required", ErrInvalid)
	}
	a, err := q.GetActionForUpdate(ctx, actionID)
	if db.IsNotFound(err) {
		return dbgen.CtAction{}, ErrNotFound
	}
	if err != nil {
		return dbgen.CtAction{}, err
	}
	if a.Status != from {
		return a, ErrState
	}
	if err := q.SetActionOutcome(ctx, dbgen.SetActionOutcomeParams{ActionID: actionID, Status: o.Status,
		ChangeRef: nullable(o.ChangeRef), OutcomeNote: nullable(o.Note), OutcomeBy: &userID}); err != nil {
		return a, err
	}
	next := map[string]string{"implemented": "actioned", "rolled_back": "accepted", "cancelled": "accepted"}[o.Status]
	if err := q.SetFindingStatus(ctx, dbgen.SetFindingStatusParams{FindingID: a.FindingID, Status: next,
		StatusNote: nullable("action " + o.Status), StatusBy: &userID}); err != nil {
		return a, err
	}
	who.Action, who.TargetType, who.TargetID = "actions."+o.Status, "action", actionID
	who.Details = map[string]any{"change_ref": o.ChangeRef, "note": o.Note}
	for k, v := range details {
		who.Details[k] = v
	}
	return a, audit.Record(ctx, q, who)
}

// Actions lists actions with the given statuses (all when empty).
func (s *Service) Actions(ctx context.Context, tenant tenancy.ID, statuses []string, limit int) ([]Action, error) {
	if statuses == nil {
		statuses = []string{}
	}
	out := []Action{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListActions(ctx, dbgen.ListActionsParams{Statuses: statuses, MaxRows: int32(min(max(limit, 1), 1000))})
		for _, r := range rows {
			out = append(out, Action{ID: r.ActionID, FindingID: r.FindingID, Summary: r.Summary, Risk: r.Risk, Reversible: r.Reversible,
				PlannedDate: dateText(r.PlannedDate), Status: r.Status, ProposedBy: r.ProposedBy, ProposedByEmail: r.ProposedByEmail,
				ProposedAt: r.ProposedAt, ApprovalRequestID: r.ApprovalRequestID, ChangeRef: r.ChangeRef, OutcomeNote: r.OutcomeNote,
				OutcomeAt: r.OutcomeAt, AccountID: r.AccountID, Region: r.Region, ResourceID: r.ResourceID, ResourceType: r.ResourceType,
				ActionType: r.ActionType, RecommendedSummary: r.RecommendedSummary,
				MonthlySavings: r.MonthlySavings.Round(2, money.HalfEven), Currency: r.Currency,
				PlanID: r.PlanID, ApprovedUntil: r.ApprovedUntil})
		}
		return err
	})
	return out, err
}

// ExportApproved writes the approved actions as CSV, the hand-off to the
// customer's change process.
func (s *Service) ExportApproved(ctx context.Context, tenant tenancy.ID) ([]byte, error) {
	list, err := s.Actions(ctx, tenant, []string{"approved"}, 1000)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"action_id", "finding_id", "account_id", "region", "resource_type", "resource_id", "action_type",
		"recommended", "summary", "monthly_savings", "currency", "risk", "reversible", "planned_date", "approval_request_id"})
	for _, a := range list {
		planned, approval := "", ""
		if a.PlannedDate != nil {
			planned = *a.PlannedDate
		}
		if a.ApprovalRequestID != nil {
			approval = *a.ApprovalRequestID
		}
		row := []string{a.ID, a.FindingID, a.AccountID, a.Region, a.ResourceType, a.ResourceID, a.ActionType,
			a.RecommendedSummary, a.Summary, a.MonthlySavings.String(), a.Currency, a.Risk, fmt.Sprint(a.Reversible), planned, approval}
		for i := range row {
			row[i] = csvSafe(row[i])
		}
		_ = w.Write(row)
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}
