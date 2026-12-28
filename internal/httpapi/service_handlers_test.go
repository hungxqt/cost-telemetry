package httpapi

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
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

// serviceDeps returns a handler whose budget, anomaly, notification and
// break-glass services are fakes.
func serviceDeps(t *testing.T, logs *bytes.Buffer) (http.Handler, *fakeBudgets, *fakeAnomalies) {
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
