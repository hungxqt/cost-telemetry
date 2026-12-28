package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/fx"
	"github.com/hungxqt/cost-telemetry/internal/governance"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeGovernance struct {
	got   governance.Input
	actor governance.Actor
}

func (f *fakeGovernance) Get(context.Context, tenancy.ID) (governance.Status, error) {
	return governance.Status{Policy: governance.Default(), ProcessingRegion: "ap-southeast-1"}, nil
}

func (f *fakeGovernance) Set(_ context.Context, _ tenancy.ID, actor governance.Actor, in governance.Input) (governance.Policy, error) {
	f.got, f.actor = in, actor
	if in.ExpectedVersion != 0 {
		return governance.Policy{}, governance.ErrConflict
	}
	if _, err := in.Validate(); err != nil {
		return governance.Policy{}, err
	}
	return governance.Policy{AllowedProviders: in.AllowedProviders, Version: 1}, nil
}

type fakeFX struct{ converted fx.ConvertInput }

func (f *fakeFX) Create(context.Context, tenancy.ID, fx.Actor, fx.CreateInput) (fx.RateSet, error) {
	return fx.RateSet{ID: "s1", Version: 1}, nil
}
func (f *fakeFX) List(context.Context, tenancy.ID) ([]fx.RateSet, error) { return []fx.RateSet{}, nil }
func (f *fakeFX) Get(context.Context, tenancy.ID, string) (fx.RateSet, error) {
	return fx.RateSet{}, fx.ErrNotFound
}
func (f *fakeFX) Convert(_ context.Context, _ tenancy.ID, in fx.ConvertInput) (fx.Conversion, error) {
	f.converted = in
	return fx.Conversion{To: in.To, Lines: []fx.Line{}, Missing: []string{}, Complete: true}, nil
}

func TestGovernanceAndFXRoutes(t *testing.T) {
	var logs bytes.Buffer
	d, fi := sessionDeps(&logs)
	fi.sessions["analyst"] = &identity.Session{Tenant: "tenant-a", UserID: "analyst-1", Roles: []rbac.Role{rbac.FinOpsAnalyst}}
	gov, rates := &fakeGovernance{}, &fakeFX{}
	d.Governance, d.FX = gov, rates
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	policy := `{"allowed_providers":["aws","azure"],"raw_retention_days":400,"aggregate_retention_months":37,"ai_processing":true,"expected_version":0,"reason":"finance approved"}`
	cases := []struct {
		who, method, path, body string
		want                    int
		code                    string
	}{
		{"viewer", http.MethodGet, "/api/v1/governance/policy", "", http.StatusForbidden, "forbidden"},
		{"analyst", http.MethodGet, "/api/v1/governance/policy", "", http.StatusOK, ""},
		// Only tenant administrators change the policy.
		{"analyst", http.MethodPut, "/api/v1/governance/policy", policy, http.StatusForbidden, "forbidden"},
		{"admin", http.MethodPut, "/api/v1/governance/policy", policy, http.StatusOK, ""},
		{"admin", http.MethodPut, "/api/v1/governance/policy", strings.Replace(policy, `"expected_version":0`, `"expected_version":3`, 1), http.StatusConflict, "conflict"},
		{"admin", http.MethodPut, "/api/v1/governance/policy", strings.Replace(policy, `"aws","azure"`, `"oracle"`, 1), http.StatusBadRequest, "invalid_request"},
		{"viewer", http.MethodGet, "/api/v1/fx/rate-sets", "", http.StatusOK, ""},
		{"viewer", http.MethodPost, "/api/v1/fx/rate-sets", `{}`, http.StatusForbidden, "forbidden"},
		{"analyst", http.MethodPost, "/api/v1/fx/rate-sets", `{"name":"t","effective_date":"2027-03-31","source":"treasury","rates":[]}`, http.StatusCreated, ""},
		{"viewer", http.MethodGet, "/api/v1/fx/rate-sets/00000000-0000-4000-8000-000000000001", "", http.StatusNotFound, "not_found"},
		// A conversion always names its rate set.
		{"viewer", http.MethodGet, "/api/v1/cost/converted?month=2027-03&to=USD", "", http.StatusBadRequest, "invalid_request"},
		{"viewer", http.MethodGet, "/api/v1/cost/converted?month=2027-03&to=usd&rate_set=s1", "", http.StatusBadRequest, "invalid_request"},
		{"viewer", http.MethodGet, "/api/v1/cost/converted?month=2027-03&to=USD&rate_set=s1&provider=gcp", "", http.StatusOK, ""},
	}
	for _, c := range cases {
		rec := serve(t, h, c.method, c.path, c.body, withCookie(c.who, c.method != http.MethodGet))
		if rec.Code != c.want || (c.code != "" && !strings.Contains(rec.Body.String(), `"code":"`+c.code+`"`)) {
			t.Errorf("%s %s %s = %d %s, want %d %s", c.who, c.method, c.path, rec.Code, rec.Body, c.want, c.code)
		}
	}
	if gov.actor.Type != "user" || gov.actor.ID == "" {
		t.Errorf("policy change actor %+v", gov.actor)
	}
	if rates.converted.Provider != "gcp" || rates.converted.To != "USD" || rates.converted.Month.Format("2006-01") != "2027-03" {
		t.Errorf("conversion input %+v", rates.converted)
	}
}
