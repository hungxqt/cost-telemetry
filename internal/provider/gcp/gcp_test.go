package gcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

func token(context.Context) (federation.Token, error) {
	return federation.NewToken("gcp-token", time.Now().Add(time.Hour)), nil
}

type bqServer struct {
	*httptest.Server
	dryBytes string
	queries  atomic.Int32
	last     map[string]any
}

func newBQ(t *testing.T, handle func(req map[string]any) (int, string)) *bqServer {
	b := &bqServer{dryBytes: "1000"}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bigquery/v2/projects/job-project/queries"):
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			b.last = req
			if req["dryRun"] == true {
				_, _ = io.WriteString(w, `{"jobComplete":true,"totalBytesProcessed":"`+b.dryBytes+`"}`)
				return
			}
			b.queries.Add(1)
			status, body := handle(req)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/queries/job-1"):
			if r.URL.Query().Get("pageToken") != "p2" {
				t.Errorf("page token = %q", r.URL.Query().Get("pageToken"))
			}
			_, _ = io.WriteString(w, `{"jobComplete":true,"jobReference":{"projectId":"job-project","jobId":"job-1"},
"schema":{"fields":[{"name":"period"},{"name":"watermark"},{"name":"row_count"}]},
"rows":[{"f":[{"v":"2026-12"},{"v":"2026-12-09T06:00:00.000000Z"},{"v":"20"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(b.Close)
	return b
}

func TestDeliveriesPageAndParse(t *testing.T) {
	b := newBQ(t, func(req map[string]any) (int, string) {
		if req["maximumBytesBilled"] != "5000" || req["parameterMode"] != "NAMED" {
			return http.StatusBadRequest, `{"error":{"message":"bad request"}}`
		}
		return http.StatusOK, `{"jobComplete":true,"jobReference":{"projectId":"job-project","jobId":"job-1"},"pageToken":"p2",
"totalBytesProcessed":"1000","totalBytesBilled":"10485760",
"schema":{"fields":[{"name":"period"},{"name":"watermark"},{"name":"row_count"}]},
"rows":[{"f":[{"v":"2026-11"},{"v":"2026-12-01T06:00:00.123456Z"},{"v":"3000"}]}]}`
	})
	c := &collector{bq: &BigQuery{Endpoint: b.URL, Project: "job-project", Location: "US", Token: token, HTTP: b.Client(), MaxBytesBilled: 5000},
		table: "`p.d.t`"}
	ds, err := c.Deliveries(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Period.Format("2006-01") != "2026-11" || *ds[0].SourceRows != 3000 ||
		ds[0].ID != "2026-12-01T06:00:00.123456Z/3000" || ds[1].Period.Format("2006-01") != "2026-12" {
		t.Errorf("deliveries = %+v", ds)
	}
}

func TestQueryCostLimit(t *testing.T) {
	b := newBQ(t, func(map[string]any) (int, string) { return http.StatusOK, `{"jobComplete":true}` })
	b.dryBytes = "999999999"
	bq := &BigQuery{Endpoint: b.URL, Project: "job-project", Token: token, HTTP: b.Client(), MaxBytesBilled: 1000}
	_, err := bq.Query(context.Background(), "SELECT 1", nil, func([]string, [][]*string) error { return nil })
	if st, _ := provider.StatusOf(err); st != provider.StatusPolicyBlocked {
		t.Fatalf("over the limit: %v", err)
	}
	if b.queries.Load() != 0 {
		t.Error("the query ran although the dry run was over the limit")
	}
}

func TestBigQueryErrorClassification(t *testing.T) {
	cases := map[string]provider.Status{
		`{"error":{"code":403,"message":"Access Denied","errors":[{"reason":"accessDenied"}]}}`:          provider.StatusPermissionDenied,
		`{"error":{"code":400,"message":"Unrecognized name: Foo","errors":[{"reason":"invalidQuery"}]}}`: provider.StatusSchema,
		`{"error":{"code":400,"message":"limit","errors":[{"reason":"bytesBilledLimitExceeded"}]}}`:      provider.StatusPolicyBlocked,
		`{"error":{"code":503,"message":"try later","errors":[{"reason":"backendError"}]}}`:              provider.StatusUnavailable,
	}
	for body, want := range cases {
		var qr queryResponse
		_ = json.Unmarshal([]byte(body), &qr)
		if got, _ := provider.StatusOf(bigQueryError(qr.Error.Code, qr)); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
}

func TestFetchWritesTextValuesAndLabels(t *testing.T) {
	b := newBQ(t, func(req map[string]any) (int, string) {
		if !strings.Contains(req["query"].(string), "x_ExportTime <= @watermark") {
			return http.StatusBadRequest, `{"error":{"message":"no watermark"}}`
		}
		return http.StatusOK, `{"jobComplete":true,"jobReference":{"projectId":"job-project","jobId":"job-2"},
"schema":{"fields":[{"name":"BilledCost"},{"name":"BillingCurrency"},{"name":"x_Labels"}]},
"rows":[{"f":[{"v":"12.3456789012"},{"v":"USD"},{"v":"[{\"key\":\"team\",\"value\":\"data\"}]"}]},
        {"f":[{"v":"-0.000001"},{"v":"USD"},{"v":null}]}]}`
	})
	c := &collector{bq: &BigQuery{Endpoint: b.URL, Project: "job-project", Token: token, HTTP: b.Client()}, table: "`p.d.t`"}
	dir := t.TempDir()
	files, err := c.Fetch(context.Background(), testDelivery(), dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %+v, %v", files, err)
	}
	f, err := os.Open(files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rows := make([]Row, 4)
	n, _ := parquet.NewGenericReader[Row](f).Read(rows)
	if n != 2 || *rows[0].BilledCost != "12.3456789012" || *rows[0].Tags != `{"team":"data"}` || rows[1].Tags != nil {
		t.Errorf("rows = %d %+v", n, rows[:n])
	}
}

func testDelivery() provider.Delivery {
	return provider.Delivery{Period: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ID: "w/2",
		Files: []provider.RemoteFile{{Ref: "2026-12-01T06:00:00.000000Z"}}}
}

func TestStandardExportIsSameOrigin(t *testing.T) {
	b := newBQ(t, func(req map[string]any) (int, string) {
		return http.StatusOK, `{"jobComplete":true,"schema":{"fields":[{"name":"month"},{"name":"currency"},{"name":"billed"}]},
"rows":[{"f":[{"v":"202611"},{"v":"USD"},{"v":"100.000000001"}]}]}`
	})
	s := StandardExport{BQ: &BigQuery{Endpoint: b.URL, Project: "job-project", Token: token, HTTP: b.Client()}, Table: "`p.d.std`"}
	got, err := s.MonthlyTotals(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || got["2026-11"]["USD"].String() != "100.000000001" {
		t.Errorf("totals = %v, %v", got, err)
	}
	if s.Basis().Assurance != provider.AssuranceSameOrigin {
		t.Error("the standard export is not an independent reference")
	}
}

func TestLabelsJSON(t *testing.T) {
	raw := `[{"key":"env","value":"prod"},{"key":"team","value":"Data"}]`
	got, err := LabelsJSON(&raw)
	if err != nil || *got != `{"env":"prod","team":"Data"}` {
		t.Errorf("labels = %v, %v", got, err)
	}
	empty := "[]"
	if got, _ := LabelsJSON(&empty); got != nil {
		t.Error("no labels must stay NULL")
	}
	bad := "{"
	if _, err := LabelsJSON(&bad); err == nil {
		t.Error("malformed labels must fail")
	}
}

func TestCellIdentityReadsOrImpersonates(t *testing.T) {
	const sa = "ct-cost-read@contoso-billing.iam.gserviceaccount.com"
	var impersonated atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cell-token" || r.URL.Path != "/projects/-/serviceAccounts/"+sa+":generateAccessToken" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		impersonated.Add(1)
		_, _ = io.WriteString(w, `{"accessToken":"customer-token","expireTime":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
	}))
	defer srv.Close()
	cell := func(context.Context) (federation.Token, error) {
		return federation.NewToken("cell-token", time.Now().Add(time.Hour)), nil
	}
	a := Adapter{Identity: cell, Google: &federation.Google{HTTP: srv.Client(), CredentialsURL: srv.URL, Cache: &federation.Cache{}}}
	direct := provider.Source{Row: dbgen.CtDataSource{SourceID: "g1", Kind: "gcp_focus", Provider: "gcp"}, GCP: &dbgen.CtDataSourceGcp{}}
	tok, err := a.Token(direct)(context.Background())
	if err != nil || tok.Value() != "cell-token" {
		t.Fatalf("direct: %q, %v", tok.Value(), err)
	}
	email := sa
	viaSA := provider.Source{Row: dbgen.CtDataSource{SourceID: "g2", Kind: "gcp_focus", Provider: "gcp"}, GCP: &dbgen.CtDataSourceGcp{ServiceAccountEmail: &email}}
	for range 2 {
		tok, err = a.Token(viaSA)(context.Background())
		if err != nil || tok.Value() != "customer-token" {
			t.Fatalf("impersonated: %q, %v", tok.Value(), err)
		}
	}
	if impersonated.Load() != 1 {
		t.Fatalf("impersonation calls = %d, want 1 (cached)", impersonated.Load())
	}
	bad := "not-an-email"
	viaSA.GCP.ServiceAccountEmail = &bad
	if _, err := a.Token(viaSA)(context.Background()); err == nil {
		t.Fatal("an invalid service account was impersonated")
	}
}
