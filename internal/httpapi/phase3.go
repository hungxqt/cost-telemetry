package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// BudgetService manages budget versions; *budget.Service implements it.
type BudgetService interface {
	Import(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in budget.ImportInput) (budget.Version, error)
	Versions(ctx context.Context, tenant tenancy.ID) ([]budget.Version, error)
	Version(ctx context.Context, tenant tenancy.ID, id string) (budget.Version, []budget.LineView, error)
	Submit(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) (identity.Approval, error)
	Status(ctx context.Context, tenant tenancy.ID, month, now time.Time) (budget.Status, error)
}

// AnomalyService lists and triages anomalies; *anomaly.Service implements it.
type AnomalyService interface {
	List(ctx context.Context, tenant tenancy.ID, from, to time.Time, statuses []string, limit int) ([]anomaly.Anomaly, error)
	SetStatus(ctx context.Context, tenant tenancy.ID, actorID, requestID, id, status, note string) (anomaly.Anomaly, error)
	Rules(ctx context.Context, tenant tenancy.ID) ([]anomaly.Rule, bool, error)
	SetRules(ctx context.Context, tenant tenancy.ID, actorID, requestID string, rules []anomaly.Rule) error
}

// NotificationService manages channels; *notify.Service implements it.
type NotificationService interface {
	List(ctx context.Context, tenant tenancy.ID) ([]notify.Channel, error)
	Create(ctx context.Context, tenant tenancy.ID, actor notify.Actor, in notify.ChannelInput) (notify.Channel, string, error)
	Update(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string, p notify.ChannelPatch) (notify.Channel, error)
	Delete(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string) error
	Test(ctx context.Context, tenant tenancy.ID, actor notify.Actor, id string) (string, error)
	Deliveries(ctx context.Context, tenant tenancy.ID, limit int) ([]notify.Delivery, error)
}

// BreakglassService signs in with emergency credentials; *identity.Service implements it.
type BreakglassService interface {
	BreakglassLogin(ctx context.Context, tenant tenancy.ID, email, password, code, requestID string) (string, time.Duration, error)
	CreateSessionFor(ctx context.Context, tenant tenancy.ID, userID, userAgent string, maxAge time.Duration) (string, time.Time, error)
}

type phase3Handlers struct {
	logger     *slog.Logger
	budgets    BudgetService
	anomalies  AnomalyService
	channels   NotificationService
	breakglass BreakglassService
	auth       AuthConfig
	now        func() time.Time
}

type problemWithErrors struct {
	problem
	Errors []budget.RowError `json:"errors"`
}

func (h phase3Handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		invalid invalidInput
		file    *budget.InvalidFileError
	)
	switch {
	case errors.As(err, &file):
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(problemWithErrors{problem: problem{Type: "about:blank",
			Title: http.StatusText(http.StatusUnprocessableEntity), Status: http.StatusUnprocessableEntity,
			Detail: "The file does not match the budget template.", Instance: r.URL.Path, Code: "invalid_file",
			RequestID: RequestID(r.Context())}, Errors: file.Errors})
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, budget.ErrInvalid), errors.Is(err, anomaly.ErrInvalid), errors.Is(err, notify.ErrInvalid):
		msg := err.Error()
		if _, rest, ok := strings.Cut(msg, "invalid request: "); ok {
			msg = rest
		}
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", msg)
	case errors.Is(err, budget.ErrNotFound), errors.Is(err, anomaly.ErrNotFound), errors.Is(err, notify.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, budget.ErrNotCreator):
		writeProblem(w, r, http.StatusForbidden, "not_creator", "Only the person who imported this version can submit it.")
	case errors.Is(err, budget.ErrState):
		writeProblem(w, r, http.StatusConflict, "invalid_state", "The version cannot be submitted in its current state.")
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

func (h phase3Handlers) clock() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}
	return time.Now().UTC()
}

// ---- budgets -------------------------------------------------------------------

const xlsxType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

func (h phase3Handlers) budgetTemplate(w http.ResponseWriter, r *http.Request) {
	raw, err := budget.Template()
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", xlsxType)
	w.Header().Set("Content-Disposition", `attachment; filename="budget-template.xlsx"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	_, _ = w.Write(raw)
}

func (h phase3Handlers) listBudgetVersions(w http.ResponseWriter, r *http.Request) {
	list, err := h.budgets.Versions(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": list})
}

func (h phase3Handlers) importBudget(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if err := r.ParseMultipartForm(2 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.fail(w, r, invalidInput{"the upload is too large; the file must be smaller than 960 KiB"})
			return
		}
		h.fail(w, r, invalidInput{"the request must be multipart/form-data with a file field"})
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	file, hdr, err := r.FormFile("file")
	if err != nil {
		h.fail(w, r, invalidInput{"the file field is required"})
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, budget.MaxFileBytes+1))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := h.budgets.Import(r.Context(), tenantOf(r), actor, budget.ImportInput{
		Name: r.FormValue("name"), Metric: r.FormValue("metric"), Currency: r.FormValue("currency"),
		Filename: hdr.Filename, Data: data,
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (h phase3Handlers) getBudgetVersion(w http.ResponseWriter, r *http.Request) {
	v, lines, err := h.budgets.Version(r.Context(), tenantOf(r), r.PathValue("version_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v, "lines": lines})
}

func (h phase3Handlers) submitBudget(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	a, err := h.budgets.Submit(r.Context(), tenantOf(r), actor, r.PathValue("version_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, a)
}

func (h phase3Handlers) budgetStatus(w http.ResponseWriter, r *http.Request) {
	now := h.clock()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if s := r.URL.Query().Get("month"); s != "" {
		if !monthPattern.MatchString(s) {
			h.fail(w, r, invalidInput{"month must be YYYY-MM"})
			return
		}
		month, _ = time.Parse("2006-01", s)
	}
	st, err := h.budgets.Status(r.Context(), tenantOf(r), month, now)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// ---- anomalies -------------------------------------------------------------------

func (h phase3Handlers) listAnomalies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := h.clock()
	to := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	from := to.AddDate(0, 0, -90)
	var err error
	if s := q.Get("from"); s != "" {
		if from, err = parseDate("from", s); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if s := q.Get("to"); s != "" {
		if to, err = parseDate("to", s); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if !to.After(from) || to.Sub(from) > 800*24*time.Hour {
		h.fail(w, r, invalidInput{"from must be before to, within 800 days"})
		return
	}
	statuses := []string{"open", "acknowledged"}
	if s := q.Get("status"); s != "" {
		statuses = strings.Split(s, ",")
	}
	limit := 200
	if s := q.Get("limit"); s != "" {
		if limit, err = strconv.Atoi(s); err != nil || limit < 1 || limit > 500 {
			h.fail(w, r, invalidInput{"limit must be an integer in [1, 500]"})
			return
		}
	}
	list, err := h.anomalies.List(r.Context(), tenantOf(r), from, to, statuses, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"anomalies": list})
}

type anomalyStatusRequest struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

func (h phase3Handlers) setAnomalyStatus(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req anomalyStatusRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	a, err := h.anomalies.SetStatus(r.Context(), tenantOf(r), actor.UserID, actor.RequestID, r.PathValue("anomaly_id"), req.Status, req.Note)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (h phase3Handlers) anomalyRules(w http.ResponseWriter, r *http.Request) {
	rules, defaults, err := h.anomalies.Rules(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "defaults": defaults, "dimensions": semantic.SortedDimensionNames()})
}

type rulesRequest struct {
	Rules []anomaly.Rule `json:"rules"`
}

func (h phase3Handlers) setAnomalyRules(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req rulesRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.anomalies.SetRules(r.Context(), tenantOf(r), actor.UserID, actor.RequestID, req.Rules); err != nil {
		h.fail(w, r, err)
		return
	}
	h.anomalyRules(w, r)
}

// ---- notification channels ------------------------------------------------------

func notifyActor(r *http.Request) notify.Actor {
	p := PrincipalFrom(r.Context())
	return notify.Actor{UserID: p.UserID, RequestID: RequestID(r.Context())}
}

func (h phase3Handlers) listChannels(w http.ResponseWriter, r *http.Request) {
	list, err := h.channels.List(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": list, "event_types": notify.EventTypes})
}

func (h phase3Handlers) createChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	var in notify.ChannelInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	c, secret, err := h.channels.Create(r.Context(), tenantOf(r), notifyActor(r), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := map[string]any{"channel": c}
	if secret != "" {
		out["signing_secret"] = secret
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h phase3Handlers) updateChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	var p notify.ChannelPatch
	if err := decodeJSON(r, &p); err != nil {
		h.fail(w, r, err)
		return
	}
	c, err := h.channels.Update(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id"), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h phase3Handlers) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	if err := h.channels.Delete(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h phase3Handlers) testChannel(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := requireUser(w, r); !ok {
		return
	}
	id, err := h.channels.Test(r.Context(), tenantOf(r), notifyActor(r), r.PathValue("channel_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"event_id": id})
}

func (h phase3Handlers) listDeliveries(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			h.fail(w, r, invalidInput{"limit must be an integer in [1, 500]"})
			return
		}
		limit = n
	}
	list, err := h.channels.Deliveries(r.Context(), tenantOf(r), limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": list})
}

// ---- break-glass sign-in ----------------------------------------------------------

type breakglassRequest struct {
	Tenant   string `json:"tenant"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

// breakglassLogin signs in with emergency credentials (ADR-0008). Every
// failure answers the same 401, so the response does not reveal whether an
// account exists or is locked.
func (h phase3Handlers) breakglassLogin(w http.ResponseWriter, r *http.Request) {
	if h.breakglass == nil {
		writeProblem(w, r, http.StatusNotFound, "breakglass_disabled", "Break-glass sign-in is not enabled.")
		return
	}
	if r.Header.Get(csrfHeader) != "1" {
		writeProblem(w, r, http.StatusForbidden, "csrf", "The request lacks the "+csrfHeader+" header.")
		return
	}
	var req breakglassRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	tenant := h.auth.DefaultTenant
	if req.Tenant != "" {
		id, err := tenancy.ParseID(req.Tenant)
		if err != nil {
			h.fail(w, r, invalidInput{"tenant is not a valid tenant ID"})
			return
		}
		tenant = id
	}
	if tenant == "" || len(req.Email) > 320 || len(req.Password) > 256 || len(req.Code) > 16 {
		h.fail(w, r, invalidInput{"tenant, email, password and code are required"})
		return
	}
	userID, maxAge, err := h.breakglass.BreakglassLogin(r.Context(), tenant, req.Email, req.Password, req.Code, RequestID(r.Context()))
	if err != nil {
		if !errors.Is(err, identity.ErrBreakglassDenied) && !errors.Is(err, identity.ErrBreakglassLocked) {
			h.logger.ErrorContext(r.Context(), "break-glass sign-in failed", slog.Any("error", err))
		}
		h.logger.WarnContext(r.Context(), "break-glass sign-in refused", slog.String("tenant_id", tenant.String()),
			slog.String("alarm", "login_failure"))
		writeProblem(w, r, http.StatusUnauthorized, "invalid_credentials", "The credentials are not valid.")
		return
	}
	cookie, expires, err := h.breakglass.CreateSessionFor(r.Context(), tenant, userID, r.UserAgent(), maxAge)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.logger.WarnContext(r.Context(), "break-glass sign-in", slog.String("tenant_id", tenant.String()),
		slog.String("user_id", userID), slog.String("alarm", "breakglass_used"))
	// Secure is false only with CT_ENVIRONMENT=local (config refuses it elsewhere).
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: cookie, Path: "/", Expires: expires, //nolint:gosec // see above
		HttpOnly: true, Secure: h.auth.CookieSecure, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}
