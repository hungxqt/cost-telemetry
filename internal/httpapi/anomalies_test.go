package httpapi

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestAnomalyAndChannelRoutes(t *testing.T) {
	var logs bytes.Buffer
	h, _, fa := serviceDeps(t, &logs)

	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies?from=2027-01-01&to=2027-02-01", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		fa.from.Format("2006-01-02") != "2027-01-01" {
		t.Errorf("list: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies?from=2027-02-01&to=2027-01-01", "", withCookie("viewer", false)); rec.Code != http.StatusBadRequest {
		t.Errorf("reversed range: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/anomalies/a1/status", `{"status":"resolved"}`, withCookie("viewer", true)); rec.Code != http.StatusForbidden {
		t.Errorf("viewer triage: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/anomalies/a1/status", `{"status":"resolved"}`, withCookie("analyst", true)); rec.Code != http.StatusNotFound {
		t.Errorf("analyst triage of unknown anomaly: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/anomalies/rules", "", withCookie("viewer", false)); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"defaults":true`) {
		t.Errorf("rules: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPut, "/api/v1/anomalies/rules", `{"rules":[]}`, withCookie("analyst", true)); rec.Code != http.StatusOK {
		t.Errorf("set rules: %d", rec.Code)
	}

	if rec := serve(t, h, http.MethodGet, "/api/v1/admin/notification-channels", "", withCookie("analyst", false)); rec.Code != http.StatusForbidden {
		t.Errorf("analyst channels: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels", `{"kind":"webhook","display_name":"x","target":"https://h"}`, withCookie("admin", true))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"signing_secret":"secret-once"`) {
		t.Errorf("create webhook: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels", `{"kind":"fax","display_name":"x","target":"1"}`, withCookie("admin", true)); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid channel: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPatch, "/api/v1/admin/notification-channels/c9", `{"enabled":false}`, withCookie("admin", true)); rec.Code != http.StatusNotFound {
		t.Errorf("patch unknown: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/admin/notification-channels/c1/test", "", withCookie("admin", true)); rec.Code != http.StatusAccepted {
		t.Errorf("test: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodDelete, "/api/v1/admin/notification-channels/c1", "", withCookie("admin", false)); rec.Code != http.StatusForbidden {
		t.Errorf("delete without CSRF header: %d", rec.Code)
	}
}
