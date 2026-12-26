package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/assistant"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeAssistant struct {
	perms  map[rbac.Permission]bool
	userID string
	month  time.Time
}

func (f *fakeAssistant) Status() assistant.Status {
	return assistant.Status{Enabled: true, Region: "ap-southeast-1", Guardrail: true, UserDailyQuestions: 50}
}

func (f *fakeAssistant) Ask(_ context.Context, _ tenancy.ID, userID, _ string, perms map[rbac.Permission]bool, _, question string) (assistant.Asked, error) {
	f.perms, f.userID = perms, userID
	switch question {
	case "limit":
		return assistant.Asked{}, assistant.ErrLimit
	case "blocked":
		return assistant.Asked{ConversationID: "c1", Answer: assistant.Message{Status: "refused"}}, nil
	}
	return assistant.Asked{ConversationID: "c1", Answer: assistant.Message{Status: "pending"}}, nil
}

func (f *fakeAssistant) Conversations(context.Context, tenancy.ID, string) ([]assistant.Conversation, error) {
	return []assistant.Conversation{}, nil
}

func (f *fakeAssistant) Conversation(context.Context, tenancy.ID, string, string) (assistant.Conversation, error) {
	return assistant.Conversation{}, assistant.ErrNotFound
}

func (f *fakeAssistant) Usage(_ context.Context, _ tenancy.ID, month time.Time) ([]assistant.UsageLine, error) {
	f.month = month
	return []assistant.UsageLine{}, nil
}

func TestAssistantDisabled(t *testing.T) {
	var logs bytes.Buffer
	d, _ := sessionDeps(&logs)
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/assistant/status", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/assistant/questions", `{"question":"Total?"}`, withCookie("viewer", true)); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "assistant_disabled") {
		t.Errorf("ask: %d %s", rec.Code, rec.Body)
	}
}

func TestAssistantRoutes(t *testing.T) {
	var logs bytes.Buffer
	d, _ := sessionDeps(&logs)
	fa := &fakeAssistant{}
	d.Assistant = fa
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}

	rec := serve(t, h, http.MethodPost, "/api/v1/assistant/questions", `{"question":"Total?"}`, withCookie("viewer", true))
	if rec.Code != http.StatusAccepted || fa.userID != "viewer-1" {
		t.Errorf("ask: %d user %q", rec.Code, fa.userID)
	}
	// The tools later run with the asker's permissions, taken from the session.
	if !fa.perms[rbac.CostRead] || fa.perms[rbac.FindingsManage] || fa.perms[rbac.AssistantUsage] {
		t.Errorf("permissions passed to the assistant: %v", fa.perms)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/assistant/questions", `{"question":"blocked"}`, withCookie("viewer", true)); rec.Code != http.StatusOK {
		t.Errorf("refused at once: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/assistant/questions", `{"question":"limit"}`, withCookie("viewer", true)); rec.Code != http.StatusTooManyRequests {
		t.Errorf("limit: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/assistant/questions", `{"question":"Total?"}`, withCookie("viewer", false)); rec.Code != http.StatusForbidden {
		t.Errorf("ask without the CSRF header: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/assistant/conversations/c9", "", withCookie("viewer", false)); rec.Code != http.StatusNotFound {
		t.Errorf("foreign conversation: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/assistant/usage", "", withCookie("viewer", false)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer reading usage: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/assistant/usage?month=2027-03", "", withCookie("admin", false)); rec.Code != http.StatusOK ||
		fa.month.Format("2006-01") != "2027-03" {
		t.Errorf("usage: %d %v", rec.Code, fa.month)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/assistant/usage?month=03-2027", "", withCookie("admin", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("bad month: %d", rec.Code)
	}
}
