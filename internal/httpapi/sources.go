package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// SourceService manages data sources; *sources.Service implements it.
type SourceService interface {
	List(ctx context.Context, tenant tenancy.ID) ([]sources.Source, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (sources.Source, error)
	Create(ctx context.Context, tenant tenancy.ID, actor sources.Actor, in sources.CreateInput) (sources.Source, error)
	SetEnabled(ctx context.Context, tenant tenancy.ID, actor sources.Actor, id string, enabled bool) error
	RequestReload(ctx context.Context, tenant tenancy.ID, actor sources.Actor, id string, period *time.Time, reason string) (string, error)
	RequestCheck(ctx context.Context, tenant tenancy.ID, actor sources.Actor, id string) (string, error)
	Snapshots(ctx context.Context, tenant tenancy.ID, id string, limit int) ([]sources.Snapshot, error)
	Coverage(ctx context.Context, tenant tenancy.ID, id string, from time.Time) ([]sources.CoverageCell, error)
	Conflicts(ctx context.Context, tenant tenancy.ID) ([]sources.CoverageCell, error)
	Authorities(ctx context.Context, tenant tenancy.ID) ([]sources.AuthorityRule, error)
	SetAuthority(ctx context.Context, tenant tenancy.ID, actor sources.Actor, r sources.AuthorityRule) error
	Lineage(ctx context.Context, tenant tenancy.ID, start, end time.Time) ([]sources.LineageItem, error)
	Providers(ctx context.Context, tenant tenancy.ID) ([]sources.ProviderStatus, error)
}

// sourceHandlers serve data sources, their health and lineage.
type sourceHandlers struct {
	serviceBase
	sources SourceService
}

func (h sourceHandlers) failSource(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sources.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), "sources: invalid request: "))
	case errors.Is(err, sources.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, sources.ErrConflict):
		writeProblem(w, r, http.StatusConflict, "conflict", strings.TrimPrefix(err.Error(), "sources: conflict: "))
	default:
		h.fail(w, r, err)
	}
}

func (h sourceHandlers) actor(w http.ResponseWriter, r *http.Request) (sources.Actor, bool) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return sources.Actor{}, false
	}
	p := PrincipalFrom(r.Context())
	if p == nil {
		writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in first.")
		return sources.Actor{}, false
	}
	a := sources.Actor{Type: audit.ActorUser, ID: p.UserID, RequestID: RequestID(r.Context())}
	if p.UserID == "" {
		a = sources.Actor{Type: audit.ActorOperator, ID: p.Subject, RequestID: RequestID(r.Context())}
	}
	return a, true
}

// providers lists the data providers, their capabilities and the tenant's
// status for each one, without any source configuration.
func (h sourceHandlers) providers(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"providers": provider.All()}
	if h.sources != nil {
		st, err := h.sources.Providers(r.Context(), tenantOf(r))
		if err != nil {
			h.failSource(w, r, err)
			return
		}
		out["status"] = st
	} else {
		out["status"] = []sources.ProviderStatus{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h sourceHandlers) listSources(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	list, err := h.sources.List(r.Context(), tenantOf(r))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": list})
}

func (h sourceHandlers) getSource(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	s, err := h.sources.Get(r.Context(), tenantOf(r), r.PathValue("source_id"))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h sourceHandlers) createSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	var in sources.CreateInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	// Local directories are a development feature of the CLI only.
	if (in.Azure != nil && in.Azure.LocalDir != "") || (in.GCP != nil && in.GCP.LocalDir != "") ||
		(in.AWS != nil && strings.HasPrefix(in.AWS.ExportURI, "file://")) {
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", "local sources can only be added with the ingest CLI")
		return
	}
	s, err := h.sources.Create(r.Context(), tenantOf(r), actor, in)
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (h sourceHandlers) updateSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.Enabled == nil {
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", "enabled is required")
		return
	}
	id := r.PathValue("source_id")
	if err := h.sources.SetEnabled(r.Context(), tenantOf(r), actor, id, *in.Enabled); err != nil {
		h.failSource(w, r, err)
		return
	}
	s, err := h.sources.Get(r.Context(), tenantOf(r), id)
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h sourceHandlers) checkSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	job, err := h.sources.RequestCheck(r.Context(), tenantOf(r), actor, r.PathValue("source_id"))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job})
}

func (h sourceHandlers) reloadSource(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Period string `json:"billing_period"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	var period *time.Time
	if in.Period != "" {
		if !monthPattern.MatchString(in.Period) {
			writeProblem(w, r, http.StatusBadRequest, "invalid_request", "billing_period must be YYYY-MM")
			return
		}
		t, _ := time.Parse("2006-01", in.Period)
		period = &t
	}
	id, err := h.sources.RequestReload(r.Context(), tenantOf(r), actor, r.PathValue("source_id"), period, in.Reason)
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"request_id": id})
}

func (h sourceHandlers) snapshots(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	limit := 24
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeProblem(w, r, http.StatusBadRequest, "invalid_request", "limit must be 1 to 100")
			return
		}
		limit = n
	}
	list, err := h.sources.Snapshots(r.Context(), tenantOf(r), r.PathValue("source_id"), limit)
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": list})
}

func monthQuery(r *http.Request, name string, def time.Time) (time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	if !monthPattern.MatchString(v) {
		return time.Time{}, invalidInput{name + " must be YYYY-MM"}
	}
	t, _ := time.Parse("2006-01", v)
	return t, nil
}

func (h sourceHandlers) coverage(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	now := h.clock()
	from, err := monthQuery(r, "from", time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -2, 0))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	cells, err := h.sources.Coverage(r.Context(), tenantOf(r), r.PathValue("source_id"), from)
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cells": cells})
}

func (h sourceHandlers) conflicts(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	cells, err := h.sources.Conflicts(r.Context(), tenantOf(r))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	rules, err := h.sources.Authorities(r.Context(), tenantOf(r))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conflicts": cells, "authorities": rules})
}

func (h sourceHandlers) setAuthority(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	var in sources.AuthorityRule
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.sources.SetAuthority(r.Context(), tenantOf(r), actor, in); err != nil {
		h.failSource(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lineage lists the snapshots behind the mart rows of a date range, so a
// number on a dashboard can be traced to its delivery and run.
func (h sourceHandlers) lineage(w http.ResponseWriter, r *http.Request) {
	if h.sources == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	now := h.clock()
	month, err := monthQuery(r, "month", time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	items, err := h.sources.Lineage(r.Context(), tenantOf(r), month, month.AddDate(0, 1, 0))
	if err != nil {
		h.failSource(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"month": month.Format("2006-01"), "lineage": items})
}
