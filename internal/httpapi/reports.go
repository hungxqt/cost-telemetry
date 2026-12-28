package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// ReportService is the API side of reports; *report.Service implements it.
type ReportService interface {
	Request(ctx context.Context, tenant tenancy.ID, actor identity.Actor, kind string, period time.Time, version *int32, locale string) (report.Report, error)
	List(ctx context.Context, tenant tenancy.ID) ([]report.Report, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (report.Report, error)
	File(ctx context.Context, tenant tenancy.ID, id, name string) (report.File, error)
	GetSchedule(ctx context.Context, tenant tenancy.ID) (report.Schedule, error)
	SetSchedule(ctx context.Context, tenant tenancy.ID, actor identity.Actor, sc report.Schedule) error
}

// reportHandlers request and serve reports and hold the monthly schedule.
type reportHandlers struct {
	serviceBase
	reports ReportService
}

func (h reportHandlers) listReports(w http.ResponseWriter, r *http.Request) {
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	list, err := h.reports.List(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": list})
}

type reportRequest struct {
	Kind    string `json:"kind"`
	Period  string `json:"billing_period"`
	Version *int32 `json:"version"`
	Locale  string `json:"locale"`
}

func (h reportHandlers) requestReport(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var req reportRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if !monthOnly.MatchString(req.Period) {
		h.fail(w, r, invalidInput{"billing_period must be YYYY-MM"})
		return
	}
	period, _ := time.Parse("2006-01", req.Period)
	out, err := h.reports.Request(r.Context(), tenantOf(r), actor, req.Kind, period, req.Version, req.Locale)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (h reportHandlers) getReport(w http.ResponseWriter, r *http.Request) {
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	out, err := h.reports.Get(r.Context(), tenantOf(r), r.PathValue("report_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h reportHandlers) reportFile(w http.ResponseWriter, r *http.Request) {
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	f, err := h.reports.File(r.Context(), tenantOf(r), r.PathValue("report_id"), r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("X-CT-SHA256", f.SHA256)
	attachment(w, f.Name, f.ContentType, f.Content)
}

func (h reportHandlers) getReportSchedule(w http.ResponseWriter, r *http.Request) {
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	sc, err := h.reports.GetSchedule(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sc)
}

func (h reportHandlers) setReportSchedule(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.reports == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var sc report.Schedule
	if err := decodeJSON(r, &sc); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.reports.SetSchedule(r.Context(), tenantOf(r), actor, sc); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sc)
}
