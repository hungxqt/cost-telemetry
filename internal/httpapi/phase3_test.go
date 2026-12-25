package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeBudgets struct{ imported []budget.ImportInput }

func (f *fakeBudgets) Import(_ context.Context, _ tenancy.ID, _ identity.Actor, in budget.ImportInput) (budget.Version, error) {
	if string(in.Data) == "bad" {
		return budget.Version{}, &budget.InvalidFileError{Errors: []budget.RowError{{Row: 3, Column: "amount", Message: "is not a number"}}}
	}
	f.imported = append(f.imported, in)
	return budget.Version{ID: "v1", No: 1, Status: "draft"}, nil
}
func (f *fakeBudgets) Versions(context.Context, tenancy.ID) ([]budget.Version, error) {
	return []budget.Version{}, nil
}
func (f *fakeBudgets) Version(_ context.Context, _ tenancy.ID, id string) (budget.Version, []budget.LineView, error) {
	return budget.Version{}, nil, budget.ErrNotFound
}
func (f *fakeBudgets) Submit(_ context.Context, _ tenancy.ID, actor identity.Actor, _ string) (identity.Approval, error) {
	if actor.UserID != "analyst-1" {
		return identity.Approval{}, budget.ErrNotCreator
	}
	return identity.Approval{ID: "req-9", Status: "pending"}, nil
}
func (f *fakeBudgets) Status(_ context.Context, _ tenancy.ID, month, _ time.Time) (budget.Status, error) {
	return budget.Status{Month: month.Format("2006-01"), Lines: []budget.LineStatus{}}, nil
}

type fakeAnomalies struct{ from, to time.Time }

func (f *fakeAnomalies) List(_ context.Context, _ tenancy.ID, from, to time.Time, statuses []string, _ int) ([]anomaly.Anomaly, error) {
	f.from, f.to = from, to
	return []anomaly.Anomaly{}, nil
}
func (f *fakeAnomalies) SetStatus(context.Context, tenancy.ID, string, string, string, string, string) (anomaly.Anomaly, error) {
	return anomaly.Anomaly{}, anomaly.ErrNotFound
}
func (f *fakeAnomalies) Rules(context.Context, tenancy.ID) ([]anomaly.Rule, bool, error) {
	return anomaly.DefaultRules(), true, nil
}
func (f *fakeAnomalies) SetRules(context.Context, tenancy.ID, string, string, []anomaly.Rule) error {
	return nil
}

type fakeChannels struct{}

func (fakeChannels) List(context.Context, tenancy.ID) ([]notify.Channel, error) {
	return []notify.Channel{}, nil
}
func (fakeChannels) Create(_ context.Context, _ tenancy.ID, _ notify.Actor, in notify.ChannelInput) (notify.Channel, string, error) {
	if in.Kind == "webhook" {
		return notify.Channel{ID: "c1", Kind: in.Kind}, "secret-once", nil
	}
	return notify.Channel{}, "", notify.ErrInvalid
}
func (fakeChannels) Update(context.Context, tenancy.ID, notify.Actor, string, notify.ChannelPatch) (notify.Channel, error) {
	return notify.Channel{}, notify.ErrNotFound
}
func (fakeChannels) Delete(context.Context, tenancy.ID, notify.Actor, string) error { return nil }
func (fakeChannels) Test(context.Context, tenancy.ID, notify.Actor, string) (string, error) {
	return "e1", nil
}
func (fakeChannels) Deliveries(context.Context, tenancy.ID, int) ([]notify.Delivery, error) {
	return []notify.Delivery{}, nil
}

type fakeBreakglass struct{}

func (fakeBreakglass) BreakglassLogin(_ context.Context, _ tenancy.ID, email, password, _, _ string) (string, time.Duration, error) {
	if email == "ops@example.com" && password == "right" {
		return "ops-1", 30 * time.Minute, nil
	}
	return "", 0, identity.ErrBreakglassLocked
}
func (fakeBreakglass) CreateSessionFor(_ context.Context, tenant tenancy.ID, _, _ string, maxAge time.Duration) (string, time.Time, error) {
	return tenant.String() + ".bg-session", time.Now().Add(maxAge), nil
}

func phase3Deps(t *testing.T, logs *bytes.Buffer) (http.Handler, *fakeBudgets, *fakeAnomalies) {
	t.Helper()
	d, fi := sessionDeps(logs)
	fi.sessions["analyst"] = &identity.Session{Tenant: "tenant-a", UserID: "analyst-1", Roles: []rbac.Role{rbac.FinOpsAnalyst}}
	fi.sessions["approver"] = &identity.Session{Tenant: "tenant-a", UserID: "approver-1", Roles: []rbac.Role{rbac.Approver}}
	fb, fa := &fakeBudgets{}, &fakeAnomalies{}
	d.Budgets, d.Anomalies, d.Notifications, d.Breakglass = fb, fa, fakeChannels{}, fakeBreakglass{}
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	return h, fb, fa
}

func multipartBody(t *testing.T, fields map[string]string, file []byte) (string, http.Header) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if file != nil {
		fw, err := w.CreateFormFile("file", "plan.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(file)
	}
	_ = w.Close()
	return buf.String(), http.Header{"Content-Type": {w.FormDataContentType()}}
}

func merge(a, b http.Header) http.Header {
	for k, v := range b {
		a[k] = v
	}
	return a
}

func TestBudgetRoutes(t *testing.T) {
	var logs bytes.Buffer
	h, fb, _ := phase3Deps(t, &logs)

	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/template", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != xlsxType || rec.Body.Len() < 1000 {
		t.Errorf("template: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body, hdr := multipartBody(t, map[string]string{"name": "FY27", "currency": "USD"}, []byte("xlsx-bytes"))
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", body, merge(withCookie("viewer", true), hdr)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer import: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", body, merge(withCookie("analyst", true), hdr)); rec.Code != http.StatusCreated {
		t.Fatalf("analyst import: %d %s", rec.Code, rec.Body)
	}
	if len(fb.imported) != 1 || fb.imported[0].Name != "FY27" || fb.imported[0].Filename != "plan.xlsx" || string(fb.imported[0].Data) != "xlsx-bytes" {
		t.Errorf("imported = %+v", fb.imported)
	}
	bad, hdr := multipartBody(t, map[string]string{"name": "x"}, []byte("bad"))
	rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", bad, merge(withCookie("analyst", true), hdr))
	var p struct {
		Code   string            `json:"code"`
		Errors []budget.RowError `json:"errors"`
	}
	if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != "invalid_file" || p.Errors[0].Row != 3 {
		t.Errorf("invalid file: %d %s", rec.Code, rec.Body)
	}
	noFile, hdr := multipartBody(t, map[string]string{"name": "x"}, nil)
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", noFile, merge(withCookie("analyst", true), hdr)); rec.Code != http.StatusBadRequest {
		t.Errorf("missing file: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions/v1/submit", "", withCookie("analyst", true)); rec.Code != http.StatusAccepted {
		t.Errorf("submit: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/versions/v9", "", withCookie("viewer", false)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown version: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/status?month=2027-13", "", withCookie("viewer", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("bad month: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/status?month=2027-03", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"month":"2027-03"`) {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
}

func TestAnomalyAndChannelRoutes(t *testing.T) {
	var logs bytes.Buffer
	h, _, fa := phase3Deps(t, &logs)

	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies?from=2027-01-01&to=2027-02-01", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		fa.from.Format("2006-01-02") != "2027-01-01" {
		t.Errorf("list: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies?from=2027-02-01&to=2027-01-01", "", withCookie("viewer", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("reversed range: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/anomalies/a1/status", `{"status":"resolved"}`, withCookie("viewer", true)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer triage: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/anomalies/a1/status", `{"status":"resolved"}`, withCookie("analyst", true)); rec.Code != http.StatusNotFound {
		t.Errorf("analyst triage of unknown anomaly: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies/rules", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"defaults":true`) {
		t.Errorf("rules: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/anomalies/rules", `{"rules":[]}`, withCookie("analyst", true)); rec.Code != http.StatusOK {
		t.Errorf("set rules: %d", rec.Code)
	}

	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/notification-channels", "", withCookie("analyst", false)); rec.Code != http.StatusForbidden {
		t.Errorf("analyst channels: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels", `{"kind":"webhook","display_name":"x","target":"https://h"}`, withCookie("admin", true))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"signing_secret":"secret-once"`) {
		t.Errorf("create webhook: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels", `{"kind":"fax","display_name":"x","target":"1"}`, withCookie("admin", true)); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid channel: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPatch, "/api/v1/admin/notification-channels/c9", `{"enabled":false}`, withCookie("admin", true)); rec.Code != http.StatusNotFound {
		t.Errorf("patch unknown: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels/c1/test", "", withCookie("admin", true)); rec.Code != http.StatusAccepted {
		t.Errorf("test: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodDelete, "/api/v1/admin/notification-channels/c1", "", withCookie("admin", false)); rec.Code != http.StatusForbidden {
		t.Errorf("delete without CSRF header: %d", rec.Code)
	}
}

func TestBreakglassLogin(t *testing.T) {
	var logs bytes.Buffer
	h, _, _ := phase3Deps(t, &logs)
	csrf := http.Header{}
	csrf.Set(csrfHeader, "1")
	if rec := serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"right","code":"123456"}`, nil); rec.Code != http.StatusForbidden {
		t.Errorf("without CSRF header: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"wrong","code":"123456"}`, csrf)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid_credentials") {
		t.Errorf("locked or wrong: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"right","code":"123456"}`, csrf)
	cookie := rec.Header().Get("Set-Cookie")
	if rec.Code != http.StatusNoContent || !strings.Contains(cookie, "tenant-a.bg-session") || !strings.Contains(cookie, "HttpOnly") ||
		!strings.Contains(cookie, "Secure") {
		t.Errorf("login: %d %s", rec.Code, cookie)
	}
	if !strings.Contains(logs.String(), `"alarm":"breakglass_used"`) {
		t.Error("break-glass use must raise the alarm")
	}
}
