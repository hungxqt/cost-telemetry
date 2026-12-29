package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/azureid"
	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/devdata"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

func token(context.Context) (federation.Token, error) {
	return federation.NewToken("test-token", time.Now().Add(time.Hour)), nil
}

func TestBlobStoreListsPagesAndMapsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("x-ms-version") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/costs" && r.URL.Query().Get("comp") == "list":
			if r.URL.Query().Get("prefix") != "focus/demo/" {
				t.Errorf("prefix = %q", r.URL.Query().Get("prefix"))
			}
			if r.URL.Query().Get("marker") == "" {
				_, _ = io.WriteString(w, `<?xml version="1.0"?><EnumerationResults><Blobs>
<Blob><Name>focus/demo/20261201-20261231/run-1/manifest.json</Name><Properties><Content-Length>10</Content-Length></Properties></Blob>
<Blob><Name>other/x.csv</Name><Properties><Content-Length>1</Content-Length></Properties></Blob>
</Blobs><NextMarker>m2</NextMarker></EnumerationResults>`)
				return
			}
			_, _ = io.WriteString(w, `<?xml version="1.0"?><EnumerationResults><Blobs>
<Blob><Name>focus/demo/20261201-20261231/run-1/part_0_0001.parquet</Name><Properties><Content-Length>42</Content-Length></Properties></Blob>
</Blobs><NextMarker/></EnumerationResults>`)
		case r.URL.Path == "/costs/focus/demo/20261201-20261231/run-1/manifest.json":
			_, _ = io.WriteString(w, `{"ok":true}`)
		case r.URL.Path == "/costs/focus/demo/forbidden.json":
			w.Header().Set("x-ms-error-code", "AuthorizationPermissionMismatch")
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s := newBlobStore(srv.URL, "costs", "focus/demo", token, srv.Client())
	objs, err := s.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].Key != "20261201-20261231/run-1/manifest.json" || objs[1].Size != 42 {
		t.Errorf("objects = %+v", objs)
	}
	rc, err := s.Get(context.Background(), "20261201-20261231/run-1/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != `{"ok":true}` {
		t.Errorf("body = %s", b)
	}
	_, err = s.Get(context.Background(), "forbidden.json")
	if st, _ := provider.StatusOf(err); st != provider.StatusPermissionDenied {
		t.Errorf("403: %v", err)
	}
	if _, err := s.Get(context.Background(), "missing.json"); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	if _, err := s.Get(context.Background(), "../escape"); err == nil {
		t.Error("a key with .. must be rejected")
	}
	if err := s.Put(context.Background(), "x", nil, 0); err == nil {
		t.Error("the customer's container must never be written")
	}
}

func writeExport(t *testing.T, opt func(*devdata.FOCUSOptions)) (string, []devdata.FOCUSSummary) {
	t.Helper()
	dir := t.TempDir()
	o := devdata.FOCUSOptions{Dir: dir, RootPath: "focus", ExportName: "demo", Months: 2,
		Until: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), BillingAccountID: "ba:bp", Currency: "EUR",
		SubAccounts: []devdata.FOCUSSubAccount{{ID: "sub-1", Name: "one"}}, Seed: 3}
	if opt != nil {
		opt(&o)
	}
	sum, err := devdata.WriteAzureFOCUS(o)
	if err != nil {
		t.Fatal(err)
	}
	return dir, sum
}

func localSource(dir string) provider.Source {
	return provider.Source{Row: dbgen.CtDataSource{SourceID: "az", Kind: "azure_focus", Provider: "azure", ExportUri: blob.FileURI(dir)},
		Azure: &dbgen.CtDataSourceAzure{RootPath: "focus", ExportName: "demo"}}
}

func TestExportPicksTheLatestCompleteRun(t *testing.T) {
	dir, sum := writeExport(t, nil)
	coll, err := Adapter{AllowFileSources: true}.Collector(context.Background(), localSource(dir))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := coll.Deliveries(context.Background(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 {
		t.Fatalf("deliveries = %d", len(ds))
	}
	for i, d := range ds {
		if d.ID != sum[i].Delivery || d.SchemaVersion != provider.SchemaAzureFOCUS10r2 || d.Format != provider.FormatParquet ||
			d.SourceRows == nil || *d.SourceRows != sum[i].Rows {
			t.Errorf("delivery %d = %+v, want run %s with %d rows", i, d, sum[i].Delivery, sum[i].Rows)
		}
	}
	files, err := coll.Fetch(context.Background(), ds[1], t.TempDir())
	if err != nil || len(files) != 1 || files[0].Bytes == 0 {
		t.Fatalf("fetch = %+v, %v", files, err)
	}

	// The newest run without its data file is still being written: the
	// previous complete run is used instead.
	dir2, _ := writeExport(t, func(o *devdata.FOCUSOptions) { o.IncompleteLast = true })
	coll2, _ := Adapter{AllowFileSources: true}.Collector(context.Background(), localSource(dir2))
	ds2, err := coll2.Deliveries(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if ds2[1].ID == sum[1].Delivery {
		t.Error("an incomplete run was chosen")
	}
	if ds2[1].SourceRows == nil || *ds2[1].SourceRows >= sum[1].Rows {
		t.Errorf("expected the older, smaller run of December, got %+v", ds2[1])
	}
}

func TestManifestCannotPointOutsideTheExport(t *testing.T) {
	e := Export{Prefix: "focus/demo"}
	for _, bad := range []string{"other/run/part.parquet", "focus/demo/../secret.parquet", "focus/demo/run/script.sh", "focus/demoX/run/p.parquet"} {
		if _, err := e.blobKey(bad); err == nil {
			t.Errorf("blobKey(%q) accepted", bad)
		}
	}
	if k, err := e.blobKey(" focus/demo/ 2026/run-1/part0.csv"); err != nil || k != "2026/run-1/part0.csv" {
		t.Errorf("manifest example blob name: %q, %v", k, err)
	}
}

func TestManifestRejectsOtherDatasetsAndFormats(t *testing.T) {
	dir, _ := writeExport(t, nil)
	var manifest string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, _ error) error {
		if info != nil && info.Name() == "manifest.json" && manifest == "" {
			manifest = p
		}
		return nil
	})
	raw, _ := os.ReadFile(manifest)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["exportConfig"].(map[string]any)["type"] = "ActualCost"
	b, _ := json.Marshal(m)
	if err := os.WriteFile(manifest, b, 0o600); err != nil {
		t.Fatal(err)
	}
	coll, _ := Adapter{AllowFileSources: true}.Collector(context.Background(), localSource(dir))
	_, err := coll.Deliveries(context.Background(), time.Time{})
	if st, _ := provider.StatusOf(err); st != provider.StatusSchema {
		t.Errorf("an ActualCost export must be refused as a schema problem, got %v", err)
	}
	var mf Manifest
	mf.DeliveryConfig.FileFormat, mf.DeliveryConfig.CompressionMode = "Csv", "Gzip"
	if f, err := mf.Format(); err != nil || f != provider.FormatCSVGzip {
		t.Errorf("csv gzip = %q, %v", f, err)
	}
	mf.DeliveryConfig.FileFormat = "Json"
	if _, err := mf.Format(); err == nil {
		t.Error("an unknown format must be refused")
	}
}

func TestLocalSourcesNeedPermission(t *testing.T) {
	_, err := Adapter{}.Collector(context.Background(), localSource(t.TempDir()))
	if st, _ := provider.StatusOf(err); st != provider.StatusPolicyBlocked {
		t.Errorf("file source outside local: %v", err)
	}
	src := localSource("x")
	src.Azure = nil
	if _, err := (Adapter{AllowFileSources: true}).Collector(context.Background(), src); err == nil {
		t.Error("a source without configuration must fail")
	}
}

func TestCostQueryReadsExactAmountsAndRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/subscriptions/s1/providers/Microsoft.CostManagement/query") ||
			r.URL.Query().Get("api-version") != queryAPIVersion {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["type"] != "ActualCost" || body["timeframe"] != "Custom" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) == 1 {
			w.Header().Set("x-ms-ratelimit-microsoft.costmanagement-qpu-retry-after", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"properties":{"columns":[{"name":"Cost","type":"Number"},{"name":"Currency","type":"String"}],
"rows":[[1234.5678901234567,"EUR"],[0.1,"USD"]]}}`)
	}))
	defer srv.Close()
	q := CostQuery{Endpoint: srv.URL, Scope: "/subscriptions/s1", Token: token, HTTP: srv.Client()}
	got, err := q.MonthlyTotals(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got["2026-11"]["EUR"].String() != "1234.5678901234567" || got["2026-11"]["USD"].String() != "0.1" {
		t.Errorf("totals = %v", got)
	}
	if b := q.Basis(); b.Assurance != provider.AssuranceProviderAPI {
		t.Errorf("basis = %+v", b)
	}
}

func TestCostQueryPermissionDenied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"error":{"code":"AuthorizationFailed","message":"no access"}}`)
	}))
	defer srv.Close()
	q := CostQuery{Endpoint: srv.URL, Scope: "/subscriptions/s1", Token: token, HTTP: srv.Client()}
	_, err := q.MonthlyTotals(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if st, _ := provider.StatusOf(err); st != provider.StatusPermissionDenied {
		t.Errorf("error = %v", err)
	}
}

func TestCellIdentityReadsOnlySourcesThatNameIt(t *testing.T) {
	const client = "11111111-2222-3333-4444-555555555555"
	const tenantID = "66666666-7777-8888-9999-000000000000"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("resource") != "https://storage.azure.com" || r.URL.Query().Get("client_id") != client {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"cell-token","expires_in":3600}`)
	}))
	defer srv.Close()
	id := &azureid.Source{ClientID: client, HTTP: srv.Client(), Lookup: func(k string) (string, bool) {
		return map[string]string{"IDENTITY_ENDPOINT": srv.URL, "IDENTITY_HEADER": "h"}[k], true
	}}
	a := Adapter{Identity: id, IdentityTenantID: tenantID}
	src := func(tenant, clientID string) provider.Source {
		return provider.Source{Row: dbgen.CtDataSource{SourceID: "az", Kind: "azure_focus", Provider: "azure"},
			Azure: &dbgen.CtDataSourceAzure{EntraTenantID: tenant, ClientID: clientID}}
	}
	tok, err := a.token(src(tenantID, strings.ToUpper(client)), federation.ScopeStorage)(context.Background())
	if err != nil || tok.Value() != "cell-token" {
		t.Fatalf("own identity: %q, %v", tok.Value(), err)
	}
	for name, s := range map[string]provider.Source{
		"other tenant":   src("aaaaaaaa-7777-8888-9999-000000000000", client),
		"other identity": src(tenantID, "bbbbbbbb-2222-3333-4444-555555555555"),
	} {
		_, err := a.token(s, federation.ScopeStorage)(context.Background())
		if status, _ := provider.StatusOf(err); status != provider.StatusNotConfigured || !strings.Contains(err.Error(), client) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
