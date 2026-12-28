package azure

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

const sub = "11111111-2222-4333-8444-555555555555"

func TestAdvisorRecommendations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/subscriptions/"+sub+"/providers/Microsoft.Advisor/recommendations") ||
			r.URL.Query().Get("$filter") != "Category eq 'Cost'" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"value":[{"id":"/subscriptions/`+sub+`/providers/Microsoft.Advisor/recommendations/r1",
"properties":{"category":"Cost","impactedField":"Microsoft.Compute/virtualMachines","impactedValue":"vm-1",
"lastUpdated":"2026-12-01T00:00:00Z","shortDescription":{"problem":"Underutilized VM","solution":"Right-size or shutdown underutilized virtual machines"},
"extendedProperties":{"annualSavingsAmount":"1200.12","savingsCurrency":"EUR","recommendationType":"SkuChange","targetSku":"Standard_B2s","region":"westeurope"},
"resourceMetadata":{"resourceId":"/subscriptions/`+sub+`/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm-1"}}}]}`)
	}))
	defer srv.Close()
	a := Advisor{Adapter: Adapter{ManagementEndpoint: srv.URL, HTTP: srv.Client()}}
	src := provider.Source{Row: dbgen.CtDataSource{SourceID: "az", Kind: "azure_focus", Provider: "azure"}, Azure: &dbgen.CtDataSourceAzure{}}
	a.Adapter.Entra = nil
	_, err := a.Recommendations(context.Background(), src, []string{sub})
	if s, _ := provider.StatusOf(err); s != provider.StatusNotConfigured {
		t.Fatalf("without federation: %v", err)
	}
	recs := []optimize.Recommendation{}
	rec, ok := toAdvisorRecommendation(sub, "id-1", "Microsoft.Compute/virtualMachines", "vm-1", "Underutilized VM",
		"Right-size or shutdown underutilized virtual machines", "2026-12-01T00:00:00Z", "/subscriptions/x/vm-1",
		map[string]any{"annualSavingsAmount": "1200.12", "savingsCurrency": "eur", "recommendationType": "SkuChange"})
	recs = append(recs, rec)
	if !ok || rec.ActionType != "Rightsize" || rec.Currency != "EUR" || rec.MonthlySavings.String() != "100.01" || rec.RefreshedAt == nil {
		t.Errorf("recommendation = %+v", recs)
	}
	ri, _ := toAdvisorRecommendation(sub, "id-2", "Microsoft.Subscriptions/subscriptions", sub, "Buy reserved instances",
		"Buy reserved instances to save money over pay-as-you-go costs", "", "", map[string]any{"savingsAmount": "50"})
	if ri.ActionType != "PurchaseReservedInstances" || optimize.CategoryOf(ri.ActionType, ri.ResourceType) != optimize.CategoryCommitment {
		t.Errorf("reservation recommendation = %+v", ri)
	}
}

func TestMonitorParsesExactCPU(t *testing.T) {
	vm := "/subscriptions/" + sub + "/resourceGroups/rg-1/providers/Microsoft.Compute/virtualMachines/vm-1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != vm+"/providers/Microsoft.Insights/metrics" || r.URL.Query().Get("metricnames") != "Percentage CPU" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"value":[{"name":{"value":"Percentage CPU"},"timeseries":[{"data":[
{"average":1.5,"maximum":3.25},{"average":2.5,"maximum":4},{"average":1,"maximum":2},{"average":1,"maximum":2},
{"average":1,"maximum":2},{"average":1,"maximum":2},{"average":1,"maximum":2}]}]}]}`)
	}))
	defer srv.Close()
	m := Monitor{Adapter: Adapter{ManagementEndpoint: srv.URL, HTTP: srv.Client(), Entra: nil}}
	src := provider.Source{Row: dbgen.CtDataSource{SourceID: "az", Kind: "azure_focus", Provider: "azure"}, Azure: &dbgen.CtDataSourceAzure{}}
	if st, _, err := m.Daily(context.Background(), src, dbgen.CtFinding{ResourceType: "Other", ResourceID: vm}, time.Now(), time.Now()); st != nil || err != nil {
		t.Error("a resource type without a rule must be skipped")
	}
	_, _, err := m.Daily(context.Background(), src, dbgen.CtFinding{ResourceType: optimize.AzureVirtualMachine, ResourceID: vm}, time.Now().AddDate(0, 0, -7), time.Now())
	if s, _ := provider.StatusOf(err); s != provider.StatusNotConfigured {
		t.Errorf("without federation: %v", err)
	}
	stats := map[string]optimize.Stats{"CPUPercent:Average": optimize.Summarize(nil)}
	if optimize.Classify(optimize.AzureVirtualMachine, stats) != optimize.Unknown {
		t.Error("too few points must be unknown")
	}
}
