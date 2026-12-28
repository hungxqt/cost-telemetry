package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/assistant"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// AssistantService is the API side of the assistant; *assistant.Service implements it.
type AssistantService interface {
	Status() assistant.Status
	Ask(ctx context.Context, tenant tenancy.ID, userID, requestID string, perms map[rbac.Permission]bool, conversationID, question string) (assistant.Asked, error)
	Conversations(ctx context.Context, tenant tenancy.ID, userID string) ([]assistant.Conversation, error)
	Conversation(ctx context.Context, tenant tenancy.ID, userID, id string) (assistant.Conversation, error)
	Usage(ctx context.Context, tenant tenancy.ID, month time.Time) ([]assistant.UsageLine, error)
}

type assistantHandlers struct {
	logger *slog.Logger
	svc    AssistantService
}

func (h assistantHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidInput
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, assistant.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", "The question must have 1 to 2000 characters.")
	case errors.Is(err, assistant.ErrDisabled), h.svc == nil:
		writeProblem(w, r, http.StatusNotFound, "assistant_disabled", "The AI assistant is not enabled for this deployment.")
	case errors.Is(err, assistant.ErrPolicy):
		writeProblem(w, r, http.StatusForbidden, "ai_processing_not_allowed", "The tenant's data policy does not allow sending cost data to the AI model.")
	case errors.Is(err, assistant.ErrLimit):
		writeProblem(w, r, http.StatusTooManyRequests, "limit_reached", "The daily question limit or the monthly AI budget is reached.")
	case errors.Is(err, assistant.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

func (h assistantHandlers) status(w http.ResponseWriter, _ *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusOK, assistant.Status{})
		return
	}
	writeJSON(w, http.StatusOK, h.svc.Status())
}

type questionRequest struct {
	ConversationID string `json:"conversation_id"`
	Question       string `json:"question"`
}

func (h assistantHandlers) ask(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.svc == nil {
		h.fail(w, r, assistant.ErrDisabled)
		return
	}
	var req questionRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.svc.Ask(r.Context(), tenantOf(r), actor.UserID, actor.RequestID, p.Permissions, req.ConversationID, req.Question)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	status := http.StatusAccepted
	if out.Answer.Status != "pending" {
		status = http.StatusOK
	}
	writeJSON(w, status, out)
}

func (h assistantHandlers) conversations(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.svc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"conversations": []assistant.Conversation{}})
		return
	}
	list, err := h.svc.Conversations(r.Context(), tenantOf(r), actor.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": list})
}

func (h assistantHandlers) conversation(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.svc == nil {
		h.fail(w, r, assistant.ErrNotFound)
		return
	}
	c, err := h.svc.Conversation(r.Context(), tenantOf(r), actor.UserID, r.PathValue("conversation_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h assistantHandlers) usage(w http.ResponseWriter, r *http.Request) {
	month := time.Now().UTC()
	if s := r.URL.Query().Get("month"); s != "" {
		if !monthPattern.MatchString(s) {
			h.fail(w, r, invalidInput{"month must be YYYY-MM"})
			return
		}
		month, _ = time.Parse("2006-01", s)
	}
	if h.svc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"month": month.Format("2006-01"), "lines": []assistant.UsageLine{}})
		return
	}
	lines, err := h.svc.Usage(r.Context(), tenantOf(r), month)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"month": month.Format("2006-01"), "lines": lines})
}
