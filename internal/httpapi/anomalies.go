package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// AnomalyService lists and triages anomalies; *anomaly.Service implements it.
type AnomalyService interface {
	List(ctx context.Context, tenant tenancy.ID, from, to time.Time, statuses []string, limit int) ([]anomaly.Anomaly, error)
	SetStatus(ctx context.Context, tenant tenancy.ID, actorID, requestID, id, status, note string) (anomaly.Anomaly, error)
	Rules(ctx context.Context, tenant tenancy.ID) ([]anomaly.Rule, bool, error)
	SetRules(ctx context.Context, tenant tenancy.ID, actorID, requestID string, rules []anomaly.Rule) error
}

// anomalyHandlers list and triage anomalies and hold the detection rules.
type anomalyHandlers struct {
	serviceBase
	anomalies AnomalyService
}

func (h anomalyHandlers) listAnomalies(w http.ResponseWriter, r *http.Request) {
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

func (h anomalyHandlers) setAnomalyStatus(w http.ResponseWriter, r *http.Request) {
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

func (h anomalyHandlers) anomalyRules(w http.ResponseWriter, r *http.Request) {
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

func (h anomalyHandlers) setAnomalyRules(w http.ResponseWriter, r *http.Request) {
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
