package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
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

// chargebackHandlers serve cost centers, the mapping, periods, versions, adjustments and invoices.
type chargebackHandlers struct {
	serviceBase
	chargeback ChargebackService
}

func (h chargebackHandlers) listCostCenters(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) saveCostCenter(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) getMapping(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) setMapping(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) listPeriods(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) getPeriod(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) requestVersion(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) getVersion(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) journal(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) addAdjustment(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) deleteAdjustment(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) saveInvoice(w http.ResponseWriter, r *http.Request) {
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

func (h chargebackHandlers) deleteInvoice(w http.ResponseWriter, r *http.Request) {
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
