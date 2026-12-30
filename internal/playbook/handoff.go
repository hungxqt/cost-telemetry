package playbook

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// Handoff is everything the hand-off document of a plan shows.
type Handoff struct {
	PlaybookID      string
	PlaybookVersion int
	PlaybookHash    string
	Origin          string
	Risk            string
	Reversibility   string
	Target          Target
	PlanSeq         int
	PlanStatus      string
	PlanHash        string
	InspectedAt     *time.Time
	ActionID        string
	ActionSummary   string
	ActionStatus    string
	ApprovedHash    string // the plan hash the approval covers, when approved
	ApprovedUntil   *time.Time
	Change          Change
	Checks          []CheckResult
	Rendered        Rendered
	Savings         Savings
	IaCManaged      string // what marks the resource as managed by code, if anything
	GeneratedAt     time.Time
}

type labels struct {
	title, target, account, region, resource, playbook, version, risk, reversibility, downtime, dryRun, planHash, planNo,
	inspected, status, approval, notApproved, approvedUntil, approvalMismatch, change, attribute, before, after, parameters,
	attestations, checks, check, level, result, detail, savings, estimated, noSavings, incurred, notPriced, steps, rollback,
	verify, iac, iacIntro, iacMaybe, notes, generated, disclaimer, none, rollbackDelayed, action string
	riskNames, reverseNames, downtimeNames, dryRunNames, statusNames, levelNames map[string]string
}

var handoffLabels = map[string]labels{
	"en": {
		title: "Optimization playbook", target: "Target", account: "Account", region: "Region", resource: "Resource",
		playbook: "Playbook", version: "version", risk: "Risk", reversibility: "Recovery", downtime: "Downtime", dryRun: "Provider dry run",
		planHash: "Plan hash", planNo: "Plan", inspected: "Resource state read at", status: "Plan status", approval: "Approval",
		notApproved: "not approved", approvedUntil: "approved, valid until", approvalMismatch: "the approval covers another plan; this plan needs its own approval",
		change: "Change", attribute: "Attribute", before: "Before", after: "After", parameters: "Parameters",
		attestations: "Confirmed by the proposer", checks: "Checks before the change", check: "Check", level: "Level", result: "Result", detail: "Detail",
		savings: "Savings and cost", estimated: "Estimated savings (the provider's figure)", noSavings: "This playbook saves nothing by itself.",
		incurred: "Cost the change adds", notPriced: "not priced: the product has no price list",
		steps: "Steps", rollback: "Recovery", verify: "Verification", iac: "Change in infrastructure as code",
		iacIntro: "The resource is managed by infrastructure as code (%s). Changing it directly causes drift; make the change in the code:",
		iacMaybe: "No infrastructure-as-code marker was found on the resource. Terraform leaves no tag of its own, so check first: if code manages the resource, make the change there instead, or the next apply reverts it.",
		notes:    "Notes", generated: "Generated", none: "none", action: "Action",
		rollbackDelayed: "not immediate",
		disclaimer: "This document describes a change for the customer's own change process. Cost Telemetry does not make this change unless " +
			"the customer enabled managed remediation, and then only through automation the customer owns.",
		riskNames: map[string]string{RiskLow: "low", RiskMedium: "medium", RiskHigh: "high"},
		reverseNames: map[string]string{ReverseAutomatic: "automatic rollback (an automation exists)", ReverseManual: "manual restore",
			ReverseCompensating: "compensating action only (the earlier state is not restored)", ReverseIrreversible: "irreversible"},
		downtimeNames: map[string]string{DowntimeNone: "none", DowntimeRestart: "restart", DowntimeOutage: "the resource stops serving"},
		dryRunNames: map[string]string{DryRunNone: "none: the provider cannot simulate this change", DryRunPermissionCheck: "permission check only",
			DryRunProvider: "the provider can simulate this change"},
		statusNames: map[string]string{StatusPass: "pass", StatusFail: "FAIL", StatusUnknown: "not determined"},
		levelNames:  map[string]string{LevelBlock: "blocking", LevelWarn: "warning"},
	},
	"vi": {
		title: "Playbook tối ưu", target: "Tài nguyên đích", account: "Account", region: "Region", resource: "Tài nguyên",
		playbook: "Playbook", version: "phiên bản", risk: "Rủi ro", reversibility: "Khôi phục", downtime: "Gián đoạn", dryRun: "Dry-run của provider",
		planHash: "Mã băm của plan", planNo: "Plan", inspected: "Trạng thái tài nguyên đọc lúc", status: "Trạng thái plan", approval: "Phê duyệt",
		notApproved: "chưa được duyệt", approvedUntil: "đã duyệt, hiệu lực tới", approvalMismatch: "phê duyệt đang gắn với một plan khác; plan này cần được duyệt riêng",
		change: "Thay đổi", attribute: "Thuộc tính", before: "Trước", after: "Sau", parameters: "Tham số",
		attestations: "Người đề xuất đã xác nhận", checks: "Kiểm tra trước khi thay đổi", check: "Check", level: "Mức", result: "Kết quả", detail: "Chi tiết",
		savings: "Tiết kiệm và chi phí", estimated: "Tiết kiệm ước tính (con số của provider)", noSavings: "Playbook này tự nó không tiết kiệm.",
		incurred: "Chi phí phát sinh do thay đổi", notPriced: "chưa định giá: sản phẩm không có bảng giá",
		steps: "Các bước", rollback: "Khôi phục", verify: "Xác minh", iac: "Thay đổi trong IaC",
		iacIntro: "Tài nguyên do IaC quản lý (%s). Đổi trực tiếp sẽ tạo drift; hãy đổi trong mã:",
		iacMaybe: "Không thấy dấu hiệu IaC trên tài nguyên. Terraform không để lại tag riêng, nên hãy kiểm tra trước: nếu tài nguyên do mã quản lý thì đổi ở đó, nếu không lần apply sau sẽ đổi ngược lại.",
		notes:    "Ghi chú", generated: "Tạo lúc", none: "không có", action: "Hành động",
		rollbackDelayed: "không tức thời",
		disclaimer: "Tài liệu này mô tả một thay đổi cho quy trình change của chính khách hàng. Cost Telemetry không thực hiện thay đổi này, trừ khi " +
			"khách đã bật managed remediation, và khi đó chỉ qua automation do khách sở hữu.",
		riskNames: map[string]string{RiskLow: "thấp", RiskMedium: "trung bình", RiskHigh: "cao"},
		reverseNames: map[string]string{ReverseAutomatic: "rollback tự động (có automation)", ReverseManual: "khôi phục bằng tay",
			ReverseCompensating: "chỉ có hành động bù (không về trạng thái cũ)", ReverseIrreversible: "không đảo ngược được"},
		downtimeNames: map[string]string{DowntimeNone: "không", DowntimeRestart: "khởi động lại", DowntimeOutage: "tài nguyên ngừng phục vụ"},
		dryRunNames: map[string]string{DryRunNone: "không có: provider không mô phỏng được thay đổi này", DryRunPermissionCheck: "chỉ kiểm quyền",
			DryRunProvider: "provider mô phỏng được thay đổi này"},
		statusNames: map[string]string{StatusPass: "đạt", StatusFail: "KHÔNG ĐẠT", StatusUnknown: "không xác định"},
		levelNames:  map[string]string{LevelBlock: "chặn", LevelWarn: "cảnh báo"},
	},
}

// cell makes a value safe inside a Markdown table: one line, no column
// separator, no markup taken from a cloud API.
func cell(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "|", `\|`, "`", "'", "<", "&lt;", ">", "&gt;").Replace(s)
	if s == "" {
		return "-"
	}
	return s
}

// code writes a value as a code span, where Markdown and HTML are literal.
// The pipe is escaped because a table splits cells before it reads spans.
func code(s string) string {
	return "`" + strings.NewReplacer("`", "'", "\r", " ", "\n", " ", "|", `\|`).Replace(s) + "`"
}

// fence wraps text in a code block whose fence is longer than any run of
// backticks inside, so the text cannot close it.
func fence(lang, body string) string {
	run, longest := 0, 2
	for _, r := range body {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", longest+1)
	return f + lang + "\n" + body + "\n" + f + "\n"
}

// RenderHandoff writes the hand-off document of a plan as Markdown, in
// Vietnamese ("vi") or English.
func RenderHandoff(lang string, h Handoff) []byte {
	l, ok := handoffLabels[lang]
	if !ok {
		lang, l = "en", handoffLabels["en"]
	}
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	r := h.Rendered

	w("# %s: %s\n\n", l.title, r.Title.In(lang))
	w("> %s\n\n", l.disclaimer)
	if s := r.Summary.In(lang); s != "" {
		w("%s\n\n", s)
	}
	w("| | |\n|---|---|\n")
	w("| %s | %s (%s %d, %s) |\n", l.playbook, code(h.PlaybookID), l.version, h.PlaybookVersion, h.Origin)
	w("| %s | %s |\n", l.resource, code(h.Target.ResourceID))
	w("| %s | %s, %s %s, %s %s |\n", l.target, cell(h.Target.ResourceType), l.account, code(h.Target.AccountID), l.region, code(h.Target.Region))
	w("| %s | %s |\n", l.risk, l.riskNames[h.Risk])
	recovery := l.reverseNames[h.Reversibility]
	if h.Reversibility == ReverseAutomatic && !r.RollbackImmediate {
		recovery += ", " + l.rollbackDelayed
	}
	w("| %s | %s |\n", l.reversibility, recovery)
	w("| %s | %s |\n", l.downtime, l.downtimeNames[r.Downtime])
	w("| %s | %s |\n", l.dryRun, l.dryRunNames[r.DryRun])
	w("| %s | #%d, %s |\n", l.planNo, h.PlanSeq, cell(h.PlanStatus))
	w("| %s | %s |\n", l.planHash, code(h.PlanHash))
	if h.InspectedAt != nil {
		w("| %s | %s |\n", l.inspected, h.InspectedAt.UTC().Format(time.RFC3339))
	}
	approval := l.notApproved
	switch {
	case h.ApprovedHash != "" && h.ApprovedHash != h.PlanHash:
		approval = l.approvalMismatch
	case h.ApprovedHash != "" && h.ApprovedUntil != nil:
		approval = l.approvedUntil + " " + h.ApprovedUntil.UTC().Format(time.RFC3339)
	}
	w("| %s | %s |\n\n", l.approval, approval)

	w("## %s\n\n", l.change)
	attrs := map[string]bool{}
	for a := range h.Change.Before {
		attrs[a] = true
	}
	for a := range h.Change.After {
		attrs[a] = true
	}
	if len(attrs) == 0 {
		w("%s\n\n", l.none)
	} else {
		names := make([]string, 0, len(attrs))
		for a := range attrs {
			names = append(names, a)
		}
		sort.Strings(names)
		w("| %s | %s | %s |\n|---|---|---|\n", l.attribute, l.before, l.after)
		for _, a := range names {
			after, changes := h.Change.After[a]
			if !changes {
				after = "="
			}
			w("| %s | %s | %s |\n", code(a), cell(h.Change.Before[a]), cell(after))
		}
		w("\n")
	}

	if len(r.Parameters) > 0 {
		w("## %s\n\n", l.parameters)
		for _, p := range r.Parameters {
			w("- %s (%s): %s\n", p.Title.In(lang), code(p.Name), code(p.Value))
		}
		w("\n")
	}
	if len(r.Attestations) > 0 {
		w("## %s\n\n", l.attestations)
		for _, a := range r.Attestations {
			w("- [x] %s\n", a.Text.In(lang))
		}
		w("\n")
	}

	w("## %s\n\n", l.checks)
	w("| %s | %s | %s | %s |\n|---|---|---|---|\n", l.check, l.level, l.result, l.detail)
	for _, c := range h.Checks {
		name := code(c.ID)
		// Several checks share an ID; what they look at tells them apart.
		for _, k := range []string{"attr", "kind"} {
			if v := c.Args[k]; v != "" {
				name += " " + code(v)
			}
		}
		w("| %s | %s | %s | %s |\n", name, l.levelNames[c.Level], l.statusNames[c.Status], cell(c.Message.In(lang)))
	}
	w("\n")

	w("## %s\n\n", l.savings)
	if h.Savings.NoSavings {
		w("- %s\n", l.noSavings)
	} else {
		w("- %s: %s %s\n", l.estimated, h.Savings.EstimatedMonthly.StringFixed(2, money.HalfEven), h.Savings.Currency)
	}
	for _, c := range h.Savings.Incurred {
		note := ""
		if n := c.Note.In(lang); n != "" {
			note = " " + n
		}
		w("- %s: %s, %s %s (%s).%s\n", l.incurred, code(c.Component), cell(c.Quantity), cell(c.Unit), l.notPriced, note)
	}
	for _, n := range h.Savings.Notes {
		w("- %s\n", n.In(lang))
	}
	w("\n")

	steps := func(title string, list []Step) {
		if len(list) == 0 {
			return
		}
		w("## %s\n\n", title)
		for i, s := range list {
			w("%d. %s\n", i+1, s.Text.In(lang))
			if s.Command != "" {
				w("\n%s\n", indent(fence("sh", s.Command)))
			}
		}
		w("\n")
	}
	steps(l.steps, r.Steps)
	steps(l.rollback, r.RollbackSteps)
	steps(l.verify, r.VerifySteps)

	if len(r.IaC) > 0 {
		w("## %s\n\n", l.iac)
		if h.IaCManaged != "" {
			w(l.iacIntro+"\n\n", cell(h.IaCManaged))
		} else {
			w("%s\n\n", l.iacMaybe)
		}
		for _, hint := range r.IaC {
			keys := make([]string, 0, len(hint.Properties))
			for k := range hint.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var body strings.Builder
			if hint.Tool == "terraform" {
				fmt.Fprintf(&body, "# Terraform: %s\n", hint.Resource)
				for _, k := range keys {
					fmt.Fprintf(&body, "%s = %s\n", k, hclValue(hint.Properties[k]))
				}
				w("%s\n", fence("hcl", strings.TrimRight(body.String(), "\n")))
			} else {
				fmt.Fprintf(&body, "# CloudFormation: %s\n", hint.Resource)
				for _, k := range keys {
					fmt.Fprintf(&body, "%s: %s\n", k, yamlValue(hint.Properties[k]))
				}
				w("%s\n", fence("yaml", strings.TrimRight(body.String(), "\n")))
			}
		}
	}

	if len(r.Notes) > 0 {
		w("## %s\n\n", l.notes)
		for _, n := range r.Notes {
			w("- %s\n", n.In(lang))
		}
		w("\n")
	}
	w("---\n\n%s %s (%s): %s\n\n", l.action, code(h.ActionID), cell(h.ActionStatus), cell(h.ActionSummary))
	w("%s: %s\n", l.generated, h.GeneratedAt.UTC().Format(time.RFC3339))
	return b.Bytes()
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = "   " + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

func isNumber(s string) bool {
	if s == "" || len(s) > 18 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// hclValue writes a number bare and anything else as a quoted string.
func hclValue(v string) string {
	if isNumber(v) {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "${", "$${", "%{", "%%{").Replace(v) + `"`
}

func yamlValue(v string) string {
	if isNumber(v) {
		return v
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v) + `"`
}

// Checklist returns the checklist of a ticket for an action with a plan:
// the change ticket, the recovery, the owner, then the playbook's own steps
// and its verification. Items are at most 300 characters and there are at
// most 20, the limits of a ticket.
func Checklist(r Rendered, reversibility, lang string) []string {
	vi := lang != "en"
	pick := func(v, e string) string {
		if vi {
			return v
		}
		return e
	}
	recovery := map[string][2]string{
		ReverseAutomatic:    {"Đã xác nhận phương án rollback (có automation rollback)", "Rollback confirmed (a rollback automation exists)"},
		ReverseManual:       {"Đã xác nhận phương án khôi phục bằng tay", "Manual restore plan confirmed"},
		ReverseCompensating: {"Đã hiểu thay đổi chỉ có hành động bù, không về trạng thái cũ", "Understood: only a compensating action exists, the earlier state is not restored"},
		ReverseIrreversible: {"Đã xác nhận thay đổi không đảo ngược được", "Confirmed: the change cannot be undone"},
	}[reversibility]
	items := []string{
		pick("Đã ghi mã change ticket của khách", "Customer change ticket recorded"),
		pick(recovery[0], recovery[1]),
		pick("Đã báo owner của tài nguyên", "Resource owner informed"),
	}
	add := func(prefix string, steps []Step) {
		for _, s := range steps {
			text := strings.Join(strings.Fields(prefix+s.Text.In(lang)), " ")
			if r := []rune(text); len(r) > 290 {
				text = string(r[:290]) + "..."
			}
			if text != "" && len(items) < 20 && len(text) <= 300 {
				items = append(items, text)
			}
		}
	}
	add("", r.Steps)
	add(pick("Xác minh: ", "Verify: "), r.VerifySteps)
	out := items[:0]
	for _, it := range items {
		if it != "" {
			out = append(out, it)
		}
	}
	return out
}
