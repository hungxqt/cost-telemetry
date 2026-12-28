package httpapi

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
)

// TestServiceRoutesCheckPermissionsFirst covers the permission matrix of the
// chargeback, report and ticket routes; the services are not configured, so
// every allowed request ends in not_configured.
func TestServiceRoutesCheckPermissionsFirst(t *testing.T) {
	var logs bytes.Buffer
	d, fi := sessionDeps(&logs)
	fi.sessions["analyst"] = &identity.Session{Tenant: "tenant-a", UserID: "analyst-1", Roles: []rbac.Role{rbac.FinOpsAnalyst}}
	fi.sessions["owner"] = &identity.Session{Tenant: "tenant-a", UserID: "owner-1", Roles: []rbac.Role{rbac.AppOwner}}
	fi.sessions["approver"] = &identity.Session{Tenant: "tenant-a", UserID: "approver-1", Roles: []rbac.Role{rbac.Approver}}
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		who, method, path, body string
		want                    int
	}{
		{"viewer", http.MethodGet, "/api/v1/chargeback/periods", "", http.StatusNotFound},
		{"owner", http.MethodGet, "/api/v1/chargeback/periods", "", http.StatusForbidden},
		{"viewer", http.MethodPost, "/api/v1/chargeback/periods/2027-03/versions", `{"kind":"close"}`, http.StatusForbidden},
		{"approver", http.MethodPost, "/api/v1/chargeback/periods/2027-03/versions", `{"kind":"close"}`, http.StatusForbidden},
		{"analyst", http.MethodPost, "/api/v1/chargeback/periods/2027-13/versions", `{"kind":"close"}`, http.StatusBadRequest},
		{"analyst", http.MethodPost, "/api/v1/chargeback/periods/2027-03/versions", `{"kind":"close"}`, http.StatusNotFound},
		{"viewer", http.MethodGet, "/api/v1/chargeback/periods/2027-03/versions/0/journal", "", http.StatusBadRequest},
		{"viewer", http.MethodPost, "/api/v1/reports", `{"kind":"monthly","billing_period":"2027-03"}`, http.StatusForbidden},
		{"approver", http.MethodPost, "/api/v1/reports", `{"kind":"monthly","billing_period":"2027-03"}`, http.StatusNotFound},
		{"analyst", http.MethodPut, "/api/v1/admin/reports/schedule", `{"enabled":true,"day":5,"locale":"vi"}`, http.StatusForbidden},
		{"admin", http.MethodPut, "/api/v1/admin/reports/schedule", `{"enabled":true,"day":5,"locale":"vi"}`, http.StatusNotFound},
		{"viewer", http.MethodPatch, "/api/v1/tickets/t1", `{"comment":"x"}`, http.StatusForbidden},
		{"owner", http.MethodPatch, "/api/v1/tickets/t1", `{"comment":"x"}`, http.StatusNotFound},
		{"owner", http.MethodPost, "/api/v1/tickets", `{"title":"abc","priority":"p3"}`, http.StatusForbidden},
		{"owner", http.MethodPost, "/api/v1/tickets/t1/rollback", `{"reason":"x"}`, http.StatusForbidden},
		{"analyst", http.MethodPut, "/api/v1/admin/tickets/sla", `{"targets":{}}`, http.StatusForbidden},
	}
	for _, c := range cases {
		write := c.method != http.MethodGet
		rec := serve(t, h, c.method, c.path, c.body, withCookie(c.who, write))
		if rec.Code != c.want {
			t.Errorf("%s %s %s = %d, want %d (%s)", c.who, c.method, c.path, rec.Code, c.want, rec.Body)
		}
		if c.want == http.StatusNotFound && !strings.Contains(rec.Body.String(), "not_configured") {
			t.Errorf("%s %s: %s", c.method, c.path, rec.Body)
		}
	}
}
