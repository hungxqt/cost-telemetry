package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/identity"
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

// budgetHandlers serve budget versions, the import template and budget status.
type budgetHandlers struct {
	serviceBase
	budgets BudgetService
}

const xlsxType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

func (h budgetHandlers) budgetTemplate(w http.ResponseWriter, r *http.Request) {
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

func (h budgetHandlers) listBudgetVersions(w http.ResponseWriter, r *http.Request) {
	list, err := h.budgets.Versions(r.Context(), tenantOf(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": list})
}

func (h budgetHandlers) importBudget(w http.ResponseWriter, r *http.Request) {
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

func (h budgetHandlers) getBudgetVersion(w http.ResponseWriter, r *http.Request) {
	v, lines, err := h.budgets.Version(r.Context(), tenantOf(r), r.PathValue("version_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v, "lines": lines})
}

func (h budgetHandlers) submitBudget(w http.ResponseWriter, r *http.Request) {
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

func (h budgetHandlers) budgetStatus(w http.ResponseWriter, r *http.Request) {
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
