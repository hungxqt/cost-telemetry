package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/cost"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/semantic"
	"github.com/hungxqt/cost-telemetry/internal/sources"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// ToolContext is who a tool runs for. The tenant comes from the job and the
// permissions from the asker's session, never from the model.
type ToolContext struct {
	Tenant      tenancy.ID
	Permissions map[rbac.Permission]bool
	Now         time.Time
}

// Tool is a read-only function the model may call.
type Tool struct {
	Name        string
	Description string
	Permission  rbac.Permission
	Schema      map[string]any // JSON schema of the input
	Run         func(ctx context.Context, tc ToolContext, input json.RawMessage) (any, error)
}

// Toolbox holds the tools offered to the model.
type Toolbox struct {
	order []string
	tools map[string]Tool
}

// Add registers a tool.
func (b *Toolbox) Add(t Tool) {
	if b.tools == nil {
		b.tools = map[string]Tool{}
	}
	if _, ok := b.tools[t.Name]; !ok {
		b.order = append(b.order, t.Name)
	}
	b.tools[t.Name] = t
}

// Tools returns the tools in registration order.
func (b *Toolbox) Tools() []Tool {
	out := make([]Tool, 0, len(b.order))
	for _, n := range b.order {
		out = append(out, b.tools[n])
	}
	return out
}

// ErrToolDenied is returned when the asker lacks a tool's permission.
var ErrToolDenied = errors.New("you do not have permission to read this data")

// Call runs a tool by name for tc.
func (b *Toolbox) Call(ctx context.Context, tc ToolContext, name string, input json.RawMessage) (any, error) {
	t, ok := b.tools[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	if !tc.Permissions[t.Permission] {
		return nil, ErrToolDenied
	}
	return t.Run(ctx, tc, input)
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("invalid input: %w", err)
	}
	return v, nil
}

func date(s string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a date YYYY-MM-DD", s)
	}
	return t, nil
}

func r2(d money.Decimal) money.Decimal { return d.Round(2, money.HalfEven) }

var (
	strSchema  = map[string]any{"type": "string"}
	dateSchema = map[string]any{"type": "string", "description": "YYYY-MM-DD"}
	metricEnum = map[string]any{"type": "string", "enum": []string{"billed_cost", "effective_cost", "list_cost"},
		"description": "billed_cost (invoice, default), effective_cost (amortized), list_cost (on-demand price)"}
	filtersSchema = map[string]any{"type": "array", "maxItems": 5, "items": map[string]any{"type": "object",
		"properties": map[string]any{"dimension": strSchema, "values": map[string]any{"type": "array", "items": strSchema, "maxItems": 50}},
		"required":   []string{"dimension", "values"}}}
)

func object(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// Services are the read services behind the tools.
type Services struct {
	Cost      *cost.Service
	Anomalies *anomaly.Service
	Budgets   *budget.Service
	Findings  *optimize.Service
	Sources   *sources.Service // data provider status; nil hides data_status
}

type costQueryInput struct {
	Metric      string            `json:"metric"`
	Start       string            `json:"start"`
	End         string            `json:"end"`
	Granularity string            `json:"granularity"`
	GroupBy     []string          `json:"group_by"`
	Filters     []semantic.Filter `json:"filters"`
	Limit       int               `json:"limit"`
}

type comparison struct {
	Key           []string       `json:"key,omitempty"`
	Currency      string         `json:"currency"`
	First         money.Decimal  `json:"first_period_total"`
	Second        money.Decimal  `json:"second_period_total"`
	Difference    money.Decimal  `json:"difference"`
	ChangePercent *money.Decimal `json:"change_percent,omitempty"`
}

// NewToolbox returns the standard read-only tools.
func NewToolbox(s Services) *Toolbox {
	b := &Toolbox{}
	dims := append(semantic.SortedDimensionNames(), "tag:<key>")
	b.Add(Tool{Name: "cost_query", Permission: rbac.CostRead,
		Description: "Cost of the organization in [start, end), by day, month or total, optionally grouped by up to 2 dimensions (" +
			fmt.Sprint(dims) + ") and filtered. Amounts are exact decimals with 2 decimals.",
		Schema: object(map[string]any{"metric": metricEnum, "start": dateSchema, "end": dateSchema,
			"granularity": map[string]any{"type": "string", "enum": []string{"day", "month", "total"}},
			"group_by":    map[string]any{"type": "array", "items": strSchema, "maxItems": 2},
			"filters":     filtersSchema, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20}}, "start", "end"),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[costQueryInput](raw)
			if err != nil {
				return nil, err
			}
			start, err := date(in.Start)
			if err != nil {
				return nil, err
			}
			end, err := date(in.End)
			if err != nil {
				return nil, err
			}
			if in.Granularity == "" {
				in.Granularity = "total"
			}
			res, err := s.Cost.Query(ctx, tc.Tenant, semantic.Query{Metric: in.Metric, Start: start, End: end,
				Granularity: semantic.Granularity(in.Granularity), GroupBy: in.GroupBy, Filters: in.Filters, Limit: in.Limit})
			if err != nil {
				return nil, err
			}
			type point struct {
				Period string        `json:"period"`
				Amount money.Decimal `json:"amount"`
			}
			type series struct {
				Key      []string      `json:"key"`
				Other    bool          `json:"other,omitempty"`
				Currency string        `json:"currency"`
				Total    money.Decimal `json:"total"`
				Points   []point       `json:"points,omitempty"`
			}
			out := struct {
				Metric string                   `json:"metric"`
				Totals map[string]money.Decimal `json:"totals"`
				Series []series                 `json:"series"`
			}{Metric: res.Query.Metric, Totals: map[string]money.Decimal{}, Series: []series{}}
			for c, v := range res.Totals {
				out.Totals[c] = r2(v)
			}
			for _, sr := range res.Series {
				x := series{Key: sr.Key, Other: sr.Other, Currency: sr.Currency, Total: r2(sr.Total)}
				if in.Granularity != "total" && len(sr.Points) <= 62 {
					for _, p := range sr.Points {
						x.Points = append(x.Points, point{Period: p.Period, Amount: r2(p.Amount)})
					}
				}
				out.Series = append(out.Series, x)
			}
			return out, nil
		}})

	b.Add(Tool{Name: "cost_compare", Permission: rbac.CostRead,
		Description: "Compares the cost of two periods [first_start, first_end) and [second_start, second_end): totals, difference and " +
			"percent change, optionally per value of one dimension (largest changes first). Use it for every change or percentage.",
		Schema: object(map[string]any{"metric": metricEnum, "first_start": dateSchema, "first_end": dateSchema,
			"second_start": dateSchema, "second_end": dateSchema, "group_by": strSchema},
			"first_start", "first_end", "second_start", "second_end"),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[struct {
				Metric      string `json:"metric"`
				FirstStart  string `json:"first_start"`
				FirstEnd    string `json:"first_end"`
				SecondStart string `json:"second_start"`
				SecondEnd   string `json:"second_end"`
				GroupBy     string `json:"group_by"`
			}](raw)
			if err != nil {
				return nil, err
			}
			totals := func(a, b string) (map[string]money.Decimal, error) {
				start, err := date(a)
				if err != nil {
					return nil, err
				}
				end, err := date(b)
				if err != nil {
					return nil, err
				}
				q := semantic.Query{Metric: in.Metric, Start: start, End: end, Granularity: semantic.Total, Limit: 50}
				if in.GroupBy != "" {
					q.GroupBy = []string{in.GroupBy}
				}
				res, err := s.Cost.Query(ctx, tc.Tenant, q)
				if err != nil {
					return nil, err
				}
				m := map[string]money.Decimal{}
				for _, sr := range res.Series {
					key := sr.Currency
					if len(sr.Key) > 0 {
						key += "\x00" + sr.Key[0]
					}
					m[key] = m[key].Add(sr.Total)
				}
				return m, nil
			}
			first, err := totals(in.FirstStart, in.FirstEnd)
			if err != nil {
				return nil, err
			}
			second, err := totals(in.SecondStart, in.SecondEnd)
			if err != nil {
				return nil, err
			}
			keys := map[string]bool{}
			for k := range first {
				keys[k] = true
			}
			for k := range second {
				keys[k] = true
			}
			out := []comparison{}
			for k := range keys {
				c := comparison{Currency: k, First: r2(first[k]), Second: r2(second[k])}
				if cur, val, ok := cutKey(k); ok {
					c.Currency, c.Key = cur, []string{val}
				}
				c.Difference = r2(second[k].Sub(first[k]))
				if first[k].Sign() != 0 {
					p, _ := second[k].Sub(first[k]).Mul(money.FromInt(100)).Div(first[k], 2, money.HalfEven)
					c.ChangePercent = &p
				}
				out = append(out, c)
			}
			sort.Slice(out, func(i, j int) bool {
				a, b := out[i].Difference, out[j].Difference
				if a.Sign() < 0 {
					a = a.Neg()
				}
				if b.Sign() < 0 {
					b = b.Neg()
				}
				return a.Cmp(b) > 0
			})
			if len(out) > 15 {
				out = out[:15]
			}
			return map[string]any{"comparisons": out}, nil
		}})

	b.Add(Tool{Name: "dimension_values", Permission: rbac.CostRead,
		Description: "The most costly values of a dimension in [start, end), to find exact filter values (for example service names).",
		Schema:      object(map[string]any{"dimension": strSchema, "start": dateSchema, "end": dateSchema}, "dimension", "start", "end"),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[struct{ Dimension, Start, End string }](raw)
			if err != nil {
				return nil, err
			}
			start, err := date(in.Start)
			if err != nil {
				return nil, err
			}
			end, err := date(in.End)
			if err != nil {
				return nil, err
			}
			vals, err := s.Cost.DimensionValues(ctx, tc.Tenant, in.Dimension, start, end, 50)
			if err != nil {
				return nil, err
			}
			for i := range vals {
				vals[i].Amount = r2(vals[i].Amount)
			}
			return map[string]any{"values": vals}, nil
		}})

	b.Add(Tool{Name: "list_anomalies", Permission: rbac.AnomaliesRead,
		Description: "Cost anomalies with a usage date in [from, to) (default: the last 30 days), largest increase first.",
		Schema:      object(map[string]any{"from": dateSchema, "to": dateSchema, "include_closed": map[string]any{"type": "boolean"}}),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[struct {
				From, To      string
				IncludeClosed bool `json:"include_closed"`
			}](raw)
			if err != nil {
				return nil, err
			}
			to := tc.Now.Truncate(24*time.Hour).AddDate(0, 0, 1)
			from := to.AddDate(0, 0, -30)
			if in.From != "" {
				if from, err = date(in.From); err != nil {
					return nil, err
				}
			}
			if in.To != "" {
				if to, err = date(in.To); err != nil {
					return nil, err
				}
			}
			statuses := []string{"open", "acknowledged"}
			if in.IncludeClosed {
				statuses = anomaly.Statuses
			}
			list, err := s.Anomalies.List(ctx, tc.Tenant, from, to, statuses, 20)
			if err != nil {
				return nil, err
			}
			return map[string]any{"anomalies": list}, nil
		}})

	b.Add(Tool{Name: "budget_status", Permission: rbac.BudgetsRead,
		Description: "The approved budget's lines of a month (YYYY-MM, default the current month) with actual cost, percent used and forecast.",
		Schema:      object(map[string]any{"month": map[string]any{"type": "string", "description": "YYYY-MM"}}),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[struct{ Month string }](raw)
			if err != nil {
				return nil, err
			}
			month := time.Date(tc.Now.Year(), tc.Now.Month(), 1, 0, 0, 0, 0, time.UTC)
			if in.Month != "" {
				if month, err = time.Parse("2006-01", in.Month); err != nil {
					return nil, fmt.Errorf("%q is not a month YYYY-MM", in.Month)
				}
			}
			st, err := s.Budgets.Status(ctx, tc.Tenant, month, tc.Now)
			if err != nil {
				return nil, err
			}
			if len(st.Lines) > 50 {
				st.Lines = st.Lines[:50]
			}
			return st, nil
		}})

	b.Add(Tool{Name: "list_findings", Permission: rbac.FindingsRead,
		Description: "Optimization findings with the largest monthly savings (each resource counted once) and the savings summary.",
		Schema:      object(map[string]any{"status": strSchema}),
		Run: func(ctx context.Context, tc ToolContext, raw json.RawMessage) (any, error) {
			in, err := decode[struct{ Status string }](raw)
			if err != nil {
				return nil, err
			}
			f := optimize.Filter{Limit: 20}
			if in.Status != "" {
				f.Statuses = []string{in.Status}
			}
			list, err := s.Findings.List(ctx, tc.Tenant, f)
			if err != nil {
				return nil, err
			}
			summary, err := s.Findings.Summary(ctx, tc.Tenant)
			if err != nil {
				return nil, err
			}
			type brief struct {
				Resource       string        `json:"resource"`
				Action         string        `json:"action_type"`
				Recommended    string        `json:"recommended"`
				MonthlySavings money.Decimal `json:"monthly_savings"`
				Currency       string        `json:"currency"`
				Verification   string        `json:"verification"`
				Status         string        `json:"status"`
			}
			out := []brief{}
			for _, x := range list {
				out = append(out, brief{Resource: x.ResourceType + " " + x.ResourceID + " (" + x.AccountID + ", " + x.Region + ")",
					Action: x.ActionType, Recommended: x.RecommendedSummary, MonthlySavings: x.MonthlySavings, Currency: x.Currency,
					Verification: x.Verification, Status: x.Status})
			}
			return map[string]any{"summary": summary, "findings": out}, nil
		}})
	if s.Sources != nil {
		b.Add(Tool{Name: "data_status", Permission: rbac.CostRead,
			Description: "Which clouds (aws, azure, gcp) have cost data, up to which date, whether the data is current, and " +
				"whether it was reconciled with an independent reference. Call it to state the providers and data dates an " +
				"answer covers, and before saying a provider has no cost (it may not be connected).",
			Schema: object(map[string]any{}),
			Run: func(ctx context.Context, tc ToolContext, _ json.RawMessage) (any, error) {
				st, err := s.Sources.Providers(ctx, tc.Tenant)
				if err != nil {
					return nil, err
				}
				type row struct {
					Provider       string          `json:"provider"`
					Status         string          `json:"status"`
					Sources        int             `json:"sources"`
					DataThrough    string          `json:"data_through,omitempty"`
					LastSuccess    *time.Time      `json:"last_success_at,omitempty"`
					Reconciliation string          `json:"reconciliation"`
					Capabilities   map[string]bool `json:"capabilities"`
				}
				out := make([]row, 0, len(st))
				for _, p := range st {
					out = append(out, row{Provider: p.Provider, Status: p.Status, Sources: p.Sources, DataThrough: p.DataThrough,
						LastSuccess: p.LastSuccess, Reconciliation: p.Reconciled, Capabilities: p.Capability})
				}
				return map[string]any{"providers": out, "note": "not_connected means no source: never report its cost as zero"}, nil
			}})
	}
	return b
}

func cutKey(k string) (string, string, bool) {
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			return k[:i], k[i+1:], true
		}
	}
	return k, "", false
}
