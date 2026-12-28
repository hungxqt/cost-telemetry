package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/ingestctl"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

type fakeCost struct {
	tenant tenancy.ID
	query  semantic.Query
}

func (f *fakeCost) Overview(_ context.Context, tenant tenancy.ID, month time.Time, metric, currency, _ string) (cost.Overview, error) {
	f.tenant = tenant
	if month.Year() == 2000 {
		return cost.Overview{}, cost.ErrNoData
	}
	amount, _ := money.Parse("1234.5600000001")
	return cost.Overview{Month: month.Format("2006-01"), Metric: metric, Currency: "USD", MonthToDate: amount}, nil
}

func (f *fakeCost) Query(_ context.Context, tenant tenancy.ID, q semantic.Query) (cost.Result, error) {
	f.tenant, f.query = tenant, q
	if _, err := q.Compile(); err != nil {
		return cost.Result{}, err
	}
	return cost.Result{Query: q, Totals: map[string]money.Decimal{}}, nil
}

func (f *fakeCost) DimensionValues(_ context.Context, tenant tenancy.ID, dim string, _, _ time.Time, _ int) ([]cost.Value, error) {
	f.tenant = tenant
	if !semantic.ValidDimension(dim) {
		return nil, errInvalidDimension
	}
	return []cost.Value{{Value: "Amazon EC2"}}, nil
}

func (f *fakeCost) CommitmentCoverage(_ context.Context, tenant tenancy.ID, month time.Time) (cost.Coverage, error) {
	f.tenant = tenant
	eligible, _ := money.Parse("200")
	covered, _ := money.Parse("150")
	ratio, _ := money.Parse("0.75")
	return cost.Coverage{Month: month.Format("2006-01"), Scopes: []cost.ScopeCoverage{
		{Scope: cost.ScopeCompute, Currency: "USD", EligibleListCost: eligible, CoveredListCost: covered, Coverage: &ratio},
	}}, nil
}

var errInvalidDimension = &semanticErr{}

type semanticErr struct{}

func (*semanticErr) Error() string { return "semantic: unknown dimension" }

type fakeIngest struct{ requests int }

func (f *fakeIngest) ListRuns(context.Context, tenancy.ID, int) ([]ingestctl.RunSummary, error) {
	return []ingestctl.RunSummary{{RunID: "run-1", Status: "succeeded", Warnings: []string{}}}, nil
}

func (f *fakeIngest) RequestRun(context.Context, tenancy.ID, string) (string, bool, error) {
	f.requests++
	return "job-1", f.requests == 1, nil
}

type fixedAuth struct{ p *Principal }

func (a fixedAuth) Authenticate(*http.Request) (*Principal, error) { return a.p, nil }

func costDeps(logs *bytes.Buffer, auth Authenticator) (Deps, *fakeCost, *fakeIngest) {
	d := testDeps(logs)
	d.MaxBodyBytes = 1 << 16
	fc, fi := &fakeCost{}, &fakeIngest{}
	d.Auth, d.Cost, d.Ingest = auth, fc, fi
	return d, fc, fi
}

func TestCostRoutesRequireAuthentication(t *testing.T) {
	var logs bytes.Buffer
	d, _, _ := costDeps(&logs, nil)
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/me", "/api/v1/cost/overview", "/api/v1/cost/coverage", "/api/v1/ingest/runs"} {
		if rec := serve(t, h, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without an authenticator: %d", path, rec.Code)
		}
	}
}

func TestPermissionsAreEnforced(t *testing.T) {
	var logs bytes.Buffer
	reader := &Principal{Subject: "u", Tenant: "tenant-a", Permissions: map[Permission]bool{PermissionCostRead: true}}
	d, _, fi := costDeps(&logs, fixedAuth{reader})
	h, _ := NewHandler(d)
	if rec := serve(t, h, http.MethodGet, "/api/v1/cost/overview?month=2026-11", "", nil); rec.Code != http.StatusOK {
		t.Errorf("cost reader on overview: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodPost, "/api/v1/ingest/runs", "", nil); rec.Code != http.StatusForbidden || fi.requests != 0 {
		t.Errorf("cost reader requesting a run: %d (requests %d)", rec.Code, fi.requests)
	}
	rec := serve(t, h, http.MethodGet, "/api/v1/me", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tenant_id":"tenant-a"`) {
		t.Errorf("me: %d %s", rec.Code, rec.Body)
	}
}

func TestOverviewAndETag(t *testing.T) {
	var logs bytes.Buffer
	d, fc, _ := costDeps(&logs, LocalAuthenticator{Tenant: "demo"})
	h, _ := NewHandler(d)
	rec := serve(t, h, http.MethodGet, "/api/v1/cost/overview?month=2026-11&metric=effective_cost", "", nil)
	if rec.Code != http.StatusOK || fc.tenant != "demo" {
		t.Fatalf("overview: %d %s (tenant %q)", rec.Code, rec.Body, fc.tenant)
	}
	if !strings.Contains(rec.Body.String(), `"month_to_date":"1234.5600000001"`) {
		t.Errorf("amounts must be decimal strings: %s", rec.Body)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	rec = serve(t, h, http.MethodGet, "/api/v1/cost/overview?month=2026-11&metric=effective_cost", "", http.Header{"If-None-Match": {etag}})
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("conditional request: %d %q", rec.Code, rec.Body)
	}
	for target, want := range map[string]int{
		"/api/v1/cost/overview?month=2026-13":                                    http.StatusBadRequest,
		"/api/v1/cost/overview?currency=usd":                                     http.StatusBadRequest,
		"/api/v1/cost/overview?month=2000-01":                                    http.StatusNotFound,
		"/api/v1/cost/dimensions/nope/values?start=2026-11-01&end=2026-12-01":    http.StatusBadRequest,
		"/api/v1/cost/dimensions/service/values?start=2026-11-01&end=2026-12-01": http.StatusOK,
		"/api/v1/cost/dimensions/service/values?start=bad&end=2026-12-01":        http.StatusBadRequest,
	} {
		if rec := serve(t, h, http.MethodGet, target, "", nil); rec.Code != want {
			t.Errorf("%s: %d, want %d (%s)", target, rec.Code, want, rec.Body)
		}
	}
}

func TestCommitmentCoverage(t *testing.T) {
	var logs bytes.Buffer
	d, fc, _ := costDeps(&logs, LocalAuthenticator{Tenant: "demo"})
	h, _ := NewHandler(d)
	rec := serve(t, h, http.MethodGet, "/api/v1/cost/coverage?month=2026-11", "", nil)
	if rec.Code != http.StatusOK || fc.tenant != "demo" {
		t.Fatalf("coverage: %d %s (tenant %q)", rec.Code, rec.Body, fc.tenant)
	}
	for _, want := range []string{`"month":"2026-11"`, `"scope":"compute"`, `"coverage":"0.75"`, `"eligible_list_cost":"200"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("coverage body lacks %s: %s", want, rec.Body)
		}
	}
	if rec.Header().Get("ETag") == "" {
		t.Error("coverage has no ETag")
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/cost/coverage?month=26-11", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid month: %d", rec.Code)
	}
}

func TestQueryValidation(t *testing.T) {
	var logs bytes.Buffer
	d, fc, _ := costDeps(&logs, LocalAuthenticator{Tenant: "demo"})
	h, _ := NewHandler(d)
	body, _ := json.Marshal(map[string]any{
		"metric": "billed_cost", "start": "2026-10-01", "end": "2026-12-01", "granularity": "month",
		"group_by": []string{"service"}, "filters": []map[string]any{{"dimension": "region", "values": []string{"ap-southeast-1"}}},
	})
	rec := serve(t, h, http.MethodPost, "/api/v1/cost/query", string(body), nil)
	if rec.Code != http.StatusOK || fc.query.Granularity != semantic.Month || fc.query.GroupBy[0] != "service" {
		t.Fatalf("query: %d %s %+v", rec.Code, rec.Body, fc.query)
	}
	for name, b := range map[string]string{
		"unknown field":     `{"start":"2026-10-01","end":"2026-11-01","sql":"x"}`,
		"bad date":          `{"start":"10/01/2026","end":"2026-11-01"}`,
		"unknown dimension": `{"start":"2026-10-01","end":"2026-11-01","group_by":["sub_account_id"]}`,
		"two objects":       `{"start":"2026-10-01","end":"2026-11-01"}{}`,
	} {
		if rec := serve(t, h, http.MethodPost, "/api/v1/cost/query", b, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestRequestRunIsAccepted(t *testing.T) {
	var logs bytes.Buffer
	d, _, fi := costDeps(&logs, LocalAuthenticator{Tenant: "demo"})
	h, _ := NewHandler(d)
	rec := serve(t, h, http.MethodPost, "/api/v1/ingest/runs", "", nil)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"created":true`) {
		t.Errorf("first request: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, h, http.MethodPost, "/api/v1/ingest/runs", "", nil)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"created":false`) || fi.requests != 2 {
		t.Errorf("second request: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, h, http.MethodGet, "/api/v1/ingest/runs?limit=0", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("limit=0: %d", rec.Code)
	}
}
