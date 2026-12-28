package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/jobs"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// AnswerKind is the job that answers one question in cmd/agent.
const AnswerKind = "assistant.answer"

// Errors returned to the API.
var (
	ErrLimit = errors.New("assistant: the question limit or the AI budget is reached")
	// ErrPolicy is returned when the tenant's data policy does not let the
	// assistant send cost data to the model.
	ErrPolicy   = errors.New("assistant: the tenant's data policy does not allow AI processing")
	ErrNotFound = errors.New("assistant: not found")
	ErrInvalid  = errors.New("assistant: invalid request")
)

// Limits apply per user and per tenant.
type Limits struct {
	UserDailyQuestions  int
	TenantMonthlyBudget *money.Decimal // nil: no budget
}

// Service is the API side of the assistant.
type Service struct {
	Pool   *pgxpool.Pool
	Policy Policy
	Limits Limits
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Status tells the SPA whether the assistant is available.
type Status struct {
	Enabled            bool   `json:"enabled"`
	ModelID            string `json:"model_id,omitempty"`
	Region             string `json:"region,omitempty"`
	Routing            string `json:"routing,omitempty"`
	Guardrail          bool   `json:"guardrail"`
	UserDailyQuestions int    `json:"user_daily_questions,omitempty"`
}

// Status returns the deployment's assistant settings.
func (s *Service) Status() Status {
	if !s.Policy.Enabled {
		return Status{}
	}
	return Status{Enabled: true, ModelID: s.Policy.ModelID, Region: s.Policy.Region, Routing: string(s.Policy.ModelRouting),
		Guardrail: s.Policy.GuardrailID != "", UserDailyQuestions: s.Limits.UserDailyQuestions}
}

// Message is a message of a conversation.
type Message struct {
	ID         string          `json:"message_id"`
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	Status     string          `json:"status"`
	Citations  json.RawMessage `json:"citations"`
	CreatedAt  time.Time       `json:"created_at"`
	AnsweredAt *time.Time      `json:"answered_at,omitempty"`
}

// Conversation is a conversation with its messages.
type Conversation struct {
	ID        string    `json:"conversation_id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  []Message `json:"messages,omitempty"`
}

// Asked is the result of Ask.
type Asked struct {
	ConversationID string  `json:"conversation_id"`
	Question       Message `json:"question"`
	Answer         Message `json:"answer"` // pending, or refused at once
}

// Ask records a question and queues its answer. Questions that the
// deterministic guard refuses are answered at once, without a model call.
func (s *Service) Ask(ctx context.Context, tenant tenancy.ID, userID, requestID string, perms map[rbac.Permission]bool,
	conversationID, question string) (Asked, error) {
	if !s.Policy.Enabled {
		return Asked{}, ErrDisabled
	}
	question = strings.TrimSpace(question)
	if question == "" || len(question) > MaxQuestionLength {
		return Asked{}, fmt.Errorf("%w: the question must have 1 to %d characters", ErrInvalid, MaxQuestionLength)
	}
	granted := []string{}
	for p, ok := range perms {
		if ok {
			granted = append(granted, string(p))
		}
	}
	sort.Strings(granted)
	reason := CheckQuestion(question)
	var out Asked
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		now := s.now()
		n, err := q.CountUserQuestionsSince(ctx, dbgen.CountUserQuestionsSinceParams{UserID: userID, Since: now.Truncate(24 * time.Hour)})
		if err != nil {
			return err
		}
		if s.Limits.UserDailyQuestions > 0 && n >= int64(s.Limits.UserDailyQuestions) {
			return ErrLimit
		}
		if ok, err := governance.AIProcessingAllowed(ctx, q); err != nil {
			return err
		} else if !ok {
			return ErrPolicy
		}
		if b := s.Limits.TenantMonthlyBudget; b != nil {
			spent, err := q.SumAssistantCostSince(ctx, time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC))
			if err != nil {
				return err
			}
			if spent.Cmp(*b) >= 0 {
				return ErrLimit
			}
		}
		var conv dbgen.CtAssistantConversation
		if conversationID == "" {
			title := question
			if r := []rune(title); len(r) > 80 {
				title = string(r[:80])
			}
			if conv, err = q.CreateConversation(ctx, dbgen.CreateConversationParams{UserID: userID, Title: title}); err != nil {
				return err
			}
		} else {
			conv, err = q.GetConversation(ctx, dbgen.GetConversationParams{ConversationID: conversationID, UserID: userID})
			if db.IsNotFound(err) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if err := q.TouchConversation(ctx, conv.ConversationID); err != nil {
				return err
			}
		}
		out.ConversationID = conv.ConversationID
		qm, err := q.InsertAssistantMessage(ctx, dbgen.InsertAssistantMessageParams{ConversationID: conv.ConversationID, Role: "user",
			Content: question, Status: "done", Permissions: []string{}})
		if err != nil {
			return err
		}
		out.Question = toMessage(qm)
		if reason != "" {
			am, err := q.InsertAssistantMessage(ctx, dbgen.InsertAssistantMessageParams{ConversationID: conv.ConversationID,
				Role: "assistant", Content: refusal(GuessLocale(question), "blocked"), Status: "refused", Permissions: []string{}})
			if err != nil {
				return err
			}
			out.Answer = toMessage(am)
			if err := q.InsertAssistantUsage(ctx, dbgen.InsertAssistantUsageParams{MessageID: am.MessageID, UserID: userID,
				PromptVersion: PromptVersion, Tools: []string{}, Outcome: OutcomeBlocked, Reason: reason}); err != nil {
				return err
			}
			return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorUser, ActorID: userID, Action: "assistant.question_blocked",
				TargetType: "assistant_message", TargetID: am.MessageID, Outcome: audit.Denied, RequestID: requestID,
				Details: map[string]any{"reason": reason}})
		}
		am, err := q.InsertAssistantMessage(ctx, dbgen.InsertAssistantMessageParams{ConversationID: conv.ConversationID,
			Role: "assistant", Status: "pending", Permissions: granted})
		if err != nil {
			return err
		}
		out.Answer = toMessage(am)
		// Model calls cost money: at most one retry.
		_, _, err = jobs.Enqueue(ctx, q, AnswerKind, map[string]string{"message_id": am.MessageID},
			jobs.Options{MaxAttempts: 2, DedupeKey: "answer:" + am.MessageID})
		return err
	})
	return out, err
}

func toMessage(m dbgen.CtAssistantMessage) Message {
	return Message{ID: m.MessageID, Role: m.Role, Content: m.Content, Status: m.Status, Citations: m.Citations,
		CreatedAt: m.CreatedAt, AnsweredAt: m.AnsweredAt}
}

// Conversations lists the user's conversations.
func (s *Service) Conversations(ctx context.Context, tenant tenancy.ID, userID string) ([]Conversation, error) {
	out := []Conversation{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.ListConversations(ctx, dbgen.ListConversationsParams{UserID: userID, MaxRows: 50})
		for _, r := range rows {
			out = append(out, Conversation{ID: r.ConversationID, Title: r.Title, UpdatedAt: r.UpdatedAt})
		}
		return err
	})
	return out, err
}

// Conversation returns one of the user's conversations with its messages.
func (s *Service) Conversation(ctx context.Context, tenant tenancy.ID, userID, id string) (Conversation, error) {
	var out Conversation
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		c, err := q.GetConversation(ctx, dbgen.GetConversationParams{ConversationID: id, UserID: userID})
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = Conversation{ID: c.ConversationID, Title: c.Title, UpdatedAt: c.UpdatedAt, Messages: []Message{}}
		rows, err := q.ListAssistantMessages(ctx, id)
		for _, m := range rows {
			out.Messages = append(out.Messages, toMessage(m))
		}
		return err
	})
	return out, err
}

// UsageLine is the usage of one user and outcome.
type UsageLine struct {
	UserID       string        `json:"user_id"`
	Email        string        `json:"email"`
	Outcome      string        `json:"outcome"`
	Questions    int64         `json:"questions"`
	InputTokens  int64         `json:"input_tokens"`
	OutputTokens int64         `json:"output_tokens"`
	Cost         money.Decimal `json:"cost"`
}

// Usage summarizes the tenant's assistant usage since the start of month.
func (s *Service) Usage(ctx context.Context, tenant tenancy.ID, month time.Time) ([]UsageLine, error) {
	out := []UsageLine{}
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		rows, err := q.SummarizeAssistantUsage(ctx, time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC))
		for _, r := range rows {
			out = append(out, UsageLine{UserID: r.UserID, Email: r.Email, Outcome: r.Outcome, Questions: r.Questions,
				InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, Cost: r.Cost.Round(6, money.HalfEven)})
		}
		return err
	})
	return out, err
}

// Worker answers queued questions in cmd/agent.
type Worker struct {
	Pool    *pgxpool.Pool
	Agent   *Agent
	Prices  Prices
	Logger  *slog.Logger
	History int // earlier messages sent to the model; default 10
	Now     func() time.Time
}

// Handle answers the question of an assistant.answer job.
func (w *Worker) Handle(ctx context.Context, job jobs.Job) error {
	tenant, err := tenancy.FromContext(ctx)
	if err != nil {
		return jobs.Permanent(err)
	}
	var p struct {
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(job.Payload, &p); err != nil || p.MessageID == "" {
		return jobs.Permanent(fmt.Errorf("assistant: bad payload: %w", err))
	}
	var (
		turn   Turn
		userID string
		found  bool
	)
	now := time.Now().UTC()
	if w.Now != nil {
		now = w.Now().UTC()
	}
	allowed := true
	err = db.InTenant(ctx, w.Pool, tenant, func(q *dbgen.Queries) error {
		m, err := q.GetPendingAssistantMessage(ctx, p.MessageID)
		if db.IsNotFound(err) {
			return nil // already answered
		}
		if err != nil {
			return err
		}
		found, userID = true, m.UserID
		// The policy may have changed since the question was asked.
		if allowed, err = governance.AIProcessingAllowed(ctx, q); err != nil || !allowed {
			return err
		}
		msgs, err := q.ListAssistantMessages(ctx, m.ConversationID)
		if err != nil {
			return err
		}
		idx := -1
		for i, x := range msgs {
			if x.MessageID == m.MessageID {
				idx = i
			}
		}
		if idx < 1 || msgs[idx-1].Role != "user" {
			return jobs.Permanent(errors.New("assistant: the pending answer has no question"))
		}
		limit := w.History
		if limit <= 0 {
			limit = 10
		}
		for _, x := range msgs[max(0, idx-1-limit) : idx-1] {
			if x.Status == "done" {
				turn.History = append(turn.History, HistoryMessage{Role: x.Role, Content: x.Content})
			}
		}
		perms := map[rbac.Permission]bool{}
		for _, s := range m.Permissions {
			perms[rbac.Permission(s)] = true
		}
		turn.Question = msgs[idx-1].Content
		turn.Tool = ToolContext{Tenant: tenant, Permissions: perms, Now: now}
		return nil
	})
	if err != nil || !found {
		return err
	}
	if !allowed {
		return w.save(ctx, tenant, p.MessageID, userID, Result{Outcome: OutcomeRefused, Reason: "ai_processing_not_allowed",
			Answer: "The tenant's data policy does not allow sending cost data to the AI model."})
	}
	res := w.Agent.Run(ctx, turn)
	if res.Outcome == OutcomeFailed && job.Attempt < job.MaxAttempts {
		w.Logger.WarnContext(ctx, "assistant answer failed; retrying", slog.String("message_id", p.MessageID), slog.String("reason", res.Reason))
		return errors.New(res.Reason)
	}
	return w.save(ctx, tenant, p.MessageID, userID, res)
}

func (w *Worker) save(ctx context.Context, tenant tenancy.ID, messageID, userID string, res Result) error {
	status := map[string]string{OutcomeAnswered: "done", OutcomeRefused: "refused", OutcomeBlocked: "refused"}[res.Outcome]
	content := res.Answer
	if status == "" {
		status = "failed"
		if content == "" {
			content = "The assistant could not answer. Try again later. / Trợ lý chưa trả lời được, hãy thử lại sau."
		}
	}
	citations, err := json.Marshal(res.Calls)
	if err != nil {
		return err
	}
	cost := w.Prices.Cost(res.InputTokens, res.OutputTokens)
	ctx = context.WithoutCancel(ctx)
	err = db.InTenant(ctx, w.Pool, tenant, func(q *dbgen.Queries) error {
		if err := q.FinishAssistantMessage(ctx, dbgen.FinishAssistantMessageParams{MessageID: messageID, Content: clip(content, 20000),
			Status: status, Citations: citations}); err != nil {
			return err
		}
		if err := q.InsertAssistantUsage(ctx, dbgen.InsertAssistantUsageParams{MessageID: messageID, UserID: userID,
			ModelID: w.Agent.Policy.ModelID, Region: w.Agent.Policy.Region, PromptVersion: PromptVersion,
			InputTokens: int32(min(res.InputTokens, 1<<30)), OutputTokens: int32(min(res.OutputTokens, 1<<30)), //nolint:gosec // bounded
			Cost: cost, LatencyMs: int32(min(res.Latency.Milliseconds(), 1<<30)), ToolRounds: int32(min(res.Rounds, 1000)), //nolint:gosec // bounded
			Tools: res.ToolNames(), Outcome: res.Outcome, Reason: clip(res.Reason, 500)}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorSystem, ActorID: "assistant", Action: "assistant." + res.Outcome,
			TargetType: "assistant_message", TargetID: messageID, Details: map[string]any{"user_id": userID, "model_id": w.Agent.Policy.ModelID,
				"region": w.Agent.Policy.Region, "tools": res.ToolNames(), "input_tokens": res.InputTokens,
				"output_tokens": res.OutputTokens, "reason": res.Reason}})
	})
	if err == nil {
		w.Logger.InfoContext(ctx, "assistant answered", slog.String("message_id", messageID), slog.String("outcome", res.Outcome),
			slog.Int("input_tokens", res.InputTokens), slog.Int("output_tokens", res.OutputTokens), slog.Int("rounds", res.Rounds),
			slog.Int64("latency_ms", res.Latency.Milliseconds()))
	}
	return err
}
