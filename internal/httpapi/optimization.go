package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// OptimizationService serves findings and actions; *optimize.Service implements it.
type OptimizationService interface {
	Summary(ctx context.Context, tenant tenancy.ID) ([]optimize.SummaryLine, error)
	List(ctx context.Context, tenant tenancy.ID, f optimize.Filter) ([]optimize.Finding, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (optimize.Finding, []optimize.Alternative, error)
	RequestOwner(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id, note string) error
	Respond(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, r optimize.Response) error
	Propose(ctx context.Context, tenant tenancy.ID, actor identity.Actor, findingID string, in optimize.ProposeInput) (optimize.Action, error)
	Submit(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string) (identity.Approval, error)
	RecordOutcome(ctx context.Context, tenant tenancy.ID, actor identity.Actor, actionID string, o optimize.Outcome) error
	Actions(ctx context.Context, tenant tenancy.ID, statuses []string, limit int) ([]optimize.Action, error)
	ExportApproved(ctx context.Context, tenant tenancy.ID) ([]byte, error)
	GetOwners(ctx context.Context, tenant tenancy.ID) (optimize.Owners, error)
	SetOwners(ctx context.Context, tenant tenancy.ID, actor identity.Actor, o optimize.Owners) error
}

type optimizationHandlers struct {
	logger *slog.Logger
	svc    OptimizationService
}

func (h optimizationHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidInput
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, optimize.ErrInvalid):
		msg := err.Error()
		if _, rest, ok := strings.Cut(msg, "invalid request: "); ok {
			msg = rest
		}
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", msg)
	case errors.Is(err, optimize.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, optimize.ErrForbidden):
		writeProblem(w, r, http.StatusForbidden, "forbidden", strings.TrimPrefix(err.Error(), "optimize: "))
	case errors.Is(err, optimize.ErrState):
		writeProblem(w, r, http.StatusConflict, "invalid_state", strings.TrimPrefix(err.Error(), "optimize: "))
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func (h optimizationHandlers) summary(w http.ResponseWriter, r *http.Request) {
	lines, err := h.svc.Summary(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}

func (h optimizationHandlers) listFindings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := optimize.Filter{Statuses: splitList(q.Get("status")), AccountID: q.Get("account"),
		IncludeAlternatives: q.Get("alternatives") == "true", Limit: 200}
	if q.Get("mine") == "true" {
		p := PrincipalFrom(r.Context())
		if p.UserID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"findings": []optimize.Finding{}})
			return
		}
		f.OwnerUserID = p.UserID
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			h.fail(w, r, invalidInput{"limit must be an integer in [1, 1000]"})
			return
		}
		f.Limit = n
	}
	list, err := h.svc.List(r.Context(), tenantOf(r), f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": list})
}

func (h optimizationHandlers) getFinding(w http.ResponseWriter, r *http.Request) {
	f, alts, err := h.svc.Get(r.Context(), tenantOf(r), r.PathValue("finding_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"finding": f, "alternatives": alts})
}

type noteRequest struct {
	Note string `json:"note"`
}

func (h optimizationHandlers) requestOwner(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req noteRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.svc.RequestOwner(r.Context(), tenantOf(r), actor, r.PathValue("finding_id"), req.Note); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h optimizationHandlers) respond(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req optimize.Response
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.svc.Respond(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("finding_id"), req); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h optimizationHandlers) propose(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req optimize.ProposeInput
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	a, err := h.svc.Propose(r.Context(), tenantOf(r), actor, r.PathValue("finding_id"), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (h optimizationHandlers) listActions(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.Actions(r.Context(), tenantOf(r), splitList(r.URL.Query().Get("status")), 500)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": list})
}

func (h optimizationHandlers) exportActions(w http.ResponseWriter, r *http.Request) {
	raw, err := h.svc.ExportApproved(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="approved-actions.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

func (h optimizationHandlers) submitAction(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	a, err := h.svc.Submit(r.Context(), tenantOf(r), actor, r.PathValue("action_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, a)
}

func (h optimizationHandlers) recordOutcome(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req optimize.Outcome
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.svc.RecordOutcome(r.Context(), tenantOf(r), actor, r.PathValue("action_id"), req); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h optimizationHandlers) getOwners(w http.ResponseWriter, r *http.Request) {
	o, err := h.svc.GetOwners(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (h optimizationHandlers) setOwners(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	var req optimize.Owners
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.svc.SetOwners(r.Context(), tenantOf(r), actor, req); err != nil {
		h.fail(w, r, err)
		return
	}
	h.getOwners(w, r)
}
