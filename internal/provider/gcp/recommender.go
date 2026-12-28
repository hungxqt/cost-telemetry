package gcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Recommender reads cost recommendations of the projects of a source from
// the Recommender API. Locations come from the regions of the project's
// billing data: regional recommenders are read per region and zonal ones
// per zone of those regions. The identity needs the Recommender Viewer
// roles of the recommenders (for example roles/recommender.computeViewer).
type Recommender struct {
	Adapter Adapter
	// Regions returns the regions of a project in the source's billing
	// data; set by the wiring from the mart.
	Regions func(ctx context.Context, src provider.Source, project string) ([]string, error)
	// MaxCalls bounds the API calls of one run; default 200.
	MaxCalls int
	Endpoint string // https://recommender.googleapis.com unless overridden in tests
}

// FindingSource implements optimize.Recommender.
func (Recommender) FindingSource() string { return "gcp_recommender" }

// Cost recommenders and their location scope.
var recommenders = []struct {
	id    string
	zonal bool
	kind  string
}{
	{"google.compute.instance.MachineTypeRecommender", true, "Rightsize"},
	{"google.compute.instance.IdleResourceRecommender", true, "Stop"},
	{"google.compute.disk.IdleResourceRecommender", true, "Delete"},
	{"google.compute.address.IdleResourceRecommender", false, "Delete"},
	{"google.compute.commitment.UsageCommitmentRecommender", false, "PurchaseCommitments"},
}

var (
	projectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	regionPattern    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
)

type recResponse struct {
	Recommendations []struct {
		Name               string `json:"name"`
		Description        string `json:"description"`
		RecommenderSubtype string `json:"recommenderSubtype"`
		LastRefreshTime    string `json:"lastRefreshTime"`
		PrimaryImpact      struct {
			Category       string `json:"category"`
			CostProjection struct {
				Cost struct {
					CurrencyCode string `json:"currencyCode"`
					Units        string `json:"units"`
					Nanos        int64  `json:"nanos"`
				} `json:"cost"`
				Duration string `json:"duration"`
			} `json:"costProjection"`
		} `json:"primaryImpact"`
		Content struct {
			Overview map[string]any `json:"overview"`
		} `json:"content"`
	} `json:"recommendations"`
	NextPageToken string `json:"nextPageToken"`
}

// Money converts a google.type.Money (units and nanos) to an exact decimal.
func Money(units string, nanos int64) (money.Decimal, error) {
	if units == "" {
		units = "0"
	}
	u, ok := new(big.Int).SetString(units, 10)
	if !ok {
		return money.Decimal{}, fmt.Errorf("gcp: invalid units %q", units)
	}
	if nanos <= -1e9 || nanos >= 1e9 {
		return money.Decimal{}, fmt.Errorf("gcp: invalid nanos %d", nanos)
	}
	whole, err := money.Parse(u.String())
	if err != nil {
		return money.Decimal{}, err
	}
	frac, err := money.Parse(strconv.FormatInt(nanos, 10))
	if err != nil {
		return money.Decimal{}, err
	}
	frac, err = frac.Div(money.FromInt(1_000_000_000), 9, money.HalfEven)
	if err != nil {
		return money.Decimal{}, err
	}
	return whole.Add(frac), nil
}

// monthly scales a cost projection of duration ("2592000s") to 30 days.
func monthly(amount money.Decimal, duration string) money.Decimal {
	secs, err := strconv.ParseInt(strings.TrimSuffix(duration, "s"), 10, 64)
	if err != nil || secs <= 0 || secs == 2592000 {
		return amount
	}
	v, err := amount.Mul(money.FromInt(2592000)).Div(money.FromInt(secs), 10, money.HalfEven)
	if err != nil {
		return amount
	}
	return v
}

// Recommendations implements optimize.Recommender.
func (r Recommender) Recommendations(ctx context.Context, src provider.Source, projects []string) ([]optimize.Recommendation, error) {
	if err := r.Adapter.config(src); err != nil {
		return nil, err
	}
	maxCalls := r.MaxCalls
	if maxCalls <= 0 {
		maxCalls = 200
	}
	endpoint := strings.TrimRight(r.Endpoint, "/")
	if endpoint == "" {
		endpoint = "https://recommender.googleapis.com"
	}
	token := r.Adapter.Token(src)
	calls := 0
	var out []optimize.Recommendation
	for _, project := range projects {
		if !projectIDPattern.MatchString(project) {
			continue
		}
		var regions []string
		if r.Regions != nil {
			var err error
			if regions, err = r.Regions(ctx, src, project); err != nil {
				return nil, err
			}
		}
		sort.Strings(regions)
		for _, rec := range recommenders {
			var locations []string
			for _, region := range regions {
				if !regionPattern.MatchString(region) {
					continue
				}
				if rec.zonal {
					for _, z := range []string{"a", "b", "c"} {
						locations = append(locations, region+"-"+z)
					}
				} else {
					locations = append(locations, region)
				}
			}
			for _, loc := range locations {
				if calls >= maxCalls {
					return out, nil
				}
				calls++
				recs, err := r.list(ctx, endpoint, token, project, loc, rec.id, rec.kind)
				if err != nil {
					if s, _ := provider.StatusOf(err); s == provider.StatusNotConfigured {
						continue // a zone that does not exist in this region
					}
					return nil, err
				}
				out = append(out, recs...)
			}
		}
	}
	return out, nil
}

func (r Recommender) list(ctx context.Context, endpoint string, token func(context.Context) (federation.Token, error), project, location, recommender, kind string) ([]optimize.Recommendation, error) {
	var out []optimize.Recommendation
	pageToken := ""
	for page := 0; page < 20; page++ {
		q := url.Values{"pageSize": {"500"}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		u := endpoint + "/v1/projects/" + url.PathEscape(project) + "/locations/" + url.PathEscape(location) +
			"/recommenders/" + url.PathEscape(recommender) + "/recommendations?" + q.Encode()
		var resp recResponse
		if err := getJSON(ctx, r.Adapter.HTTP, u, token, &resp); err != nil {
			return nil, err
		}
		for _, x := range resp.Recommendations {
			c := x.PrimaryImpact.CostProjection
			amount, err := Money(c.Cost.Units, c.Cost.Nanos)
			if err != nil || c.Cost.CurrencyCode == "" {
				continue
			}
			// A negative cost projection is a saving.
			saving := monthly(amount.Neg(), c.Duration)
			resource := ""
			if v, ok := x.Content.Overview["resource"].(string); ok {
				resource = v
			} else if v, ok := x.Content.Overview["resourceName"].(string); ok {
				resource = v
			}
			if resource == "" {
				resource = x.Name
			}
			rtype := ""
			if strings.Contains(resource, "compute.googleapis.com") && strings.Contains(resource, "/instances/") {
				rtype = optimize.GCPInstance
			}
			region := location
			if strings.Count(location, "-") == 2 {
				region = location[:strings.LastIndex(location, "-")]
			}
			rec := optimize.Recommendation{ID: x.Name, AccountID: project, Region: region, ResourceID: resource, ResourceType: rtype,
				ActionType: kind, CurrentSummary: x.Description, RecommendedSummary: x.RecommenderSubtype, Currency: c.Cost.CurrencyCode,
				MonthlySavings: saving, Origin: recommender, RestartNeeded: kind == "Rightsize" || kind == "Stop",
				RollbackPossible: kind != "Delete"}
			if t, err := time.Parse(time.RFC3339Nano, x.LastRefreshTime); err == nil {
				rec.RefreshedAt = &t
			}
			out = append(out, rec)
		}
		if resp.NextPageToken == "" {
			return out, nil
		}
		pageToken = resp.NextPageToken
	}
	return out, nil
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
		return provider.Wrap(provider.StatusUnavailable, "google_unreachable", err, "google api")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return provider.Wrap(provider.StatusUnavailable, "google_read", err, "google api")
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.UseNumber()
		return dec.Decode(out)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return provider.Errorf(provider.StatusPermissionDenied, "google_forbidden", "google api: access denied (%d): %s",
			resp.StatusCode, federation.Redact(string(body)))
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest:
		return provider.Errorf(provider.StatusNotConfigured, "google_not_found", "google api: %d", resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return provider.Errorf(provider.StatusUnavailable, "google_unavailable", "google api: %d", resp.StatusCode)
	}
	return provider.Errorf(provider.StatusFailed, "google_error", "google api: %d %s", resp.StatusCode, federation.Redact(string(body)))
}

// Monitoring reads the daily CPU utilization of Compute Engine instances
// from Cloud Monitoring, as percent, for the evidence of findings.
type Monitoring struct {
	Adapter  Adapter
	Endpoint string // https://monitoring.googleapis.com unless overridden in tests
}

// EvidenceSource implements optimize.MetricsReader.
func (Monitoring) EvidenceSource() string { return "cloud_monitoring" }

var instancePattern = regexp.MustCompile(`^//compute\.googleapis\.com/projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/zones/[a-z0-9-]+/instances/([a-z0-9-]{1,63})$`)

type tsResponse struct {
	TimeSeries []struct {
		Points []struct {
			Value struct {
				DoubleValue *json.Number `json:"doubleValue"`
			} `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
}

// Daily implements optimize.MetricsReader.
func (m Monitoring) Daily(ctx context.Context, src provider.Source, f dbgen.CtFinding, start, end time.Time) (map[string]optimize.Stats, []optimize.MetricProof, error) {
	match := instancePattern.FindStringSubmatch(f.ResourceID)
	if f.ResourceType != optimize.GCPInstance || match == nil {
		return nil, nil, nil
	}
	if err := m.Adapter.config(src); err != nil {
		return nil, nil, err
	}
	endpoint := strings.TrimRight(m.Endpoint, "/")
	if endpoint == "" {
		endpoint = "https://monitoring.googleapis.com"
	}
	project, instance := match[1], match[2]
	stats := map[string]optimize.Stats{}
	proofs := []optimize.MetricProof{}
	for _, agg := range []struct{ key, aligner string }{{"CPUPercent:Average", "ALIGN_MEAN"}, {"CPUPercent:Maximum", "ALIGN_MAX"}} {
		q := url.Values{
			"filter":                       {`metric.type="compute.googleapis.com/instance/cpu/utilization" AND metric.labels.instance_name="` + instance + `"`},
			"interval.startTime":           {start.UTC().Format(time.RFC3339)},
			"interval.endTime":             {end.UTC().Format(time.RFC3339)},
			"aggregation.alignmentPeriod":  {"86400s"},
			"aggregation.perSeriesAligner": {agg.aligner},
		}
		var resp tsResponse
		if err := getJSON(ctx, m.Adapter.HTTP, endpoint+"/v3/projects/"+url.PathEscape(project)+"/timeSeries?"+q.Encode(), m.Adapter.Token(src), &resp); err != nil {
			return nil, nil, err
		}
		var values []money.Decimal
		for _, ts := range resp.TimeSeries {
			for _, p := range ts.Points {
				if p.Value.DoubleValue == nil {
					continue
				}
				if v, err := money.Parse(p.Value.DoubleValue.String()); err == nil {
					values = append(values, v.Mul(money.FromInt(100)).Round(4, money.HalfEven)) // fraction to percent
				}
			}
		}
		s := optimize.Summarize(values)
		stats[agg.key] = s
		proofs = append(proofs, optimize.MetricProof{Query: optimize.Query{Namespace: "compute.googleapis.com",
			Metric: "instance/cpu/utilization", Stat: strings.TrimPrefix(agg.key, "CPUPercent:"),
			Dimensions: map[string]string{"instance_name": instance, "project": project}},
			Points: s.Points, Avg: s.Avg, Max: s.Max, Sum: s.Sum})
	}
	return stats, proofs, nil
}
