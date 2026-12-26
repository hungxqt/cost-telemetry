// Package report builds the tenant's reports (F15): the monthly cost report
// and the chargeback statement of a closed period, each as Excel, PDF and an
// evidence pack (ZIP with a manifest of SHA-256 hashes). Generation runs as a
// job in the worker; files are stored in PostgreSQL with their hashes.
package report

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/anomaly"
	"github.com/hungxqt/cost-telemetry/internal/budget"
	"github.com/hungxqt/cost-telemetry/internal/chargeback"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/optimize"
	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Line is the cost of one service or account in one currency.
type Line struct {
	Key       string        `json:"key"`
	Name      string        `json:"name"`
	Currency  string        `json:"currency"`
	Billed    money.Decimal `json:"billed_cost"`
	Effective money.Decimal `json:"effective_cost"`
}

// CurrencyTotal sums a period in one currency, with the previous period.
type CurrencyTotal struct {
	Currency          string         `json:"currency"`
	Billed            money.Decimal  `json:"billed_cost"`
	Effective         money.Decimal  `json:"effective_cost"`
	List              money.Decimal  `json:"list_cost"`
	PreviousEffective *money.Decimal `json:"previous_effective_cost,omitempty"`
}

// Data is everything a report shows. Every number comes from the mart, the
// budget, anomaly and optimization services, or a chargeback version.
type Data struct {
	Tenant      string                    `json:"tenant_id"`
	Kind        string                    `json:"kind"`
	Period      time.Time                 `json:"-"`
	Locale      string                    `json:"locale"`
	GeneratedAt time.Time                 `json:"generated_at"`
	Totals      []CurrencyTotal           `json:"totals"`
	Services    []Line                    `json:"services"`
	Accounts    []Line                    `json:"accounts"`
	Budget      *budget.Status            `json:"budget,omitempty"`
	Anomalies   []anomaly.Anomaly         `json:"anomalies"`
	Savings     []optimize.SummaryLine    `json:"savings"`
	Chargeback  *chargeback.VersionDetail `json:"chargeback,omitempty"`
	Journal     []byte                    `json:"-"`
	// PeriodStatus is the chargeback status of the period (open or locked).
	PeriodStatus string `json:"period_status"`
}

// Sources are the services a report reads.
type Sources struct {
	Budgets    *budget.Service
	Anomalies  *anomaly.Service
	Findings   *optimize.Service
	Chargeback *chargeback.Service
}

func totals(services []Line, list map[string]money.Decimal) []CurrencyTotal {
	by := map[string]*CurrencyTotal{}
	for _, s := range services {
		t, ok := by[s.Currency]
		if !ok {
			t = &CurrencyTotal{Currency: s.Currency, List: list[s.Currency]}
			by[s.Currency] = t
		}
		t.Billed = t.Billed.Add(s.Billed)
		t.Effective = t.Effective.Add(s.Effective)
	}
	out := make([]CurrencyTotal, 0, len(by))
	for _, t := range by {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

func serviceLines(ctx context.Context, q *dbgen.Queries, period time.Time) ([]Line, map[string]money.Decimal, error) {
	rows, err := q.PeriodServiceTotals(ctx, period)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Line, 0, len(rows))
	list := map[string]money.Decimal{}
	for _, r := range rows {
		out = append(out, Line{Key: r.ServiceCode, Name: r.ServiceName, Currency: r.Currency, Billed: r.BilledCost, Effective: r.EffectiveCost})
		list[r.Currency] = list[r.Currency].Add(r.ListCost)
	}
	return out, list, nil
}

// load reads the mart part of a report in the tenant transaction of q and
// returns the chargeback version to show: the requested one, or for a
// monthly report the current version of a locked period.
func load(ctx context.Context, q *dbgen.Queries, tenant tenancy.ID, kind string, period time.Time, version *int32, now time.Time) (Data, *int32, error) {
	d := Data{Tenant: string(tenant), Kind: kind, Period: period, GeneratedAt: now, Anomalies: []anomaly.Anomaly{},
		Savings: []optimize.SummaryLine{}, PeriodStatus: "open"}
	services, list, err := serviceLines(ctx, q, period)
	if err != nil {
		return d, nil, err
	}
	d.Services = services
	d.Totals = totals(services, list)
	prev, _, err := serviceLines(ctx, q, period.AddDate(0, -1, 0))
	if err != nil {
		return d, nil, err
	}
	for _, p := range totals(prev, nil) {
		for i := range d.Totals {
			if d.Totals[i].Currency == p.Currency {
				v := p.Effective
				d.Totals[i].PreviousEffective = &v
			}
		}
	}
	accounts, err := q.PeriodAccountTotals(ctx, period)
	if err != nil {
		return d, nil, err
	}
	for _, a := range accounts {
		d.Accounts = append(d.Accounts, Line{Key: a.SubAccountID, Name: a.SubAccountName, Currency: a.Currency, Billed: a.BilledCost,
			Effective: a.EffectiveCost})
	}
	if p, err := q.GetPeriod(ctx, period); err == nil {
		d.PeriodStatus = p.Status
		if version == nil && kind == "monthly" && p.CurrentVersion != nil {
			version = p.CurrentVersion
		}
	}
	return d, version, nil
}

// complete adds what the other services read in their own transactions.
func complete(ctx context.Context, src Sources, tenant tenancy.ID, d *Data, version *int32) error {
	if src.Budgets != nil {
		st, err := src.Budgets.Status(ctx, tenant, d.Period, d.GeneratedAt)
		if err != nil {
			return err
		}
		if st.Version != nil {
			d.Budget = &st
		}
	}
	if src.Anomalies != nil {
		list, err := src.Anomalies.List(ctx, tenant, d.Period, d.Period.AddDate(0, 1, 0), anomaly.Statuses, 50)
		if err != nil {
			return err
		}
		d.Anomalies = list
	}
	if src.Findings != nil {
		s, err := src.Findings.Summary(ctx, tenant)
		if err != nil {
			return err
		}
		d.Savings = s
	}
	if version != nil && src.Chargeback != nil {
		v, err := src.Chargeback.GetVersion(ctx, tenant, d.Period, *version)
		if err != nil {
			return err
		}
		d.Chargeback = &v
		if v.Verified {
			j, _, err := src.Chargeback.Journal(ctx, tenant, d.Period, *version, false)
			if err != nil {
				return err
			}
			d.Journal = j
		}
	}
	return nil
}

// labels of the reports in Vietnamese and English.
var labels = map[string][2]string{
	"title_monthly":    {"Báo cáo chi phí tháng", "Monthly cost report"},
	"title_chargeback": {"Bảng chargeback", "Chargeback statement"},
	"tenant":           {"Tenant", "Tenant"},
	"period":           {"Kỳ", "Period"},
	"generated":        {"Thời điểm tạo", "Generated at"},
	"summary":          {"Tổng quan", "Summary"},
	"currency":         {"Tiền tệ", "Currency"},
	"billed":           {"Chi phí hoá đơn", "Billed cost"},
	"effective":        {"Chi phí thực (sau chiết khấu)", "Effective cost"},
	"list":             {"Giá niêm yết", "List cost"},
	"previous":         {"Kỳ trước (thực)", "Previous period (effective)"},
	"change":           {"Thay đổi", "Change"},
	"services":         {"Theo dịch vụ", "By service"},
	"service":          {"Dịch vụ", "Service"},
	"accounts":         {"Theo account", "By account"},
	"account":          {"Account", "Account"},
	"name":             {"Tên", "Name"},
	"budget":           {"Ngân sách", "Budget"},
	"dimension":        {"Phạm vi", "Scope"},
	"amount":           {"Ngân sách", "Budget"},
	"actual":           {"Thực tế", "Actual"},
	"percent":          {"%", "%"},
	"anomalies":        {"Chi phí bất thường", "Anomalies"},
	"date":             {"Ngày", "Date"},
	"impact":           {"Mức tăng", "Increase"},
	"severity":         {"Mức độ", "Severity"},
	"status":           {"Trạng thái", "Status"},
	"savings":          {"Tiết kiệm tiềm năng mỗi tháng", "Potential monthly savings"},
	"category":         {"Nhóm", "Category"},
	"findings":         {"Đề xuất", "Findings"},
	"chargeback":       {"Chargeback theo cost center", "Chargeback by cost center"},
	"cost_center":      {"Cost center", "Cost center"},
	"usage":            {"Sử dụng", "Usage"},
	"adjustments":      {"Điều chỉnh", "Adjustments"},
	"total":            {"Tổng", "Total"},
	"version":          {"Phiên bản", "Version"},
	"hash":             {"Mã băm nội dung", "Content hash"},
	"unallocated":      {"Chưa phân bổ", "Unallocated"},
	"period_open":      {"Kỳ chưa khoá: số liệu còn có thể thay đổi.", "The period is not closed: numbers may still change."},
	"period_locked":    {"Kỳ đã khoá.", "The period is closed."},
	"none":             {"Không có", "None"},
	"lines":            {"Dòng", "Lines"},
	"description":      {"Mô tả", "Description"},
	"kind":             {"Loại", "Kind"},
}

func label(key, locale string) string {
	l := labels[key]
	if locale == "en" {
		return l[1]
	}
	return l[0]
}

// Amount formats a decimal with two digits and grouping for locale:
// 1,234.57 in English and 1.234,57 in Vietnamese.
func Amount(d money.Decimal, locale string) string {
	s := d.StringFixed(2, money.HalfEven)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			if locale == "en" {
				b.WriteByte(',')
			} else {
				b.WriteByte('.')
			}
		}
		b.WriteRune(c)
	}
	sep := ","
	if locale == "en" {
		sep = "."
	}
	out := b.String() + sep + frac
	if neg {
		out = "-" + out
	}
	return out
}
