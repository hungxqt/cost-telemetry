package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

// Phase 6 permissions.
const (
	PermissionChargebackRead   = rbac.ChargebackRead
	PermissionChargebackManage = rbac.ChargebackManage
	PermissionReportsRead      = rbac.ReportsRead
	PermissionReportsCreate    = rbac.ReportsCreate
	PermissionReportsSchedule  = rbac.ReportsSchedule
	PermissionTicketsRead      = rbac.TicketsRead
	PermissionTicketsManage    = rbac.TicketsManage
	PermissionTicketsRespond   = rbac.TicketsRespond
	PermissionTicketsConfigure = rbac.TicketsConfigure
)

// ChargebackService is the API side of chargeback; *chargeback.Service implements it.
type ChargebackService interface {
	CostCenters(ctx context.Context, tenant tenancy.ID) ([]chargeback.CostCenter, error)
	SaveCostCenter(ctx context.Context, tenant tenancy.ID, actor identity.Actor, c chargeback.CostCenter) (chargeback.CostCenter, error)
	GetMapping(ctx context.Context, tenant tenancy.ID) (chargeback.Mapping, error)
	SetMapping(ctx context.Context, tenant tenancy.ID, actor identity.Actor, m chargeback.Mapping) error
	Periods(ctx context.Context, tenant tenancy.ID) ([]chargeback.PeriodSummary, error)
	Period(ctx context.Context, tenant tenancy.ID, period time.Time) (chargeback.PeriodDetail, error)
	Request(ctx context.Context, tenant tenancy.ID, actor identity.Actor, period time.Time, kind, reason, override string) (chargeback.Version, identity.Approval, error)
	GetVersion(ctx context.Context, tenant tenancy.ID, period time.Time, version int32) (chargeback.VersionDetail, error)
	Journal(ctx context.Context, tenant tenancy.ID, period time.Time, version int32, delta bool) ([]byte, string, error)
	AddAdjustment(ctx context.Context, tenant tenancy.ID, actor identity.Actor, a chargeback.Adjustment) (chargeback.Adjustment, error)
	DeleteAdjustment(ctx context.Context, tenant tenancy.ID, actor identity.Actor, id string) error
	SaveInvoice(ctx context.Context, tenant tenancy.ID, actor identity.Actor, inv chargeback.Invoice) error
	DeleteInvoice(ctx context.Context, tenant tenancy.ID, actor identity.Actor, sourceID, period, ref string) error
}

// ReportService is the API side of reports; *report.Service implements it.
type ReportService interface {
	Request(ctx context.Context, tenant tenancy.ID, actor identity.Actor, kind string, period time.Time, version *int32, locale string) (report.Report, error)
	List(ctx context.Context, tenant tenancy.ID) ([]report.Report, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (report.Report, error)
	File(ctx context.Context, tenant tenancy.ID, id, name string) (report.File, error)
	GetSchedule(ctx context.Context, tenant tenancy.ID) (report.Schedule, error)
	SetSchedule(ctx context.Context, tenant tenancy.ID, actor identity.Actor, sc report.Schedule) error
}

// TicketService is the API side of tickets; *ticket.Service implements it.
type TicketService interface {
	Create(ctx context.Context, tenant tenancy.ID, actor identity.Actor, in ticket.CreateInput) (ticket.Ticket, error)
	List(ctx context.Context, tenant tenancy.ID, statuses []string, assignee string) ([]ticket.Ticket, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (ticket.Ticket, error)
	Apply(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, u ticket.Update) (ticket.Ticket, error)
	SetItem(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id string, no int32, done bool) (ticket.Ticket, error)
	Rollback(ctx context.Context, tenant tenancy.ID, actor identity.Actor, perms map[rbac.Permission]bool, id, reason string) (ticket.Ticket, error)
	GetSLA(ctx context.Context, tenant tenancy.ID) (map[string]ticket.Target, error)
	SetSLA(ctx context.Context, tenant tenancy.ID, actor identity.Actor, targets map[string]ticket.Target) error
}

type phase6Handlers struct {
	logger     *slog.Logger
	chargeback ChargebackService
	reports    ReportService
	tickets    TicketService
}

var errUnavailable = errors.New("not configured")

func problemDetail(err error, prefix string) string {
	msg := strings.TrimPrefix(err.Error(), prefix)
	if _, rest, ok := strings.Cut(msg, "invalid request: "); ok {
		return rest
	}
	return msg
}

func (h phase6Handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidInput
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, errUnavailable):
		writeProblem(w, r, http.StatusNotFound, "not_configured", "This feature is not configured for this deployment.")
	case errors.Is(err, chargeback.ErrInvalid), errors.Is(err, report.ErrInvalid), errors.Is(err, ticket.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", problemDetail(err, strings.SplitN(err.Error(), ": ", 2)[0]+": "))
	case errors.Is(err, chargeback.ErrNotFound), errors.Is(err, report.ErrNotFound), errors.Is(err, ticket.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, chargeback.ErrUnreconciled):
		writeProblem(w, r, http.StatusConflict, "unreconciled", strings.TrimPrefix(err.Error(), "chargeback: "))
	case errors.Is(err, chargeback.ErrState), errors.Is(err, ticket.ErrState):
		writeProblem(w, r, http.StatusConflict, "invalid_state", problemDetail(err, strings.SplitN(err.Error(), ": ", 2)[0]+": "))
	case errors.Is(err, ticket.ErrForbidden):
		writeProblem(w, r, http.StatusForbidden, "forbidden", strings.TrimPrefix(err.Error(), "ticket: "))
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

var monthOnly = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

func periodOf(r *http.Request) (time.Time, error) {
	s := r.PathValue("period")
	if !monthOnly.MatchString(s) {
		return time.Time{}, invalidInput{"period must be YYYY-MM"}
	}
	t, _ := time.Parse("2006-01", s)
	return t, nil
}

func versionOf(r *http.Request) (int32, error) {
	v, err := strconv.ParseInt(r.PathValue("version"), 10, 32)
	if err != nil || v < 1 {
		return 0, invalidInput{"version must be a positive integer"}
	}
	return int32(v), nil
}

func attachment(w http.ResponseWriter, name, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, name, url.PathEscape(name)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Served as an attachment with nosniff, so browsers never render it.
	_, _ = w.Write(body) //nolint:gosec // G705: attachment, see above
}

// ---------------------------------------------------------------- chargeback

func (h phase6Handlers) listCostCenters(w http.ResponseWriter, r *http.Request) {
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	list, err := h.chargeback.CostCenters(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cost_centers": list})
}

func (h phase6Handlers) saveCostCenter(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var c chargeback.CostCenter
	if err := decodeJSON(r, &c); err != nil {
		h.fail(w, r, err)
		return
	}
	c.ID = r.PathValue("cost_center_id")
	out, err := h.chargeback.SaveCostCenter(r.Context(), tenantOf(r), actor, c)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h phase6Handlers) getMapping(w http.ResponseWriter, r *http.Request) {
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	m, err := h.chargeback.GetMapping(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h phase6Handlers) setMapping(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var m chargeback.Mapping
	if err := decodeJSON(r, &m); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.chargeback.SetMapping(r.Context(), tenantOf(r), actor, m); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h phase6Handlers) listPeriods(w http.ResponseWriter, r *http.Request) {
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	list, err := h.chargeback.Periods(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"periods": list})
}

func (h phase6Handlers) getPeriod(w http.ResponseWriter, r *http.Request) {
	period, err := periodOf(r)
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	d, err := h.chargeback.Period(r.Context(), tenantOf(r), period)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

type versionRequest struct {
	Kind           string `json:"kind"`
	Reason         string `json:"reason"`
	OverrideReason string `json:"override_reason"`
}

func (h phase6Handlers) requestVersion(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	period, err := periodOf(r)
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	var req versionRequest
	if err == nil {
		err = decodeJSON(r, &req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v, appr, err := h.chargeback.Request(r.Context(), tenantOf(r), actor, period, req.Kind, req.Reason, req.OverrideReason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"version": v, "approval": appr})
}

func (h phase6Handlers) getVersion(w http.ResponseWriter, r *http.Request) {
	period, err := periodOf(r)
	var version int32
	if err == nil {
		version, err = versionOf(r)
	}
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	d, err := h.chargeback.GetVersion(r.Context(), tenantOf(r), period, version)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h phase6Handlers) journal(w http.ResponseWriter, r *http.Request) {
	period, err := periodOf(r)
	var version int32
	if err == nil {
		version, err = versionOf(r)
	}
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	raw, name, err := h.chargeback.Journal(r.Context(), tenantOf(r), period, version, r.URL.Query().Get("delta") == "true")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	attachment(w, name, "text/csv; charset=utf-8", raw)
}

func (h phase6Handlers) addAdjustment(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	_, err := periodOf(r)
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	var a chargeback.Adjustment
	if err == nil {
		err = decodeJSON(r, &a)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	a.Period = r.PathValue("period")
	out, err := h.chargeback.AddAdjustment(r.Context(), tenantOf(r), actor, a)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h phase6Handlers) deleteAdjustment(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.chargeback == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	if err := h.chargeback.DeleteAdjustment(r.Context(), tenantOf(r), actor, r.PathValue("adjustment_id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h phase6Handlers) saveInvoice(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	_, err := periodOf(r)
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	var inv chargeback.Invoice
	if err == nil {
		err = decodeJSON(r, &inv)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	inv.Period = r.PathValue("period")
	if err := h.chargeback.SaveInvoice(r.Context(), tenantOf(r), actor, inv); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h phase6Handlers) deleteInvoice(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	_, err := periodOf(r)
	if err == nil && h.chargeback == nil {
		err = errUnavailable
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.chargeback.DeleteInvoice(r.Context(), tenantOf(r), actor, r.PathValue("source_id"), r.PathValue("period"),
		r.PathValue("invoice_ref")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- reports

func (h phase6Handlers) listReports(w http.ResponseWriter, r *http.Request) {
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

func (h phase6Handlers) requestReport(w http.ResponseWriter, r *http.Request) {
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

func (h phase6Handlers) getReport(w http.ResponseWriter, r *http.Request) {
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

func (h phase6Handlers) reportFile(w http.ResponseWriter, r *http.Request) {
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

func (h phase6Handlers) getReportSchedule(w http.ResponseWriter, r *http.Request) {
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

func (h phase6Handlers) setReportSchedule(w http.ResponseWriter, r *http.Request) {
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

// ---------------------------------------------------------------- tickets

func (h phase6Handlers) listTickets(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	assignee := ""
	if r.URL.Query().Get("mine") == "true" {
		assignee = actor.UserID
	}
	list, err := h.tickets.List(r.Context(), tenantOf(r), splitList(r.URL.Query().Get("status")), assignee)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tickets": list})
}

func (h phase6Handlers) createTicket(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var in ticket.CreateInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Create(r.Context(), tenantOf(r), actor, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h phase6Handlers) getTicket(w http.ResponseWriter, r *http.Request) {
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	out, err := h.tickets.Get(r.Context(), tenantOf(r), r.PathValue("ticket_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h phase6Handlers) updateTicket(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var u ticket.Update
	if err := decodeJSON(r, &u); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Apply(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), u)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type checklistRequest struct {
	Done bool `json:"done"`
}

func (h phase6Handlers) setChecklistItem(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	no, err := strconv.ParseInt(r.PathValue("item_no"), 10, 32)
	var req checklistRequest
	if err != nil || no < 1 {
		err = invalidInput{"item_no must be a positive integer"}
	} else {
		err = decodeJSON(r, &req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.SetItem(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), int32(no), req.Done)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type rollbackRequest struct {
	Reason string `json:"reason"`
}

func (h phase6Handlers) rollbackTicket(w http.ResponseWriter, r *http.Request) {
	actor, p, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var req rollbackRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.tickets.Rollback(r.Context(), tenantOf(r), actor, p.Permissions, r.PathValue("ticket_id"), req.Reason)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h phase6Handlers) getSLA(w http.ResponseWriter, r *http.Request) {
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	out, err := h.tickets.GetSLA(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

type slaRequest struct {
	Targets map[string]ticket.Target `json:"targets"`
}

func (h phase6Handlers) setSLA(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := requireUser(w, r)
	if !ok {
		return
	}
	if h.tickets == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	var req slaRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.tickets.SetSLA(r.Context(), tenantOf(r), actor, req.Targets); err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func phase6Routes(h phase6Handlers) []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/api/v1/chargeback/cost-centers", Permission: PermissionChargebackRead, Handler: h.listCostCenters},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/cost-centers/{cost_center_id}", Permission: PermissionChargebackManage, Handler: h.saveCostCenter},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/mapping", Permission: PermissionChargebackRead, Handler: h.getMapping},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/mapping", Permission: PermissionChargebackManage, Handler: h.setMapping},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods", Permission: PermissionChargebackRead, Handler: h.listPeriods},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}", Permission: PermissionChargebackRead, Handler: h.getPeriod},
		{Method: http.MethodPost, Path: "/api/v1/chargeback/periods/{period}/versions", Permission: PermissionChargebackManage, Handler: h.requestVersion},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}/versions/{version}", Permission: PermissionChargebackRead, Handler: h.getVersion},
		{Method: http.MethodGet, Path: "/api/v1/chargeback/periods/{period}/versions/{version}/journal", Permission: PermissionChargebackRead, Handler: h.journal},
		{Method: http.MethodPost, Path: "/api/v1/chargeback/periods/{period}/adjustments", Permission: PermissionChargebackManage, Handler: h.addAdjustment},
		{Method: http.MethodDelete, Path: "/api/v1/chargeback/adjustments/{adjustment_id}", Permission: PermissionChargebackManage, Handler: h.deleteAdjustment},
		{Method: http.MethodPut, Path: "/api/v1/chargeback/periods/{period}/invoices", Permission: PermissionChargebackManage, Handler: h.saveInvoice},
		{Method: http.MethodDelete, Path: "/api/v1/chargeback/periods/{period}/invoices/{source_id}/{invoice_ref}", Permission: PermissionChargebackManage, Handler: h.deleteInvoice},
		{Method: http.MethodGet, Path: "/api/v1/reports", Permission: PermissionReportsRead, Handler: h.listReports},
		{Method: http.MethodPost, Path: "/api/v1/reports", Permission: PermissionReportsCreate, Handler: h.requestReport},
		{Method: http.MethodGet, Path: "/api/v1/reports/{report_id}", Permission: PermissionReportsRead, Handler: h.getReport},
		{Method: http.MethodGet, Path: "/api/v1/reports/{report_id}/files/{name}", Permission: PermissionReportsRead, Handler: h.reportFile},
		{Method: http.MethodGet, Path: "/api/v1/admin/reports/schedule", Permission: PermissionReportsSchedule, Handler: h.getReportSchedule},
		{Method: http.MethodPut, Path: "/api/v1/admin/reports/schedule", Permission: PermissionReportsSchedule, Handler: h.setReportSchedule},
		{Method: http.MethodGet, Path: "/api/v1/tickets", Permission: PermissionTicketsRead, Handler: h.listTickets},
		{Method: http.MethodPost, Path: "/api/v1/tickets", Permission: PermissionTicketsManage, Handler: h.createTicket},
		{Method: http.MethodGet, Path: "/api/v1/tickets/sla", Permission: PermissionTicketsRead, Handler: h.getSLA},
		{Method: http.MethodPut, Path: "/api/v1/admin/tickets/sla", Permission: PermissionTicketsConfigure, Handler: h.setSLA},
		{Method: http.MethodGet, Path: "/api/v1/tickets/{ticket_id}", Permission: PermissionTicketsRead, Handler: h.getTicket},
		{Method: http.MethodPatch, Path: "/api/v1/tickets/{ticket_id}", Permission: PermissionTicketsRespond, Handler: h.updateTicket},
		{Method: http.MethodPut, Path: "/api/v1/tickets/{ticket_id}/checklist/{item_no}", Permission: PermissionTicketsRespond, Handler: h.setChecklistItem},
		{Method: http.MethodPost, Path: "/api/v1/tickets/{ticket_id}/rollback", Permission: PermissionTicketsManage, Handler: h.rollbackTicket},
	}
}
