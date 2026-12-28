package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// API versions of Azure Resource Manager endpoints.
const (
	advisorAPIVersion = "2023-01-01"
	metricsAPIVersion = "2023-10-01"
)

var subscriptionPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Advisor reads the Cost recommendations of Azure Advisor for the
// subscriptions of a source. The identity needs the Reader role (or a role
// with Microsoft.Advisor/recommendations/read) on those subscriptions.
type Advisor struct {
	Adapter Adapter
	// MaxSubscriptions bounds the API calls of one run; default 50.
	MaxSubscriptions int
}

// FindingSource implements optimize.Recommender.
func (Advisor) FindingSource() string { return "azure_advisor" }

func (a Advisor) management() string {
	if a.Adapter.ManagementEndpoint != "" {
		return strings.TrimRight(a.Adapter.ManagementEndpoint, "/")
	}
	return "https://management.azure.com"
}

type advisorResponse struct {
	Value []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Properties struct {
			Category         string `json:"category"`
			Impact           string `json:"impact"`
			ImpactedField    string `json:"impactedField"`
			ImpactedValue    string `json:"impactedValue"`
			LastUpdated      string `json:"lastUpdated"`
			ShortDescription struct {
				Problem  string `json:"problem"`
				Solution string `json:"solution"`
			} `json:"shortDescription"`
			ExtendedProperties map[string]any `json:"extendedProperties"`
			ResourceMetadata   struct {
				ResourceID string `json:"resourceId"`
			} `json:"resourceMetadata"`
		} `json:"properties"`
	} `json:"value"`
	NextLink string `json:"nextLink"`
}

// Recommendations implements optimize.Recommender.
func (a Advisor) Recommendations(ctx context.Context, src provider.Source, accounts []string) ([]optimize.Recommendation, error) {
	if err := a.Adapter.config(src); err != nil {
		return nil, err
	}
	limit := a.MaxSubscriptions
	if limit <= 0 {
		limit = 50
	}
	token := a.Adapter.ManagementToken(src)
	var out []optimize.Recommendation
	for i, sub := range accounts {
		if i >= limit {
			break
		}
		if !subscriptionPattern.MatchString(sub) {
			continue // billing data can have rows without a subscription
		}
		q := url.Values{"api-version": {advisorAPIVersion}, "$filter": {"Category eq 'Cost'"}}
		next := a.management() + "/subscriptions/" + strings.ToLower(sub) + "/providers/Microsoft.Advisor/recommendations?" + q.Encode()
		for page := 0; page < 20 && next != ""; page++ {
			if !strings.HasPrefix(next, a.management()+"/") {
				return nil, fmt.Errorf("azure advisor: next link leaves the management endpoint")
			}
			var resp advisorResponse
			if err := getJSON(ctx, a.Adapter.HTTP, next, token, &resp); err != nil {
				return nil, err
			}
			for _, r := range resp.Value {
				if rec, ok := toAdvisorRecommendation(sub, r.ID, r.Properties.ImpactedField, r.Properties.ImpactedValue,
					r.Properties.ShortDescription.Problem, r.Properties.ShortDescription.Solution, r.Properties.LastUpdated,
					r.Properties.ResourceMetadata.ResourceID, r.Properties.ExtendedProperties); ok {
					out = append(out, rec)
				}
			}
			next = resp.NextLink
		}
	}
	return out, nil
}

func str(m map[string]any, k string) string {
	if v, ok := m[k]; ok {
		switch x := v.(type) {
		case string:
			return x
		case json.Number:
			return x.String()
		}
	}
	return ""
}

// toAdvisorRecommendation maps one Advisor recommendation. Advisor reports
// the yearly saving (annualSavingsAmount) in savingsCurrency; the monthly
// saving is a twelfth of it, as an exact decimal. A recommendation without
// a saving amount is kept with zero savings.
func toAdvisorRecommendation(sub, id, field, value, problem, solution, updated, resourceID string, ext map[string]any) (optimize.Recommendation, bool) {
	if id == "" {
		return optimize.Recommendation{}, false
	}
	currency := strings.ToUpper(str(ext, "savingsCurrency"))
	if len(currency) != 3 {
		currency = "USD"
	}
	var monthly money.Decimal
	if s := str(ext, "annualSavingsAmount"); s != "" {
		if annual, err := money.Parse(s); err == nil {
			monthly, _ = annual.Div(money.FromInt(12), 10, money.HalfEven)
		}
	} else if s := str(ext, "savingsAmount"); s != "" {
		if v, err := money.Parse(s); err == nil {
			monthly = v
		}
	}
	action := "Other"
	switch strings.ToLower(str(ext, "recommendationType")) {
	case "shutdown":
		action = "Stop"
	case "skuchange", "resize":
		action = "Rightsize"
	}
	lower := strings.ToLower(solution)
	switch {
	case strings.Contains(lower, "reserved instance") || strings.Contains(lower, "reservation"):
		action = "PurchaseReservedInstances"
	case strings.Contains(lower, "savings plan"):
		action = "PurchaseSavingsPlans"
	case action == "Other" && (strings.Contains(lower, "delete") || strings.Contains(lower, "unattached")):
		action = "Delete"
	case action == "Other" && (strings.Contains(lower, "right-size") || strings.Contains(lower, "resize")):
		action = "Rightsize"
	}
	if resourceID == "" {
		resourceID = id
	}
	rec := optimize.Recommendation{ID: id, AccountID: strings.ToLower(sub), Region: strings.ToLower(str(ext, "region")),
		ResourceID: resourceID, ResourceType: field, ActionType: action, CurrentSummary: problem, RecommendedSummary: solution,
		RecommendedResourceType: str(ext, "targetSku"), Currency: currency, MonthlySavings: monthly, Origin: "AzureAdvisor",
		RestartNeeded: action == "Rightsize" || action == "Stop", RollbackPossible: action != "Delete"}
	if value != "" && rec.CurrentSummary != "" {
		rec.CurrentSummary = value + ": " + rec.CurrentSummary
	}
	if t, err := time.Parse(time.RFC3339Nano, updated); err == nil {
		rec.RefreshedAt = &t
	}
	return rec, true
}

func getJSON(ctx context.Context, client *http.Client, rawURL string, token func(context.Context) (federation.Token, error), out any) error {
	tok, err := token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Value())
	if client == nil {
		client = federation.NewHTTPClient(60 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return provider.Wrap(provider.StatusUnavailable, "arm_unreachable", err, "azure resource manager")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return provider.Wrap(provider.StatusUnavailable, "arm_read", err, "azure resource manager")
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.UseNumber()
		return dec.Decode(out)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return provider.Errorf(provider.StatusPermissionDenied, "arm_forbidden", "azure resource manager: access denied (%d): %s",
			resp.StatusCode, federation.Redact(string(body)))
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return provider.Errorf(provider.StatusUnavailable, "arm_unavailable", "azure resource manager: %d", resp.StatusCode)
	}
	return provider.Errorf(provider.StatusFailed, "arm_error", "azure resource manager: %d %s", resp.StatusCode, federation.Redact(string(body)))
}

// Monitor reads the daily CPU of Azure virtual machines from Azure Monitor
// platform metrics, for the evidence of rightsizing and stop findings.
type Monitor struct{ Adapter Adapter }

// EvidenceSource implements optimize.MetricsReader.
func (Monitor) EvidenceSource() string { return "azure_monitor" }

var vmResourcePattern = regexp.MustCompile(`(?i)^/subscriptions/[0-9a-f-]{36}/resourceGroups/[A-Za-z0-9._()-]{1,90}/providers/Microsoft\.Compute/virtualMachines/[A-Za-z0-9._-]{1,64}$`)

type metricsResponse struct {
	Value []struct {
		Name struct {
			Value string `json:"value"`
		} `json:"name"`
		Timeseries []struct {
			Data []struct {
				Average *json.Number `json:"average"`
				Maximum *json.Number `json:"maximum"`
			} `json:"data"`
		} `json:"timeseries"`
	} `json:"value"`
}

// Daily implements optimize.MetricsReader.
func (m Monitor) Daily(ctx context.Context, src provider.Source, f dbgen.CtFinding, start, end time.Time) (map[string]optimize.Stats, []optimize.MetricProof, error) {
	if f.ResourceType != optimize.AzureVirtualMachine || !vmResourcePattern.MatchString(f.ResourceID) {
		return nil, nil, nil
	}
	if err := m.Adapter.config(src); err != nil {
		return nil, nil, err
	}
	base := "https://management.azure.com"
	if m.Adapter.ManagementEndpoint != "" {
		base = strings.TrimRight(m.Adapter.ManagementEndpoint, "/")
	}
	q := url.Values{"api-version": {metricsAPIVersion}, "metricnames": {"Percentage CPU"}, "aggregation": {"Average,Maximum"},
		"interval": {"P1D"}, "timespan": {start.UTC().Format(time.RFC3339) + "/" + end.UTC().Format(time.RFC3339)}}
	var resp metricsResponse
	if err := getJSON(ctx, m.Adapter.HTTP, base+f.ResourceID+"/providers/Microsoft.Insights/metrics?"+q.Encode(),
		m.Adapter.ManagementToken(src), &resp); err != nil {
		return nil, nil, err
	}
	var avg, mx []money.Decimal
	for _, v := range resp.Value {
		for _, ts := range v.Timeseries {
			for _, d := range ts.Data {
				if d.Average != nil {
					if x, err := money.Parse(d.Average.String()); err == nil {
						avg = append(avg, x)
					}
				}
				if d.Maximum != nil {
					if x, err := money.Parse(d.Maximum.String()); err == nil {
						mx = append(mx, x)
					}
				}
			}
		}
	}
	stats := map[string]optimize.Stats{"CPUPercent:Average": optimize.Summarize(avg), "CPUPercent:Maximum": optimize.Summarize(mx)}
	proofs := []optimize.MetricProof{}
	for _, k := range []string{"CPUPercent:Average", "CPUPercent:Maximum"} {
		s := stats[k]
		stat := strings.TrimPrefix(k, "CPUPercent:")
		proofs = append(proofs, optimize.MetricProof{Query: optimize.Query{Namespace: "Microsoft.Compute/virtualMachines",
			Metric: "Percentage CPU", Stat: stat, Dimensions: map[string]string{"resourceId": f.ResourceID}},
			Points: s.Points, Avg: s.Avg, Max: s.Max, Sum: s.Sum})
	}
	return stats, proofs, nil
}
