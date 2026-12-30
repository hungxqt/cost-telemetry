// Package notify delivers business events to the notification channels of a
// tenant (F16): e-mail (also the way into an ITSM that accepts e-mail), a
// signed JSON webhook, or a Microsoft Teams workflow webhook.
//
// The dispatcher of internal/events routes each event to the matching
// channels, creating one delivery and one notify.deliver job per channel in
// the dispatch transaction. The job sends the message and retries with
// backoff. Webhook and Teams URLs must match the hosts that the operator
// allows for the cell (CT_NOTIFY_WEBHOOK_HOSTS); a cell without allowed hosts
// sends e-mail only. This keeps outbound destinations under the operator's
// control and rules out requests to internal addresses.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Channel kinds.
const (
	KindEmail   = "email"
	KindWebhook = "webhook"
	KindTeams   = "teams"
)

// DeliverKind is the job that sends one delivery.
const DeliverKind = "notify.deliver"

// EventTypes lists the event types a channel can subscribe to.
var EventTypes = []string{
	events.AnomalyDetected, events.BudgetThresholdCrossed, events.BudgetVersionApproved,
	events.ApprovalRequested, events.ApprovalDecided, events.IngestRunFailed, events.SourceUnhealthy,
	events.FindingsRefreshed, events.OwnerRequested, events.ActionApproved,
	events.PeriodLocked, events.PeriodRestated, events.ReportReady,
	events.TicketAssigned, events.TicketSLABreached, events.SavingsCheck,
	events.ExecutionFinished, events.ExecutionVerified, events.RemediationKillSwitch,
}

// Errors returned to the API.
var (
	ErrInvalid  = errors.New("notify: invalid request")
	ErrNotFound = errors.New("notify: not found")
)

// Channel is a channel as shown to administrators. Target is masked for
// webhooks, whose URLs often carry a secret.
type Channel struct {
	ID          string    `json:"channel_id"`
	Kind        string    `json:"kind"`
	Name        string    `json:"display_name"`
	Target      string    `json:"target"`
	EventTypes  []string  `json:"event_types"`
	MinSeverity string    `json:"min_severity"`
	Locale      string    `json:"locale"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func toChannel(r dbgen.CtNotificationChannel) Channel {
	target := r.Target
	if r.Kind != KindEmail {
		target = maskURL(target)
	}
	return Channel{ID: r.ChannelID, Kind: r.Kind, Name: r.DisplayName, Target: target, EventTypes: r.EventTypes,
		MinSeverity: r.MinSeverity, Locale: r.Locale, Enabled: r.Enabled, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// maskURL keeps the scheme and host of a URL.
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "***"
	}
	return u.Scheme + "://" + u.Host + "/***"
}

// Policy is what the operator allows for the cell's channels.
type Policy struct {
	// WebhookHosts are host names ("hooks.example.com") or suffix patterns
	// ("*.example.com") that webhook and teams URLs may use.
	WebhookHosts []string
	// AllowHTTP permits http:// URLs; only in local development.
	AllowHTTP bool
	// EmailEnabled is false when the cell has no e-mail transport.
	EmailEnabled bool
}

// HostAllowed reports whether host matches one of patterns.
func HostAllowed(host string, patterns []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if suffix, ok := strings.CutPrefix(p, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if p != "" && host == p {
			return true
		}
	}
	return false
}

// checkURL validates a webhook or teams URL against the policy.
func (p Policy) checkURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.User != nil:
		return fmt.Errorf("%w: target must be an absolute URL without credentials", ErrInvalid)
	case u.Scheme != "https" && (!p.AllowHTTP || u.Scheme != "http"):
		return fmt.Errorf("%w: target must use https", ErrInvalid)
	case len(p.WebhookHosts) == 0:
		return fmt.Errorf("%w: this cell allows no webhook hosts (CT_NOTIFY_WEBHOOK_HOSTS)", ErrInvalid)
	case !HostAllowed(u.Hostname(), p.WebhookHosts):
		return fmt.Errorf("%w: host %s is not allowed for this cell", ErrInvalid, u.Hostname())
	}
	return nil
}

var emailPattern = regexp.MustCompile(`^[^@\s,;<>]{1,64}@[A-Za-z0-9.-]{1,255}\.[A-Za-z]{2,}$`)

// parseRecipients splits a comma-separated list of e-mail addresses.
func parseRecipients(s string) ([]string, error) {
	var out []string
	for _, a := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		a = strings.ToLower(strings.TrimSpace(a))
		if !emailPattern.MatchString(a) {
			return nil, fmt.Errorf("%w: %q is not an e-mail address", ErrInvalid, a)
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 || len(out) > 20 {
		return nil, fmt.Errorf("%w: give 1 to 20 e-mail addresses", ErrInvalid)
	}
	return out, nil
}

// ChannelInput creates a channel.
type ChannelInput struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"display_name"`
	Target      string   `json:"target"`
	EventTypes  []string `json:"event_types"`
	MinSeverity string   `json:"min_severity"`
	Locale      string   `json:"locale"`
}

// ChannelPatch changes a channel; nil fields stay unchanged.
type ChannelPatch struct {
	Name        *string   `json:"display_name"`
	EventTypes  *[]string `json:"event_types"`
	MinSeverity *string   `json:"min_severity"`
	Locale      *string   `json:"locale"`
	Enabled     *bool     `json:"enabled"`
}

func validateCommon(name string, types []string, severity, locale string) error {
	switch {
	case strings.TrimSpace(name) == "" || len(name) > 200:
		return fmt.Errorf("%w: display_name must have 1 to 200 characters", ErrInvalid)
	case severity != events.Info && severity != events.Warning && severity != events.Critical:
		return fmt.Errorf("%w: min_severity must be info, warning or critical", ErrInvalid)
	case locale != "en" && locale != "vi":
		return fmt.Errorf("%w: locale must be en or vi", ErrInvalid)
	}
	for _, t := range types {
		if !slices.Contains(EventTypes, t) {
			return fmt.Errorf("%w: unknown event type %q", ErrInvalid, t)
		}
	}
	return nil
}

// Actor identifies who changes channels, for audit.
type Actor struct {
	UserID    string
	RequestID string
}

func (a Actor) event(action, id string, details map[string]any) audit.Event {
	actorType, actorID := audit.ActorUser, a.UserID
	if actorID == "" {
		actorType, actorID = audit.ActorSystem, "system"
	}
	return audit.Event{ActorType: actorType, ActorID: actorID, Action: action, TargetType: "notification_channel",
		TargetID: id, RequestID: a.RequestID, Details: details}
}

// Service manages the channels of a tenant.
type Service struct {
	Pool   *pgxpool.Pool
	Policy Policy
}

// List returns the tenant's channels.
func (s *Service) List(ctx context.Context, tenant tenancy.ID) ([]Channel, error) {
	out := []Channel{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListNotificationChannels(ctx)
		for _, r := range rows {
			out = append(out, toChannel(r))
		}
		return err
	})
	return out, err
}

// Create adds a channel. For webhooks it returns the signing secret, which
// is shown only this once.
func (s *Service) Create(ctx context.Context, tenant tenancy.ID, actor Actor, in ChannelInput) (Channel, string, error) {
	if in.MinSeverity == "" {
		in.MinSeverity = events.Info
	}
	if in.Locale == "" {
		in.Locale = "en"
	}
	if in.EventTypes == nil {
		in.EventTypes = []string{}
	}
	if err := validateCommon(in.Name, in.EventTypes, in.MinSeverity, in.Locale); err != nil {
		return Channel{}, "", err
	}
	in.Target = strings.TrimSpace(in.Target)
	var secret *string
	switch in.Kind {
	case KindEmail:
		if !s.Policy.EmailEnabled {
			return Channel{}, "", fmt.Errorf("%w: this cell has no e-mail transport (CT_NOTIFY_EMAIL_TRANSPORT)", ErrInvalid)
		}
		list, err := parseRecipients(in.Target)
		if err != nil {
			return Channel{}, "", err
		}
		in.Target = strings.Join(list, ",")
	case KindWebhook, KindTeams:
		if err := s.Policy.checkURL(in.Target); err != nil {
			return Channel{}, "", err
		}
		if in.Kind == KindWebhook {
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			v := base64.RawURLEncoding.EncodeToString(b)
			secret = &v
		}
	default:
		return Channel{}, "", fmt.Errorf("%w: kind must be email, webhook or teams", ErrInvalid)
	}
	var out Channel
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		var by *string
		if actor.UserID != "" {
			by = &actor.UserID
		}
		r, err := q.CreateNotificationChannel(ctx, dbgen.CreateNotificationChannelParams{Kind: in.Kind, DisplayName: strings.TrimSpace(in.Name),
			Target: in.Target, SigningSecret: secret, EventTypes: in.EventTypes, MinSeverity: in.MinSeverity, Locale: in.Locale, CreatedBy: by})
		if err != nil {
			return err
		}
		out = toChannel(r)
		return audit.Record(ctx, q, actor.event("notifications.channel_created", r.ChannelID, map[string]any{
			"kind": r.Kind, "name": r.DisplayName, "target": out.Target, "event_types": r.EventTypes, "min_severity": r.MinSeverity}))
	})
	if err != nil {
		return Channel{}, "", err
	}
	if secret == nil {
		return out, "", nil
	}
	return out, *secret, nil
}

// Update changes a channel's name, subscriptions, locale or state.
func (s *Service) Update(ctx context.Context, tenant tenancy.ID, actor Actor, id string, p ChannelPatch) (Channel, error) {
	var out Channel
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		cur, err := q.GetNotificationChannel(ctx, id)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		next := dbgen.UpdateNotificationChannelParams{ChannelID: id, DisplayName: cur.DisplayName, EventTypes: cur.EventTypes,
			MinSeverity: cur.MinSeverity, Locale: cur.Locale, Enabled: cur.Enabled}
		if p.Name != nil {
			next.DisplayName = strings.TrimSpace(*p.Name)
		}
		if p.EventTypes != nil {
			next.EventTypes = *p.EventTypes
			if next.EventTypes == nil {
				next.EventTypes = []string{}
			}
		}
		if p.MinSeverity != nil {
			next.MinSeverity = *p.MinSeverity
		}
		if p.Locale != nil {
			next.Locale = *p.Locale
		}
		if p.Enabled != nil {
			next.Enabled = *p.Enabled
		}
		if err := validateCommon(next.DisplayName, next.EventTypes, next.MinSeverity, next.Locale); err != nil {
			return err
		}
		r, err := q.UpdateNotificationChannel(ctx, next)
		if err != nil {
			return err
		}
		out = toChannel(r)
		return audit.Record(ctx, q, actor.event("notifications.channel_updated", id, map[string]any{
			"name": r.DisplayName, "event_types": r.EventTypes, "min_severity": r.MinSeverity, "locale": r.Locale, "enabled": r.Enabled}))
	})
	return out, err
}

// Delete removes a channel and its delivery history.
func (s *Service) Delete(ctx context.Context, tenant tenancy.ID, actor Actor, id string) error {
	return db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		n, err := q.DeleteNotificationChannel(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return audit.Record(ctx, q, actor.event("notifications.channel_deleted", id, nil))
	})
}

// Test emits a notification.test event that only the given channel receives.
func (s *Service) Test(ctx context.Context, tenant tenancy.ID, actor Actor, id string) (string, error) {
	var eventID string
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		if _, err := q.GetNotificationChannel(ctx, id); db.IsNotFound(err) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		var err error
		eventID, err = events.Emit(ctx, q, events.Event{Type: events.NotificationTest, SubjectType: "notification_channel",
			SubjectID: id, Payload: map[string]any{"channel_id": id}})
		if err != nil {
			return err
		}
		return audit.Record(ctx, q, actor.event("notifications.channel_tested", id, map[string]any{"event_id": eventID}))
	})
	return eventID, err
}

// Delivery is a delivery as shown to administrators.
type Delivery struct {
	ID          string     `json:"delivery_id"`
	Status      string     `json:"status"`
	Attempts    int        `json:"attempts"`
	LastError   *string    `json:"last_error,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	ChannelID   string     `json:"channel_id"`
	ChannelName string     `json:"channel_name"`
	Kind        string     `json:"kind"`
	EventID     string     `json:"event_id"`
	EventType   string     `json:"event_type"`
	Severity    string     `json:"severity"`
	SubjectID   string     `json:"subject_id"`
}

// Deliveries lists the latest deliveries.
func (s *Service) Deliveries(ctx context.Context, tenant tenancy.ID, limit int) ([]Delivery, error) {
	out := []Delivery{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListNotificationDeliveries(ctx, int32(min(max(limit, 1), 500)))
		for _, r := range rows {
			out = append(out, Delivery{ID: r.DeliveryID, Status: r.Status, Attempts: int(r.Attempts), LastError: r.LastError,
				CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt, ChannelID: r.ChannelID, ChannelName: r.ChannelName, Kind: r.Kind,
				EventID: r.EventID, EventType: r.EventType, Severity: r.Severity, SubjectID: r.SubjectID})
		}
		return err
	})
	return out, err
}

// Router routes events to channels; it implements events.Router.
type Router struct{}

// Route creates a delivery and a deliver job for every enabled channel that
// subscribes to the event's type and severity.
func (Router) Route(ctx context.Context, q *dbgen.Queries, e events.Envelope) error {
	channels, err := q.ListEnabledNotificationChannels(ctx)
	if err != nil {
		return err
	}
	testTarget := ""
	if e.Type == events.NotificationTest {
		testTarget = e.SubjectID
	}
	for _, c := range channels {
		if testTarget != "" {
			if c.ChannelID != testTarget {
				continue
			}
		} else if !matches(c, e) {
			continue
		}
		id, err := q.CreateNotificationDelivery(ctx, dbgen.CreateNotificationDeliveryParams{EventID: e.ID, ChannelID: c.ChannelID})
		if db.IsNotFound(err) {
			continue // already routed by an earlier dispatch
		}
		if err != nil {
			return err
		}
		if _, _, err := jobs.Enqueue(ctx, q, DeliverKind, deliverPayload{DeliveryID: id},
			jobs.Options{MaxAttempts: MaxAttempts, DedupeKey: "delivery:" + id}); err != nil {
			return err
		}
	}
	return nil
}

// MaxAttempts of one delivery: retries back off 10 s, 20 s ... about 42
// minutes in total, inside the one-hour target of NFR-FRS for anomalies.
const MaxAttempts = 8

func matches(c dbgen.CtNotificationChannel, e events.Envelope) bool {
	if events.SeverityRank(e.Severity) < events.SeverityRank(c.MinSeverity) {
		return false
	}
	return len(c.EventTypes) == 0 || slices.Contains(c.EventTypes, e.Type)
}

type deliverPayload struct {
	DeliveryID string `json:"delivery_id"`
}
