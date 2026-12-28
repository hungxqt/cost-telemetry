package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// queryAPIVersion is the Cost Management Query API version.
const queryAPIVersion = "2025-03-01"

// CostQuery reconciles a source with the Cost Management Query API: the
// ActualCost of the export's billing scope for each calendar month, by
// charge date. It is a provider API separate from the export files, so it
// detects missing or truncated deliveries and normalisation errors; it is
// not independent of Microsoft's billing data.
type CostQuery struct {
	Endpoint string // https://management.azure.com unless overridden in tests
	Scope    string // resource ID of the billing scope
	Token    func(ctx context.Context) (federation.Token, error)
	HTTP     *http.Client
	Retries  int // throttling retries; default 3
}

// Name implements cost.Reference.
func (CostQuery) Name() string { return "azure_cost_query" }

// Basis implements cost.Reference.
func (CostQuery) Basis() cost.Basis {
	return cost.Basis{Assurance: provider.AssuranceProviderAPI, Period: cost.PeriodCharge, Cost: cost.CostBilled,
		ToleranceRatio: cost.DefaultTolerance}
}

type queryResponse struct {
	Properties struct {
		NextLink string `json:"nextLink"`
		Columns  []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
		Rows [][]json.RawMessage `json:"rows"`
	} `json:"properties"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// MonthlyTotals implements cost.Reference: one query per month, so that a
// month is never split by the API's own time grouping.
func (c CostQuery) MonthlyTotals(ctx context.Context, from, to time.Time) (map[string]map[string]money.Decimal, error) {
	out := map[string]map[string]money.Decimal{}
	for m := from; m.Before(to); m = m.AddDate(0, 1, 0) {
		end := m.AddDate(0, 1, 0).Add(-time.Second)
		totals, err := c.month(ctx, m, end)
		if err != nil {
			return nil, err
		}
		if len(totals) > 0 {
			out[m.Format("2006-01")] = totals
		}
	}
	return out, nil
}

func (c CostQuery) month(ctx context.Context, start, end time.Time) (map[string]money.Decimal, error) {
	body, _ := json.Marshal(map[string]any{
		"type":       "ActualCost",
		"timeframe":  "Custom",
		"timePeriod": map[string]string{"from": start.Format(time.RFC3339), "to": end.Format(time.RFC3339)},
		"dataset": map[string]any{
			"granularity": "None",
			// The response carries a Currency column with one row per currency.
			"aggregation": map[string]any{"totalCost": map[string]string{"name": "Cost", "function": "Sum"}},
		},
	})
	endpoint := c.Endpoint
	if endpoint == "" {
		endpoint = "https://management.azure.com"
	}
	next := strings.TrimRight(endpoint, "/") + c.Scope + "/providers/Microsoft.CostManagement/query?api-version=" + url.QueryEscape(queryAPIVersion)
	totals := map[string]money.Decimal{}
	for page := 0; page < 20 && next != ""; page++ {
		if !strings.HasPrefix(next, strings.TrimRight(endpoint, "/")+"/") {
			return nil, fmt.Errorf("azure query: next link %q leaves the management endpoint", next)
		}
		resp, err := c.post(ctx, next, body)
		if err != nil {
			return nil, err
		}
		cost, currency := -1, -1
		for i, col := range resp.Properties.Columns {
			switch strings.ToLower(col.Name) {
			case "cost", "pretaxcost", "totalcost":
				cost = i
			case "currency", "billingcurrency", "billingcurrencycode":
				currency = i
			}
		}
		if cost < 0 || currency < 0 {
			return nil, fmt.Errorf("azure query: the response has no cost or currency column")
		}
		for _, row := range resp.Properties.Rows {
			if len(row) <= max(cost, currency) {
				continue
			}
			amount, err := decimalOf(row[cost])
			if err != nil {
				return nil, fmt.Errorf("azure query: %w", err)
			}
			var cur string
			if err := json.Unmarshal(row[currency], &cur); err != nil || len(cur) != 3 {
				return nil, fmt.Errorf("azure query: invalid currency %s", row[currency])
			}
			totals[strings.ToUpper(cur)] = totals[strings.ToUpper(cur)].Add(amount)
		}
		next = resp.Properties.NextLink
	}
	return totals, nil
}

// decimalOf reads a JSON number as an exact decimal of its text: the API
// writes amounts as JSON numbers, which must not go through float64.
func decimalOf(raw json.RawMessage) (money.Decimal, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return money.Decimal{}, err
	}
	switch n := v.(type) {
	case json.Number:
		return money.Parse(n.String())
	case string:
		return money.Parse(n)
	}
	return money.Decimal{}, fmt.Errorf("amount %s is not a number", raw)
}

func (c CostQuery) post(ctx context.Context, rawURL string, body []byte) (queryResponse, error) {
	retries := c.Retries
	if retries <= 0 {
		retries = 3
	}
	client := c.HTTP
	if client == nil {
		client = federation.NewHTTPClient(60 * time.Second)
	}
	for attempt := 0; ; attempt++ {
		tok, err := c.Token(ctx)
		if err != nil {
			return queryResponse{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if err != nil {
			return queryResponse{}, err
		}
		req.Header.Set("Authorization", "Bearer "+tok.Value())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return queryResponse{}, provider.Wrap(provider.StatusUnavailable, "query_unreachable", err, "azure query")
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		_ = resp.Body.Close()
		if err != nil {
			return queryResponse{}, provider.Wrap(provider.StatusUnavailable, "query_read", err, "azure query")
		}
		var qr queryResponse
		_ = json.Unmarshal(b, &qr)
		switch {
		case resp.StatusCode == http.StatusOK:
			return qr, nil
		case (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < retries:
			wait := retryAfter(resp.Header)
			if err := sleepCtx(ctx, wait); err != nil {
				return queryResponse{}, err
			}
			continue
		}
		msg := ""
		if qr.Error != nil {
			msg = qr.Error.Code + ": " + qr.Error.Message
		}
		msg = federation.Redact(msg)
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return queryResponse{}, provider.Errorf(provider.StatusPermissionDenied, "query_forbidden",
				"azure query: access denied (%s); grant Cost Management Reader on the billing scope, or turn reconciliation off", msg)
		case http.StatusTooManyRequests:
			return queryResponse{}, provider.Errorf(provider.StatusUnavailable, "query_throttled", "azure query: throttled: %s", msg)
		case http.StatusBadRequest, http.StatusNotFound:
			return queryResponse{}, provider.Errorf(provider.StatusNotConfigured, "query_scope", "azure query: %d %s", resp.StatusCode, msg)
		}
		return queryResponse{}, provider.Errorf(provider.StatusUnavailable, "query_error", "azure query: %d %s", resp.StatusCode, msg)
	}
}

// retryAfter reads the Cost Management retry headers; default 5 seconds,
// at most 60.
func retryAfter(h http.Header) time.Duration {
	for _, k := range []string{"x-ms-ratelimit-microsoft.costmanagement-qpu-retry-after",
		"x-ms-ratelimit-microsoft.costmanagement-entity-retry-after",
		"x-ms-ratelimit-microsoft.costmanagement-tenant-retry-after", "Retry-After"} {
		if v := h.Get(k); v != "" {
			if d, err := time.ParseDuration(strings.TrimSpace(v) + "s"); err == nil && d > 0 {
				return min(d, time.Minute)
			}
		}
	}
	return 5 * time.Second
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
