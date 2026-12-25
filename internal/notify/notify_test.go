package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/events"
)

func TestHostAllowed(t *testing.T) {
	patterns := []string{"hooks.example.com", "*.webhook.example.net"}
	for host, want := range map[string]bool{
		"hooks.example.com": true, "HOOKS.example.com.": true, "a.webhook.example.net": true, "a.b.webhook.example.net": true,
		"webhook.example.net": false, "evilhooks.example.com": false, "hooks.example.com.evil": false, "": false,
		"169.254.169.254": false,
	} {
		if got := HostAllowed(host, patterns); got != want {
			t.Errorf("HostAllowed(%q) = %v", host, got)
		}
	}
}

func TestPolicyURL(t *testing.T) {
	p := Policy{WebhookHosts: []string{"hooks.example.com"}}
	if err := p.checkURL("https://hooks.example.com/x?sig=1"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"http://hooks.example.com/x", "https://user:pw@hooks.example.com/", "https://other.example.com/",
		"hooks.example.com/x", "https://169.254.169.254/latest/meta-data"} {
		if p.checkURL(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if (Policy{}).checkURL("https://hooks.example.com/") == nil {
		t.Error("a cell without allowed hosts must refuse webhooks")
	}
}

func TestRecipientsAndMask(t *testing.T) {
	got, err := parseRecipients("A@Example.com; b@example.com,a@example.com")
	if err != nil || strings.Join(got, ",") != "a@example.com,b@example.com" {
		t.Errorf("recipients = %v, %v", got, err)
	}
	for _, bad := range []string{"", "not-an-address", "a@b", "x@example.com,<y@example.com>"} {
		if _, err := parseRecipients(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if m := maskURL("https://hooks.example.com/services/T000/B000/secret"); m != "https://hooks.example.com/***" {
		t.Errorf("mask = %s", m)
	}
}

func TestMatches(t *testing.T) {
	c := dbgen.CtNotificationChannel{MinSeverity: events.Warning, EventTypes: []string{events.AnomalyDetected}}
	if !matches(c, events.Envelope{Type: events.AnomalyDetected, Severity: events.Critical}) {
		t.Error("critical anomaly should match")
	}
	if matches(c, events.Envelope{Type: events.AnomalyDetected, Severity: events.Info}) {
		t.Error("info is below the channel's severity")
	}
	if matches(c, events.Envelope{Type: events.BudgetThresholdCrossed, Severity: events.Critical}) {
		t.Error("unsubscribed type matched")
	}
	c.EventTypes = nil
	if !matches(c, events.Envelope{Type: events.BudgetThresholdCrossed, Severity: events.Warning}) {
		t.Error("an empty list subscribes to every type")
	}
}

func anomalyEnvelope() events.Envelope {
	return events.Envelope{ID: "e1", Type: events.AnomalyDetected, TenantID: "demo", Severity: events.Critical,
		OccurredAt: time.Date(2027, 3, 16, 1, 0, 0, 0, time.UTC),
		Data: json.RawMessage(`{"dimension":"service","value":"Amazon EC2","usage_date":"2027-03-15","currency":"USD",
			"expected":"100.00","actual":"1350.50","impact":"1250.50","impact_percent":"1250.5","source":"rule",
			"contributors":[{"value":"BoxUsage","impact":"1200.00"}]}`)}
}

func TestRender(t *testing.T) {
	m := Render(anomalyEnvelope(), "vi", "https://cost.example.com/")
	if m.Title != "Phát hiện chi phí bất thường" || m.Link != "https://cost.example.com/#/anomalies" {
		t.Errorf("message = %+v", m)
	}
	joined := ""
	for _, f := range m.Facts {
		joined += f.Label + "=" + f.Value + "\n"
	}
	for _, want := range []string{"Mức tăng=+1250.50 USD (+1250.5%)", "Phạm vi=service = Amazon EC2", "Nguyên nhân chính=BoxUsage +1200.00"} {
		if !strings.Contains(joined, want) {
			t.Errorf("facts lack %q:\n%s", want, joined)
		}
	}
	text, html := emailBody(Render(anomalyEnvelope(), "en", ""))
	if !strings.Contains(text, "Cost anomaly detected") || !strings.Contains(html, "<strong>&#43;1250.50 USD (&#43;1250.5%)</strong>") {
		t.Errorf("email body:\n%s\n%s", text, html)
	}
	card, _ := json.Marshal(teamsCard(m))
	if !strings.Contains(string(card), "application/vnd.microsoft.card.adaptive") || !strings.Contains(string(card), "Action.OpenUrl") {
		t.Errorf("card = %s", card)
	}
}

func TestEmailEscapesHTML(t *testing.T) {
	_, html := emailBody(Message{Title: "<script>x</script>", Summary: "a & b"})
	if strings.Contains(html, "<script>") || !strings.Contains(html, "a &amp; b") {
		t.Errorf("html = %s", html)
	}
	raw := string(buildMIME("ct@example.com", Mail{To: []string{"a@example.com"}, Subject: "Vượt ngưỡng", Text: "xin chào", HTML: "<p>x</p>"}, time.Now()))
	if !strings.Contains(raw, "Subject: =?utf-8?q?") || !strings.Contains(raw, "multipart/alternative") {
		t.Errorf("mime = %s", raw)
	}
}

func TestWebhookSignatureAndRetries(t *testing.T) {
	var (
		gotBody []byte
		gotSig  string
		status  = http.StatusOK
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotSig = r.Header.Get("X-CT-Signature")
		if r.Header.Get("X-CT-Event-Id") != "e1" {
			t.Errorf("event id header = %q", r.Header.Get("X-CT-Event-Id"))
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	secret := "0123456789abcdef0123456789abcdef"
	d := &Deliverer{Policy: Policy{WebhookHosts: []string{u.Hostname()}, AllowHTTP: true}, HTTP: srv.Client(),
		Now: func() time.Time { return time.Unix(1800000000, 0) }}
	row := dbgen.GetNotificationDeliveryRow{Kind: KindWebhook, Target: srv.URL + "/hook", SigningSecret: &secret, Locale: "en"}
	if err := d.send(context.Background(), row, anomalyEnvelope()); err != nil {
		t.Fatal(err)
	}
	if gotSig != "sha256="+Sign(secret, "1800000000", gotBody) {
		t.Error("signature does not verify")
	}
	var body map[string]any
	if err := json.Unmarshal(gotBody, &body); err != nil || body["type"] != events.AnomalyDetected || body["text"] == "" {
		t.Errorf("body = %s", gotBody)
	}

	status = http.StatusServiceUnavailable
	var perm permanentError
	if err := d.send(context.Background(), row, anomalyEnvelope()); err == nil || errors.As(err, &perm) {
		t.Errorf("503 should be retried, got %v", err)
	}
	status = http.StatusNotFound
	if err := d.send(context.Background(), row, anomalyEnvelope()); !errors.As(err, &perm) {
		t.Errorf("404 should be permanent, got %v", err)
	}
	row.Target = "http://not-allowed.example.com/hook"
	if err := d.send(context.Background(), row, anomalyEnvelope()); !errors.As(err, &perm) {
		t.Errorf("a host outside the policy must be refused, got %v", err)
	}
}
