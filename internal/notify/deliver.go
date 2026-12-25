package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Mail is an e-mail message.
type Mail struct {
	To      []string
	Subject string
	Text    string
	HTML    string
}

// Mailer sends e-mail.
type Mailer interface {
	Send(ctx context.Context, m Mail) error
}

// Deliverer handles DeliverKind jobs.
type Deliverer struct {
	Pool      *pgxpool.Pool
	Mailer    Mailer       // nil: e-mail channels fail
	HTTP      *http.Client // default NewHTTPClient()
	Policy    Policy
	PublicURL string // base URL of the SPA, for links in messages
	Logger    *slog.Logger
	Now       func() time.Time
}

// NewHTTPClient returns the client used for webhooks: short timeout, TLS 1.2
// or later, proxy from the environment (HTTPS_PROXY) and no redirects, so a
// target cannot bounce requests to a host that is not allowed.
func NewHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tr.Proxy = http.ProxyFromEnvironment
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// permanentError marks a failure that retrying will not fix.
type permanentError struct{ msg string }

func (e permanentError) Error() string { return e.msg }

// Handle sends one delivery. A failure is retried by the job queue; the last
// attempt marks the delivery failed and logs the notification_failed alarm.
func (d *Deliverer) Handle(ctx context.Context, job jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	var p deliverPayload
	if err := json.Unmarshal(job.Payload, &p); err != nil || p.DeliveryID == "" {
		return jobs.Permanent(fmt.Errorf("notify: bad payload: %w", err))
	}
	var row dbgen.GetNotificationDeliveryRow
	err = db.InTenant(ctx, d.Pool, tenant, func(q *dbgen.Queries) error {
		var err error
		row, err = q.GetNotificationDelivery(ctx, p.DeliveryID)
		return err
	})
	if db.IsNotFound(err) {
		return nil // the channel was deleted
	}
	if err != nil {
		return err
	}
	if row.Status != "pending" {
		return nil
	}
	env := events.Envelope{ID: row.EventID, Type: row.EventType, TenantID: tenant.String(), Severity: row.Severity,
		SubjectType: row.SubjectType, SubjectID: row.SubjectID, OccurredAt: row.OccurredAt.UTC(), Data: row.Payload}
	sendErr := errors.New("notify: channel is disabled")
	if row.Enabled {
		sendErr = d.send(ctx, row, env)
	}
	var perm permanentError
	final := sendErr == nil || errors.As(sendErr, &perm) || !row.Enabled || job.Attempt >= job.MaxAttempts
	status := "pending"
	var msg *string
	if sendErr != nil {
		m := sendErr.Error()
		if len(m) > 2000 {
			m = m[:2000]
		}
		msg = &m
		if final {
			status = "failed"
		}
	} else {
		status = "sent"
	}
	if err := db.InTenant(context.WithoutCancel(ctx), d.Pool, tenant, func(q *dbgen.Queries) error {
		return q.FinishNotificationDelivery(ctx, dbgen.FinishNotificationDeliveryParams{DeliveryID: p.DeliveryID, Status: status, LastError: msg})
	}); err != nil {
		return err
	}
	switch {
	case sendErr == nil:
		d.Logger.InfoContext(ctx, "notification sent", slog.String("delivery_id", p.DeliveryID), slog.String("kind", row.Kind),
			slog.String("event_type", row.EventType))
		return nil
	case final:
		d.Logger.ErrorContext(ctx, "notification failed", slog.String("delivery_id", p.DeliveryID), slog.String("kind", row.Kind),
			slog.String("event_type", row.EventType), slog.Any("error", sendErr), slog.String("alarm", "notification_failed"))
		return nil
	default:
		return sendErr
	}
}

func (d *Deliverer) send(ctx context.Context, row dbgen.GetNotificationDeliveryRow, env events.Envelope) error {
	msg := Render(env, row.Locale, d.PublicURL)
	switch row.Kind {
	case KindEmail:
		if d.Mailer == nil {
			return permanentError{"notify: this cell has no e-mail transport"}
		}
		to, err := parseRecipients(row.Target)
		if err != nil {
			return permanentError{err.Error()}
		}
		text, html := emailBody(msg)
		return d.Mailer.Send(ctx, Mail{To: to, Subject: "[Cost Telemetry] " + msg.Title, Text: text, HTML: html})
	case KindWebhook:
		body, err := json.Marshal(struct {
			events.Envelope
			Text string `json:"text"`
		}{env, msg.Title + ": " + msg.Summary})
		if err != nil {
			return err
		}
		secret := ""
		if row.SigningSecret != nil {
			secret = *row.SigningSecret
		}
		ts := strconv.FormatInt(d.now().Unix(), 10)
		headers := map[string]string{
			"X-CT-Event-Id": env.ID, "X-CT-Event-Type": env.Type, "X-CT-Timestamp": ts,
			"X-CT-Signature": "sha256=" + Sign(secret, ts, body),
		}
		return d.post(ctx, row.Target, body, headers)
	case KindTeams:
		body, err := json.Marshal(teamsCard(msg))
		if err != nil {
			return err
		}
		return d.post(ctx, row.Target, body, nil)
	default:
		return permanentError{"notify: unknown channel kind " + row.Kind}
	}
}

func (d *Deliverer) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Sign returns the hex HMAC-SHA256 of "<timestamp>.<body>" with secret.
// Receivers recompute it and reject old timestamps to stop replays.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (d *Deliverer) post(ctx context.Context, target string, body []byte, headers map[string]string) error {
	// The policy is checked again at send time: the operator may have
	// narrowed the allowed hosts since the channel was created.
	if err := d.Policy.checkURL(target); err != nil {
		return permanentError{err.Error()}
	}
	u, _ := url.Parse(target)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return permanentError{err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "cost-telemetry-notifier")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := d.HTTP
	if client == nil {
		client = NewHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("notify: post to %s: %w", u.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500:
		return fmt.Errorf("notify: %s answered %d", u.Host, resp.StatusCode)
	default:
		return permanentError{fmt.Sprintf("notify: %s answered %d", u.Host, resp.StatusCode)}
	}
}

var emailHTML = template.Must(template.New("mail").Parse(`<!doctype html>
<html><body style="font-family:Arial,sans-serif;font-size:14px;color:#1f2933">
<h2 style="margin:0 0 8px">{{.Title}}</h2>
<p>{{.Summary}}</p>
<table cellpadding="4" style="border-collapse:collapse">
{{range .Facts}}<tr><td style="color:#52606d">{{.Label}}</td><td><strong>{{.Value}}</strong></td></tr>
{{end}}</table>
{{if .Link}}<p><a href="{{.Link}}">{{.Link}}</a></p>{{end}}
</body></html>`))

func emailBody(m Message) (string, string) {
	var t strings.Builder
	t.WriteString(m.Title + "\n\n" + m.Summary + "\n\n")
	for _, f := range m.Facts {
		t.WriteString(f.Label + ": " + f.Value + "\n")
	}
	if m.Link != "" {
		t.WriteString("\n" + m.Link + "\n")
	}
	var h bytes.Buffer
	_ = emailHTML.Execute(&h, m)
	return t.String(), h.String()
}

// teamsCard is a message with an Adaptive Card, the format accepted by Teams
// workflow ("When a Teams webhook request is received") webhooks.
func teamsCard(m Message) map[string]any {
	facts := make([]map[string]string, 0, len(m.Facts))
	for _, f := range m.Facts {
		facts = append(facts, map[string]string{"title": f.Label, "value": f.Value})
	}
	body := []any{
		map[string]any{"type": "TextBlock", "size": "Medium", "weight": "Bolder", "text": m.Title, "wrap": true},
		map[string]any{"type": "TextBlock", "text": m.Summary, "wrap": true},
		map[string]any{"type": "FactSet", "facts": facts},
	}
	card := map[string]any{"type": "AdaptiveCard", "$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"version": "1.4", "body": body}
	if m.Link != "" {
		card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open", "url": m.Link}}
	}
	return map[string]any{"type": "message", "attachments": []any{
		map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card},
	}}
}
