//go:build integration

package notify_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/events"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeMailer struct {
	mu   sync.Mutex
	sent []notify.Mail
}

func (m *fakeMailer) Send(_ context.Context, mail notify.Mail) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, mail)
	return nil
}

type fakePublisher struct{ batches [][]events.Envelope }

func (p *fakePublisher) Publish(_ context.Context, b []events.Envelope) error {
	p.batches = append(p.batches, b)
	return nil
}

func emit(t *testing.T, e dbtest.Env, tenant tenancy.ID, ev events.Event) string {
	t.Helper()
	var id string
	if err := db.InTenant(context.Background(), e.App, tenant, func(q *dbgen.Queries) error {
		var err error
		id, err = events.Emit(context.Background(), q, ev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func deliveries(t *testing.T, svc *notify.Service, tenant tenancy.ID) []notify.Delivery {
	t.Helper()
	list, err := svc.Deliveries(context.Background(), tenant, 100)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func deliverAll(t *testing.T, d *notify.Deliverer, ctx context.Context, list []notify.Delivery, attempt int) {
	t.Helper()
	for _, del := range list {
		if del.Status != "pending" {
			continue
		}
		raw, _ := json.Marshal(map[string]string{"delivery_id": del.ID})
		if err := d.Handle(ctx, jobs.Job{ID: "j", Kind: notify.DeliverKind, Payload: raw, Attempt: attempt, MaxAttempts: notify.MaxAttempts}); err != nil && attempt < notify.MaxAttempts {
			t.Logf("delivery %s: %v (will retry)", del.ID, err)
		}
	}
}

func TestDispatchRouteAndDeliver(t *testing.T) {
	e := dbtest.New(t)
	tenant := e.Tenant(t, "acme")
	other := e.Tenant(t, "other")
	ctx := tenancy.WithID(context.Background(), tenant)

	var (
		mu       sync.Mutex
		received []*http.Request
		bodies   [][]byte
		status   = http.StatusOK
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, r)
		bodies = append(bodies, b)
		code := status
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	policy := notify.Policy{WebhookHosts: []string{host.Hostname()}, AllowHTTP: true, EmailEnabled: true}
	svc := &notify.Service{Pool: e.App, Policy: policy}
	actor := notify.Actor{UserID: "00000000-0000-0000-0000-00000000000a", RequestID: "req"}

	hook, secret, err := svc.Create(ctx, tenant, actor, notify.ChannelInput{Kind: notify.KindWebhook, Name: "ITSM", Target: srv.URL + "/hook?token=abc"})
	if err != nil || secret == "" || hook.Target != "http://"+host.Host+"/***" {
		t.Fatalf("webhook channel = %+v, %q, %v", hook, secret, err)
	}
	mail, _, err := svc.Create(ctx, tenant, actor, notify.ChannelInput{Kind: notify.KindEmail, Name: "FinOps",
		Target: "finops@example.com, lead@example.com", MinSeverity: events.Critical, Locale: "vi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Create(ctx, tenant, actor, notify.ChannelInput{Kind: notify.KindTeams, Name: "x", Target: "https://elsewhere.example.com/x"}); err == nil {
		t.Error("a host outside the policy was accepted")
	}
	// The other tenant's channel never receives acme's events.
	if _, _, err := svc.Create(tenancy.WithID(context.Background(), other), other, actor,
		notify.ChannelInput{Kind: notify.KindWebhook, Name: "other", Target: srv.URL + "/other"}); err != nil {
		t.Fatal(err)
	}

	emit(t, e, tenant, events.Event{Type: events.AnomalyDetected, Severity: events.Critical, SubjectType: "anomaly", SubjectID: "a1",
		Payload: map[string]any{"dimension": "service", "value": "Amazon EC2", "usage_date": "2027-03-15", "currency": "USD",
			"expected": "100.00", "actual": "1500.00", "impact": "1400.00"}})
	emit(t, e, tenant, events.Event{Type: events.ApprovalRequested, SubjectID: "r1", Payload: map[string]any{"summary": "grant approver"}})

	pub := &fakePublisher{}
	disp := &events.Dispatcher{Pool: e.App, Routers: []events.Router{notify.Router{}}, Publisher: pub, Logger: slog.Default()}
	if err := disp.Handle(ctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if len(pub.batches) != 1 || len(pub.batches[0]) != 2 || pub.batches[0][0].TenantID != "acme" {
		t.Fatalf("published = %+v", pub.batches)
	}
	list := deliveries(t, svc, tenant)
	if len(list) != 3 {
		t.Fatalf("deliveries = %+v", list)
	}
	// Dispatching again routes nothing twice.
	if err := disp.Handle(ctx, jobs.Job{}); err != nil || len(deliveries(t, svc, tenant)) != 3 || len(pub.batches) != 1 {
		t.Fatalf("second dispatch: %v", err)
	}
	var queued int
	if err := db.InTenantTx(context.Background(), e.App, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM ct.jobs WHERE kind = 'notify.deliver' AND status = 'queued'`).Scan(&queued)
	}); err != nil {
		t.Fatal(err)
	}
	if queued != 3 {
		t.Errorf("deliver jobs = %d", queued)
	}

	mailer := &fakeMailer{}
	d := &notify.Deliverer{Pool: e.App, Mailer: mailer, HTTP: srv.Client(), Policy: policy, PublicURL: "https://cost.example.com",
		Logger: slog.Default()}
	status = http.StatusServiceUnavailable
	deliverAll(t, d, ctx, list, 1)
	for _, del := range deliveries(t, svc, tenant) {
		if del.Kind == notify.KindWebhook && (del.Status != "pending" || del.Attempts != 1 || del.LastError == nil) {
			t.Errorf("retryable failure = %+v", del)
		}
		if del.Kind == notify.KindEmail && del.Status != "sent" {
			t.Errorf("email = %+v", del)
		}
	}
	status = http.StatusOK
	deliverAll(t, d, ctx, deliveries(t, svc, tenant), 2)
	for _, del := range deliveries(t, svc, tenant) {
		if del.Status != "sent" {
			t.Errorf("delivery = %+v", del)
		}
	}
	if len(mailer.sent) != 1 || len(mailer.sent[0].To) != 2 || mailer.sent[0].Subject != "[Cost Telemetry] Phát hiện chi phí bất thường" {
		t.Errorf("mail = %+v", mailer.sent)
	}
	mu.Lock()
	ok := 0
	for i, r := range received {
		if r.URL.Path == "/other" {
			t.Error("another tenant's channel received an event")
		}
		if sig := r.Header.Get("X-CT-Signature"); sig == "sha256="+notify.Sign(secret, r.Header.Get("X-CT-Timestamp"), bodies[i]) {
			ok++
		}
	}
	mu.Unlock()
	if ok != 4 { // two events, each tried twice
		t.Errorf("signed webhook requests = %d of %d", ok, len(received))
	}

	// A test event reaches only the tested channel.
	if _, err := svc.Test(ctx, tenant, actor, mail.ID); err != nil {
		t.Fatal(err)
	}
	if err := disp.Handle(ctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	if got := deliveries(t, svc, tenant); len(got) != 4 || got[0].ChannelID != mail.ID || got[0].EventType != events.NotificationTest {
		t.Errorf("test delivery = %+v", got[0])
	}

	// The last attempt marks a retryable failure as failed.
	if _, err := svc.Update(ctx, tenant, actor, hook.ID, notify.ChannelPatch{}); err != nil {
		t.Fatal(err)
	}
	emit(t, e, tenant, events.Event{Type: events.IngestRunFailed, Severity: events.Warning, Payload: map[string]any{"run_id": "r", "error": "x"}})
	if err := disp.Handle(ctx, jobs.Job{}); err != nil {
		t.Fatal(err)
	}
	status = http.StatusBadGateway
	deliverAll(t, d, ctx, deliveries(t, svc, tenant), notify.MaxAttempts)
	if got := deliveries(t, svc, tenant)[0]; got.EventType != events.IngestRunFailed || got.Status != "failed" {
		t.Errorf("final failure = %+v", got)
	}
}
