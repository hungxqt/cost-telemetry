package notify

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/events"
)

// Fact is a labelled value of a message.
type Fact struct {
	Label string `json:"title"`
	Value string `json:"value"`
}

// Message is an event rendered for people.
type Message struct {
	Title   string
	Summary string
	Facts   []Fact
	Link    string // absolute URL of the relevant screen, when known
}

type text struct{ en, vi string }

func (t text) in(locale string) string {
	if locale == "vi" {
		return t.vi
	}
	return t.en
}

var titles = map[string]text{
	events.AnomalyDetected:        {"Cost anomaly detected", "Phát hiện chi phí bất thường"},
	events.BudgetThresholdCrossed: {"Budget threshold crossed", "Vượt ngưỡng ngân sách"},
	events.BudgetVersionApproved:  {"Budget version approved", "Phiên bản ngân sách đã được duyệt"},
	events.ApprovalRequested:      {"Approval requested", "Có yêu cầu cần duyệt"},
	events.ApprovalDecided:        {"Approval decided", "Yêu cầu đã được quyết định"},
	events.IngestRunFailed:        {"Cost data refresh failed", "Cập nhật dữ liệu chi phí thất bại"},
	events.SourceUnhealthy:        {"A cost data source needs attention", "Một nguồn dữ liệu chi phí cần xử lý"},
	events.NotificationTest:       {"Test notification", "Thông báo thử"},
	events.FindingsRefreshed:      {"New optimization findings", "Có đề xuất tối ưu mới"},
	events.OwnerRequested:         {"Your answer is needed on an optimization finding", "Cần owner trả lời về một đề xuất tối ưu"},
	events.ActionApproved:         {"Optimization action approved", "Hành động tối ưu đã được duyệt"},
	events.PeriodLocked:           {"Chargeback period closed", "Kỳ chargeback đã khoá"},
	events.PeriodRestated:         {"Chargeback period restated", "Kỳ chargeback đã được điều chỉnh lại"},
	events.ReportReady:            {"Report ready", "Báo cáo đã sẵn sàng"},
	events.TicketAssigned:         {"Ticket assigned", "Có ticket được giao"},
	events.TicketSLABreached:      {"Ticket SLA breached", "Ticket quá hạn SLA"},
	events.SavingsCheck:           {"Savings below expectation", "Tiết kiệm thấp hơn dự kiến"},
	events.ExecutionFinished:      {"Playbook execution finished", "Lượt thực thi playbook đã kết thúc"},
	events.ExecutionVerified:      {"Playbook change verified", "Thay đổi của playbook đã được kiểm chứng"},
	events.RemediationKillSwitch:  {"Remediation kill switch changed", "Kill switch của remediation đã đổi"},
}

var labels = map[string]text{
	"severity":   {"Severity", "Mức độ"},
	"scope":      {"Scope", "Phạm vi"},
	"date":       {"Date", "Ngày"},
	"expected":   {"Expected", "Dự kiến"},
	"actual":     {"Actual", "Thực tế"},
	"impact":     {"Increase", "Mức tăng"},
	"drivers":    {"Main drivers", "Nguyên nhân chính"},
	"month":      {"Month", "Tháng"},
	"budget":     {"Budget", "Ngân sách"},
	"threshold":  {"Threshold", "Ngưỡng"},
	"summary":    {"Request", "Yêu cầu"},
	"status":     {"Status", "Trạng thái"},
	"version":    {"Version", "Phiên bản"},
	"run":        {"Run", "Lượt chạy"},
	"error":      {"Error", "Lỗi"},
	"channel":    {"Channel", "Kênh"},
	"source":     {"Source", "Nguồn"},
	"total_name": {"whole tenant", "toàn tenant"},
	"resource":   {"Resource", "Tài nguyên"},
	"savings":    {"Monthly savings", "Tiết kiệm mỗi tháng"},
	"owner":      {"Owner", "Owner"},
	"findings":   {"New findings", "Đề xuất mới"},
	"period":     {"Period", "Kỳ"},
	"report":     {"Report", "Báo cáo"},
	"ticket":     {"Ticket", "Ticket"},
	"priority":   {"Priority", "Ưu tiên"},
	"due":        {"Due", "Hạn"},
	"realized":   {"Realized per day", "Thực đạt mỗi ngày"},
}

func label(key, locale string) string { return labels[key].in(locale) }

// links maps event types to SPA routes.
var links = map[string]string{
	events.AnomalyDetected:        "/#/anomalies",
	events.BudgetThresholdCrossed: "/#/budgets",
	events.BudgetVersionApproved:  "/#/budgets",
	events.ApprovalRequested:      "/#/admin",
	events.ApprovalDecided:        "/#/admin",
	events.IngestRunFailed:        "/",
	events.SourceUnhealthy:        "/#/sources",
	events.FindingsRefreshed:      "/#/optimization",
	events.OwnerRequested:         "/#/optimization",
	events.ActionApproved:         "/#/optimization",
	events.PeriodLocked:           "/#/chargeback",
	events.PeriodRestated:         "/#/chargeback",
	events.ReportReady:            "/#/reports",
	events.TicketAssigned:         "/#/tickets",
	events.TicketSLABreached:      "/#/tickets",
	events.SavingsCheck:           "/#/tickets",
	events.ExecutionFinished:      "/#/optimization",
	events.ExecutionVerified:      "/#/optimization",
	events.RemediationKillSwitch:  "/#/optimization",
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

func scope(dimension, value, locale string) string {
	if dimension == "" {
		return label("total_name", locale)
	}
	return dimension + " = " + value
}

// Render turns an event into a message in locale ("en" or "vi"). Amounts
// are the decimal strings of the payload, never parsed as floats.
func Render(e events.Envelope, locale, publicURL string) Message {
	var d map[string]any
	dec := json.NewDecoder(strings.NewReader(string(e.Data)))
	dec.UseNumber()
	_ = dec.Decode(&d)
	g := func(k string) string { return str(d[k]) }
	title, ok := titles[e.Type]
	m := Message{Title: e.Type}
	if ok {
		m.Title = title.in(locale)
	}
	add := func(key, value string) {
		if value != "" {
			m.Facts = append(m.Facts, Fact{Label: label(key, locale), Value: value})
		}
	}
	add("severity", e.Severity)
	switch e.Type {
	case events.AnomalyDetected:
		sc := scope(g("dimension"), g("value"), locale)
		m.Summary = fmt.Sprintf("%s: %s %s → %s %s (+%s)", sc, g("expected"), g("currency"), g("actual"), g("currency"), g("impact"))
		add("scope", sc)
		add("date", g("usage_date"))
		add("expected", g("expected")+" "+g("currency"))
		add("actual", g("actual")+" "+g("currency"))
		impact := "+" + g("impact") + " " + g("currency")
		if p := g("impact_percent"); p != "" {
			impact += " (+" + p + "%)"
		}
		add("impact", impact)
		add("source", g("source"))
		if list, ok := d["contributors"].([]any); ok && len(list) > 0 {
			var parts []string
			for _, c := range list {
				if cm, ok := c.(map[string]any); ok {
					parts = append(parts, fmt.Sprintf("%s +%s", str(cm["value"]), str(cm["impact"])))
				}
			}
			add("drivers", strings.Join(parts, "; "))
		}
	case events.BudgetThresholdCrossed:
		sc := scope(g("dimension"), g("value"), locale)
		m.Summary = fmt.Sprintf("%s %s: %s / %s %s (%s%%)", sc, g("month"), g("actual"), g("amount"), g("currency"), g("percent"))
		add("scope", sc)
		add("month", g("month"))
		add("budget", g("amount")+" "+g("currency"))
		add("actual", g("actual")+" "+g("currency")+" ("+g("percent")+"%)")
		add("threshold", g("threshold")+"%")
		add("version", g("version_no"))
	case events.BudgetVersionApproved:
		m.Summary = fmt.Sprintf("%s v%s: %s %s", g("name"), g("version_no"), g("total"), g("currency"))
		add("version", g("version_no")+" "+g("name"))
	case events.ApprovalRequested, events.ApprovalDecided:
		m.Summary = g("summary")
		add("summary", g("summary"))
		add("status", g("status"))
	case events.IngestRunFailed:
		m.Summary = g("error")
		add("run", g("run_id"))
		add("error", g("error"))
	case events.SourceUnhealthy:
		m.Summary = g("source_id") + ": " + g("status") + " - " + g("message")
		add("source", g("source_id"))
		add("status", g("status"))
		add("run", g("run_id"))
		add("error", g("message"))
	case events.FindingsRefreshed:
		m.Summary = fmt.Sprintf("%s: +%s %s", g("source_id"), g("new_findings"), label("findings", locale))
		add("findings", g("new_findings"))
		add("savings", g("monthly_savings")+" "+g("currency"))
	case events.OwnerRequested, events.ActionApproved:
		m.Summary = fmt.Sprintf("%s %s: %s (%s %s)", g("resource_type"), g("resource_id"), g("action_type"), g("monthly_savings"), g("currency"))
		add("resource", g("account_id")+" / "+g("region")+" / "+g("resource_id"))
		add("savings", g("monthly_savings")+" "+g("currency"))
		add("owner", g("owner_email"))
		add("summary", g("summary"))
	case events.PeriodLocked, events.PeriodRestated:
		m.Summary = fmt.Sprintf("%s v%s", g("billing_period"), g("version"))
		add("period", g("billing_period"))
		add("version", g("version"))
	case events.ReportReady:
		m.Summary = fmt.Sprintf("%s %s", g("kind"), g("billing_period"))
		add("report", g("kind"))
		add("period", g("billing_period"))
	case events.TicketAssigned, events.TicketSLABreached:
		m.Summary = fmt.Sprintf("#%s %s (%s)", g("ticket_no"), g("title"), strings.ToUpper(g("priority")))
		add("ticket", "#"+g("ticket_no")+" "+g("title"))
		add("priority", strings.ToUpper(g("priority")))
		add("due", g("resolve_due_at")+g("due_at"))
	case events.SavingsCheck:
		m.Summary = fmt.Sprintf("%s / %s: %s%%", g("account_id"), g("resource_id"), g("realized_percent"))
		add("resource", g("account_id")+" / "+g("resource_id"))
		add("expected", g("expected_daily")+" "+g("currency"))
		add("realized", g("realized_daily")+" "+g("currency"))
	case events.ExecutionFinished:
		// kind is apply or rollback; status is the execution's final state.
		m.Summary = strings.TrimSpace(g("kind") + " " + g("status") + ": " + g("detail"))
		add("status", g("kind")+" "+g("status"))
		add("error", g("reason"))
	case events.ExecutionVerified:
		m.Summary = strings.TrimSpace(g("kind") + " " + g("mode") + ": " + g("verification"))
		add("status", g("verification"))
	case events.RemediationKillSwitch:
		m.Summary = text{"New automation is stopped: ", "Automation mới bị dừng: "}.in(locale) + g("on")
		add("summary", g("reason"))
	case events.NotificationTest:
		m.Summary = text{"This channel is configured correctly.", "Kênh này đã được cấu hình đúng."}.in(locale)
		add("channel", g("channel_id"))
	default:
		m.Summary = e.Type
	}
	if path, ok := links[e.Type]; ok && publicURL != "" {
		m.Link = strings.TrimRight(publicURL, "/") + path
	}
	return m
}
