package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// CostReader reads the cost mart; *cost.Service implements it.
type CostReader interface {
	Overview(ctx context.Context, tenant tenancy.ID, month time.Time, metric, currency, provider string) (cost.Overview, error)
	Query(ctx context.Context, tenant tenancy.ID, q semantic.Query) (cost.Result, error)
	DimensionValues(ctx context.Context, tenant tenancy.ID, dimension string, start, end time.Time, limit int) ([]cost.Value, error)
	CommitmentCoverage(ctx context.Context, tenant tenancy.ID, month time.Time) (cost.Coverage, error)
}

// IngestControl lists and requests pipeline runs; ingestctl.Control implements it.
type IngestControl interface {
	ListRuns(ctx context.Context, tenant tenancy.ID, limit int) ([]ingestctl.RunSummary, error)
	RequestRun(ctx context.Context, tenant tenancy.ID, trigger string) (string, bool, error)
}

type costHandlers struct {
	logger *slog.Logger
	cost   CostReader
	ingest IngestControl
}

func tenantOf(r *http.Request) tenancy.ID {
	t, _ := tenancy.FromContext(r.Context())
	return t
}

var (
	monthPattern    = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// writeCached writes v with a strong ETag and answers 304 when the client
// already has the same representation (ADR-0002).
func writeCached(w http.ResponseWriter, r *http.Request, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
		return
	}
	sum := sha256.Sum256(buf.Bytes())
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Vary", "Authorization, Cookie")
	if match := r.Header.Get("If-None-Match"); match != "" {
		for _, m := range strings.Split(match, ",") {
			if strings.TrimSpace(m) == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (h costHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var invalid invalidInput
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", invalid.msg)
	case errors.Is(err, cost.ErrNoData):
		writeProblem(w, r, http.StatusNotFound, "no_data", "There is no cost data for the requested period yet.")
	case isSemanticError(err):
		writeProblem(w, r, http.StatusBadRequest, "invalid_query", strings.TrimPrefix(err.Error(), "semantic: "))
	case errors.Is(err, context.Canceled):
		writeProblem(w, r, http.StatusServiceUnavailable, "cancelled", "The request was cancelled.")
	default:
		h.logger.ErrorContext(r.Context(), "request failed", slog.Any("error", err))
		writeProblem(w, r, http.StatusInternalServerError, "internal_error", "An unexpected error occurred.")
	}
}

type invalidInput struct{ msg string }

func (e invalidInput) Error() string { return e.msg }

func isSemanticError(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "semantic: ")
}

func (h costHandlers) overview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	monthStr := q.Get("month")
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if monthStr != "" {
		if !monthPattern.MatchString(monthStr) {
			h.fail(w, r, invalidInput{"month must be YYYY-MM"})
			return
		}
		month, _ = time.Parse("2006-01", monthStr)
	}
	currency := q.Get("currency")
	if currency != "" && !currencyPattern.MatchString(currency) {
		h.fail(w, r, invalidInput{"currency must be a three-letter code"})
		return
	}
	provider := q.Get("provider")
	switch provider {
	case "", "aws", "azure", "gcp":
	default:
		h.fail(w, r, invalidInput{"provider must be aws, azure or gcp"})
		return
	}
	ov, err := h.cost.Overview(r.Context(), tenantOf(r), month, q.Get("metric"), currency, provider)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeCached(w, r, ov)
}

// monthParam reads the optional month query parameter; the default is the
// current month.
func monthParam(r *http.Request) (time.Time, error) {
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if s := r.URL.Query().Get("month"); s != "" {
		if !monthPattern.MatchString(s) {
			return time.Time{}, invalidInput{"month must be YYYY-MM"}
		}
		month, _ = time.Parse("2006-01", s)
	}
	return month, nil
}

// coverage answers GET /api/v1/cost/coverage: the share of compute and
// database usage that Savings Plans and reservations covered in a month.
func (h costHandlers) coverage(w http.ResponseWriter, r *http.Request) {
	month, err := monthParam(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	c, err := h.cost.CommitmentCoverage(r.Context(), tenantOf(r), month)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeCached(w, r, c)
}

// queryRequest is the JSON body of POST /api/v1/cost/query. Dates are
// calendar days; end is exclusive.
type queryRequest struct {
	Metric      string            `json:"metric"`
	Start       string            `json:"start"`
	End         string            `json:"end"`
	Granularity string            `json:"granularity"`
	GroupBy     []string          `json:"group_by"`
	Filters     []semantic.Filter `json:"filters"`
	Limit       int               `json:"limit"`
}

func parseDate(name, s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, invalidInput{name + " must be a date YYYY-MM-DD"}
	}
	return t, nil
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return invalidInput{"the request body is too large"}
		}
		return invalidInput{"the request body is not valid JSON for this operation"}
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return invalidInput{"the request body must contain one JSON object"}
	}
	return nil
}

func (h costHandlers) query(w http.ResponseWriter, r *http.Request) {
	var req queryRequest
	if err := decodeJSON(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	start, err := parseDate("start", req.Start)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	end, err := parseDate("end", req.End)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	res, err := h.cost.Query(r.Context(), tenantOf(r), semantic.Query{
		Metric: req.Metric, Start: start, End: end, Granularity: semantic.Granularity(req.Granularity),
		GroupBy: req.GroupBy, Filters: req.Filters, Limit: req.Limit,
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, queryResponse{
		Metric: res.Query.Metric, Start: req.Start, End: req.End, Granularity: string(res.Query.Granularity),
		GroupBy: nonNil(res.Query.GroupBy), Series: res.Series, Totals: res.Totals,
	})
}

type queryResponse struct {
	Metric      string                   `json:"metric"`
	Start       string                   `json:"start"`
	End         string                   `json:"end"`
	Granularity string                   `json:"granularity"`
	GroupBy     []string                 `json:"group_by"`
	Series      []cost.Series            `json:"series"`
	Totals      map[string]money.Decimal `json:"totals"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (h costHandlers) dimensionValues(w http.ResponseWriter, r *http.Request) {
	dim := r.PathValue("dimension")
	q := r.URL.Query()
	start, err := parseDate("start", q.Get("start"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	end, err := parseDate("end", q.Get("end"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	limit := 200
	if s := q.Get("limit"); s != "" {
		if limit, err = strconv.Atoi(s); err != nil {
			h.fail(w, r, invalidInput{"limit must be an integer"})
			return
		}
	}
	vals, err := h.cost.DimensionValues(r.Context(), tenantOf(r), dim, start, end, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeCached(w, r, map[string]any{"dimension": dim, "values": vals})
}

func catalog(w http.ResponseWriter, r *http.Request) {
	writeCached(w, r, map[string]any{
		"metrics":    semantic.Metrics(),
		"dimensions": semantic.Dimensions(),
		"tag_prefix": semantic.TagPrefix,
	})
}

func (h costHandlers) listRuns(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 100 {
			h.fail(w, r, invalidInput{"limit must be an integer in [1, 100]"})
			return
		}
		limit = n
	}
	runs, err := h.ingest.ListRuns(r.Context(), tenantOf(r), limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h costHandlers) requestRun(w http.ResponseWriter, r *http.Request) {
	id, created, err := h.ingest.RequestRun(r.Context(), tenantOf(r), "manual")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": id, "created": created})
}
