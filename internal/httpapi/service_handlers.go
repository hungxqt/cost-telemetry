package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/notify"
	"github.com/hungxqt/cost-telemetry/internal/report"
	"github.com/hungxqt/cost-telemetry/internal/ticket"
)

// serviceBase is embedded by the handlers of the budget, anomaly, notification,
// break-glass, chargeback, report and ticket routes. It holds the logger, the
// clock and the mapping from service errors to problem responses.
type serviceBase struct {
	logger *slog.Logger
	now    func() time.Time
}

var errUnavailable = errors.New("not configured")

type problemWithErrors struct {
	problem
	Errors []budget.RowError `json:"errors"`
}

func problemDetail(err error, prefix string) string {
	msg := strings.TrimPrefix(err.Error(), prefix)
	if _, rest, ok := strings.Cut(msg, "invalid request: "); ok {
		return rest
	}
	return msg
}

func (h serviceBase) fail(w http.ResponseWriter, r *http.Request, err error) {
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
	case errors.Is(err, errUnavailable):
		writeProblem(w, r, http.StatusNotFound, "not_configured", "This feature is not configured for this deployment.")
	case errors.Is(err, budget.ErrInvalid), errors.Is(err, anomaly.ErrInvalid), errors.Is(err, notify.ErrInvalid):
		msg := err.Error()
		if _, rest, ok := strings.Cut(msg, "invalid request: "); ok {
			msg = rest
		}
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", msg)
	case errors.Is(err, chargeback.ErrInvalid), errors.Is(err, report.ErrInvalid), errors.Is(err, ticket.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, "invalid_request", problemDetail(err, strings.SplitN(err.Error(), ": ", 2)[0]+": "))
	case errors.Is(err, budget.ErrNotFound), errors.Is(err, anomaly.ErrNotFound), errors.Is(err, notify.ErrNotFound),
		errors.Is(err, chargeback.ErrNotFound), errors.Is(err, report.ErrNotFound), errors.Is(err, ticket.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	case errors.Is(err, budget.ErrNotCreator):
		writeProblem(w, r, http.StatusForbidden, "not_creator", "Only the person who imported this version can submit it.")
	case errors.Is(err, budget.ErrState):
		writeProblem(w, r, http.StatusConflict, "invalid_state", "The version cannot be submitted in its current state.")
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

func (h serviceBase) clock() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}
	return time.Now().UTC()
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
