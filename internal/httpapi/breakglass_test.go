package httpapi

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestBreakglassLogin(t *testing.T) {
	var logs bytes.Buffer
	h, _, _ := serviceDeps(t, &logs)
	csrf := http.Header{}
	csrf.Set(csrfHeader, "1")
	if rec := serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"right","code":"123456"}`, nil); rec.Code != http.StatusForbidden {
		t.Errorf("without CSRF header: %d", rec.Code)
	}
	rec := serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"wrong","code":"123456"}`, csrf)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid_credentials") {
		t.Errorf("locked or wrong: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, h, http.MethodPost, "/api/v1/auth/breakglass", `{"email":"ops@example.com","password":"right","code":"123456"}`, csrf)
	cookie := rec.Header().Get("Set-Cookie")
	if rec.Code != http.StatusNoContent || !strings.Contains(cookie, "tenant-a.bg-session") || !strings.Contains(cookie, "HttpOnly") ||
		!strings.Contains(cookie, "Secure") {
		t.Errorf("login: %d %s", rec.Code, cookie)
	}
	if !strings.Contains(logs.String(), `"alarm":"breakglass_used"`) {
		t.Error("break-glass use must raise the alarm")
	}
}
