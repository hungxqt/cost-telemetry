package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/fx"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// GovernanceService reads and changes the tenant's data policy;
// *governance.Service implements it.
type GovernanceService interface {
	Get(ctx context.Context, tenant tenancy.ID) (governance.Status, error)
	Set(ctx context.Context, tenant tenancy.ID, actor governance.Actor, in governance.Input) (governance.Policy, error)
}

// FXService manages exchange rate sets and conversions; *fx.Service
// implements it.
type FXService interface {
	Create(ctx context.Context, tenant tenancy.ID, actor fx.Actor, in fx.CreateInput) (fx.RateSet, error)
	List(ctx context.Context, tenant tenancy.ID) ([]fx.RateSet, error)
	Get(ctx context.Context, tenant tenancy.ID, id string) (fx.RateSet, error)
	Convert(ctx context.Context, tenant tenancy.ID, in fx.ConvertInput) (fx.Conversion, error)
}

type governanceHandlers struct {
	serviceBase
	policy GovernanceService
	fx     FXService
}

// who returns the audit actor of the request.
func who(r *http.Request) (actorType, id, requestID string, ok bool) {
	p := PrincipalFrom(r.Context())
	if p == nil {
		return "", "", "", false
	}
	if p.UserID == "" {
		return audit.ActorOperator, p.Subject, RequestID(r.Context()), true
	}
	return audit.ActorUser, p.UserID, RequestID(r.Context()), true
}

func (h governanceHandlers) failGovernance(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, governance.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), "governance: invalid request: "))
	case errors.Is(err, governance.ErrConflict):
		writeProblem(w, r, http.StatusConflict, "conflict", "The policy was changed by someone else; reload it and try again.")
	case errors.Is(err, fx.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), "fx: invalid request: "))
	case errors.Is(err, fx.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The rate set does not exist.")
	default:
		h.fail(w, r, err)
	}
}

func (h governanceHandlers) getPolicy(w http.ResponseWriter, r *http.Request) {
	if h.policy == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	st, err := h.policy.Get(r.Context(), tenantOf(r))
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (h governanceHandlers) setPolicy(w http.ResponseWriter, r *http.Request) {
	if h.policy == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	t, id, req, ok := who(r)
	if !ok {
		writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in first.")
		return
	}
	var in governance.Input
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	p, err := h.policy.Set(r.Context(), tenantOf(r), governance.Actor{Type: t, ID: id, RequestID: req}, in)
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h governanceHandlers) listRateSets(w http.ResponseWriter, r *http.Request) {
	if h.fx == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	sets, err := h.fx.List(r.Context(), tenantOf(r))
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rate_sets": sets})
}

func (h governanceHandlers) getRateSet(w http.ResponseWriter, r *http.Request) {
	if h.fx == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	set, err := h.fx.Get(r.Context(), tenantOf(r), r.PathValue("rate_set_id"))
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

func (h governanceHandlers) createRateSet(w http.ResponseWriter, r *http.Request) {
	if h.fx == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	t, id, req, ok := who(r)
	if !ok {
		writeProblem(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in first.")
		return
	}
	var in fx.CreateInput
	if err := decodeJSON(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	set, err := h.fx.Create(r.Context(), tenantOf(r), fx.Actor{Type: t, ID: id, RequestID: req}, in)
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, set)
}

// converted converts a month's totals into one currency with a rate set;
// the original amounts stay in the answer.
func (h governanceHandlers) converted(w http.ResponseWriter, r *http.Request) {
	if h.fx == nil {
		h.fail(w, r, errUnavailable)
		return
	}
	q := r.URL.Query()
	now := time.Now().UTC()
	month, err := monthQuery(r, "month", time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	metric := q.Get("metric")
	switch metric {
	case "", "billed_cost", "effective_cost", "list_cost":
	default:
		h.fail(w, r, invalidInput{"metric must be billed_cost, effective_cost or list_cost"})
		return
	}
	prov := q.Get("provider")
	switch prov {
	case "", "aws", "azure", "gcp":
	default:
		h.fail(w, r, invalidInput{"provider must be aws, azure or gcp"})
		return
	}
	if !currencyPattern.MatchString(q.Get("to")) {
		h.fail(w, r, invalidInput{"to must be a three-letter currency code"})
		return
	}
	if q.Get("rate_set") == "" {
		h.fail(w, r, invalidInput{"rate_set is required: conversion always names the rate set it uses"})
		return
	}
	out, err := h.fx.Convert(r.Context(), tenantOf(r), fx.ConvertInput{Month: month, Metric: metric, Provider: prov,
		To: q.Get("to"), RateSetID: q.Get("rate_set")})
	if err != nil {
		h.failGovernance(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
