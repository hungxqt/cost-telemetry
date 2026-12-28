package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/budget"
)

func TestBudgetRoutes(t *testing.T) {
	var logs bytes.Buffer
	h, fb, _ := serviceDeps(t, &logs)

	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/template", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != xlsxType || rec.Body.Len() < 1000 {
		t.Errorf("template: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body, hdr := multipartBody(t, map[string]string{"name": "FY27", "currency": "USD"}, []byte("xlsx-bytes"))
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", body, merge(withCookie("viewer", true), hdr)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer import: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", body, merge(withCookie("analyst", true), hdr)); rec.Code != http.StatusCreated {
		t.Fatalf("analyst import: %d %s", rec.Code, rec.Body)
	}
	if len(fb.imported) != 1 || fb.imported[0].Name != "FY27" || fb.imported[0].Filename != "plan.xlsx" || string(fb.imported[0].Data) != "xlsx-bytes" {
		t.Errorf("imported = %+v", fb.imported)
	}
	bad, hdr := multipartBody(t, map[string]string{"name": "x"}, []byte("bad"))
	rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", bad, merge(withCookie("analyst", true), hdr))
	var p struct {
		Code   string            `json:"code"`
		Errors []budget.RowError `json:"errors"`
	}
	if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != "invalid_file" || p.Errors[0].Row != 3 {
		t.Errorf("invalid file: %d %s", rec.Code, rec.Body)
	}
	noFile, hdr := multipartBody(t, map[string]string{"name": "x"}, nil)
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions", noFile, merge(withCookie("analyst", true), hdr)); rec.Code != http.StatusBadRequest {
		t.Errorf("missing file: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/budgets/versions/v1/submit", "", withCookie("analyst", true)); rec.Code != http.StatusAccepted {
		t.Errorf("submit: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/versions/v9", "", withCookie("viewer", false)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown version: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/status?month=2027-13", "", withCookie("viewer", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("bad month: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/budgets/status?month=2027-03", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"month":"2027-03"`) {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
}
