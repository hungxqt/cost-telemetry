package playbook

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// Statuses of a check.
const (
	StatusPass    = "pass"
	StatusFail    = "fail"
	StatusUnknown = "unknown"
)

// FindingInfo is what a plan needs from the finding of its action.
type FindingInfo struct {
	Active          bool
	Classification  string // idle, underutilized, active or unknown
	Verification    string // confirmed, contradicted or unverified
	EvidenceAt      *time.Time
	LookbackDays    int
	ActionType      string
	RecommendedType string
	MonthlySavings  money.Decimal
	Currency        string
}

// Conditions are the parts of the tenant's execution policy that checks use.
type Conditions struct {
	ExclusionTags       []TagMatch
	IaCTagKeys          []string
	EnvironmentTagKey   string
	NonProduction       []string
	EvidenceMaxAgeHours int
}

// CheckInput is what a check sees.
type CheckInput struct {
	Target  Target
	Facts   Facts
	Finding FindingInfo
	Cond    Conditions
	Vars    map[string]string // parameters and target fields
	Now     time.Time
}

// CheckResult is the outcome of one check of a plan.
type CheckResult struct {
	ID      string            `json:"id"`
	Level   string            `json:"level"`
	Status  string            `json:"status"`
	Args    map[string]string `json:"args,omitempty"`
	Message Text              `json:"message"`
}

// Blocks reports whether the result stops the plan. With strict, a check
// that could not be evaluated blocks too: a managed execution needs every
// blocking check to pass.
func (r CheckResult) Blocks(strict bool) bool {
	if r.Level != LevelBlock {
		return false
	}
	return r.Status == StatusFail || (strict && r.Status == StatusUnknown)
}

// Blocking returns the results that stop the plan.
func Blocking(results []CheckResult, strict bool) []CheckResult {
	var out []CheckResult
	for _, r := range results {
		if r.Blocks(strict) {
			out = append(out, r)
		}
	}
	return out
}

type checkSpec struct {
	args     []string // required arguments
	optional []string
	custom   bool // available to playbooks that tenants register
	run      func(in CheckInput, args map[string]string) (string, Text)
}

// text formats a message in both languages. values holds the arguments of
// the Vietnamese text followed by those of the English text, so each
// language keeps its own word order.
func text(vi, en string, values ...any) Text {
	n := len(values) / 2
	return Text{VI: fmt.Sprintf(vi, values[:n]...), EN: fmt.Sprintf(en, values[n:]...)}
}

func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func unreadAttr(attr string) (string, Text) {
	return StatusUnknown, text("Không đọc được thuộc tính %s của tài nguyên.", "The attribute %s of the resource could not be read.", attr, attr)
}

// checks is the registry of built-in checks. Playbooks refer to them by ID;
// tenants' playbooks may use those marked custom.
var checks map[string]checkSpec

func init() {
	checks = map[string]checkSpec{
		"resource_exists": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			if in.Facts.Exists {
				return StatusPass, text("Tài nguyên tồn tại.", "The resource exists.")
			}
			return StatusFail, text("Không tìm thấy tài nguyên %s trong account %s, Region %s.",
				"Resource %s was not found in account %s, Region %s.", in.Target.ResourceID, in.Target.AccountID, in.Target.Region,
				in.Target.ResourceID, in.Target.AccountID, in.Target.Region)
		}},
		"state_in": {args: []string{"values"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			if slices.Contains(list(a["values"]), in.Facts.State) {
				return StatusPass, text("Trạng thái là %s.", "The state is %s.", in.Facts.State, in.Facts.State)
			}
			return StatusFail, text("Trạng thái là %q; cần một trong: %s.", "The state is %q; it must be one of: %s.",
				in.Facts.State, a["values"], in.Facts.State, a["values"])
		}},
		"attr_equals": {args: []string{"attr", "value"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			switch {
			case !ok:
				return unreadAttr(a["attr"])
			case v == a["value"]:
				return StatusPass, text("%s là %s.", "%s is %s.", a["attr"], v, a["attr"], v)
			}
			return StatusFail, text("%s là %q; cần %q.", "%s is %q; it must be %q.", a["attr"], v, a["value"], a["attr"], v, a["value"])
		}},
		"attr_in": {args: []string{"attr", "values"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			switch {
			case !ok:
				return unreadAttr(a["attr"])
			case slices.Contains(list(a["values"]), v):
				return StatusPass, text("%s là %q.", "%s is %q.", a["attr"], v, a["attr"], v)
			}
			return StatusFail, text("%s là %q; cần một trong: %s.", "%s is %q; it must be one of: %s.", a["attr"], v, a["values"], a["attr"], v, a["values"])
		}},
		"attr_not_in": {args: []string{"attr", "values"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			switch {
			case !ok:
				return unreadAttr(a["attr"])
			case !slices.Contains(list(a["values"]), v):
				return StatusPass, text("%s là %q.", "%s is %q.", a["attr"], v, a["attr"], v)
			}
			return StatusFail, text("%s là %q; không được là một trong: %s.", "%s is %q; it must not be one of: %s.", a["attr"], v, a["values"], a["attr"], v, a["values"])
		}},
		"attr_not": {args: []string{"attr", "value"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			switch {
			case !ok:
				return unreadAttr(a["attr"])
			case v != a["value"]:
				return StatusPass, text("%s là %q.", "%s is %q.", a["attr"], v, a["attr"], v)
			}
			return StatusFail, text("%s là %q.", "%s is %q.", a["attr"], v, a["attr"], v)
		}},
		// The value of attr must be one of the comma-separated values of
		// list_attr: for example the CPU architecture of an instance against
		// those its new type supports.
		"attr_in_attr": {args: []string{"attr", "list_attr"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			l, okList := in.Facts.Attr(a["list_attr"])
			switch {
			case !ok:
				return unreadAttr(a["attr"])
			case !okList:
				return unreadAttr(a["list_attr"])
			case slices.Contains(list(l), v):
				return StatusPass, text("%s (%s) khớp %s (%s).", "%s (%s) matches %s (%s).", a["attr"], v, a["list_attr"], l, a["attr"], v, a["list_attr"], l)
			}
			return StatusFail, text("%s là %q, không thuộc %s (%s).", "%s is %q, which is not in %s (%s).", a["attr"], v, a["list_attr"], l, a["attr"], v, a["list_attr"], l)
		}},
		// The time in attr must be at least hours old; an empty value passes.
		"attr_older_than": {args: []string{"attr", "hours"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			v, ok := in.Facts.Attr(a["attr"])
			hours, err := strconv.Atoi(a["hours"])
			if !ok || err != nil {
				return unreadAttr(a["attr"])
			}
			if v == "" {
				return StatusPass, text("%s chưa từng xảy ra.", "%s has never happened.", a["attr"], a["attr"])
			}
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return unreadAttr(a["attr"])
			}
			if in.Now.Sub(t) >= time.Duration(hours)*time.Hour {
				return StatusPass, text("%s cách đây hơn %d giờ.", "%s is more than %d hours ago.", a["attr"], hours, a["attr"], hours)
			}
			return StatusFail, text("%s lúc %s, trong vòng %d giờ qua.", "%s was at %s, within the last %d hours.", a["attr"], v, hours, a["attr"], v, hours)
		}},
		"no_relation": {args: []string{"kind"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			kind := a["kind"]
			if r := in.Facts.Related(kind); len(r) > 0 {
				return StatusFail, text("Tài nguyên có quan hệ %s: %s.", "The resource has a %s relation: %s.", kind, describe(r), kind, describe(r))
			}
			if in.Facts.Unread(kind) {
				return StatusUnknown, text("Không xác định được quan hệ %s (thiếu quyền đọc hoặc vượt giới hạn kiểm tra).",
					"The %s relation could not be determined (a read permission is missing or the check's bound was exceeded).", kind, kind)
			}
			return StatusPass, text("Không có quan hệ %s.", "No %s relation.", kind, kind)
		}},
		"not_excluded": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			if m, ok := Excluded(in.Cond.ExclusionTags, in.Facts); ok {
				return StatusFail, text("Tài nguyên mang tag loại trừ %s.", "The resource carries the exclusion tag %s.", m.Key, m.Key)
			}
			return StatusPass, text("Không có tag loại trừ.", "No exclusion tag.")
		}},
		// A resource that infrastructure as code manages drifts when it is
		// changed directly. The execution policy decides whether a managed
		// execution may still run; in a plan this is a warning with IaC hints.
		"iac_managed": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			if by, ok := IaCManaged(in.Cond.IaCTagKeys, in.Facts); ok {
				return StatusFail, text("Tài nguyên do IaC quản lý (%s): đổi trực tiếp sẽ tạo drift; hãy đổi trong IaC.",
					"The resource is managed by infrastructure as code (%s): a direct change causes drift; change it in the code.", by, by)
			}
			return StatusPass, text("Không thấy dấu hiệu IaC. Terraform không có tag riêng: chỉ phát hiện được khi tài nguyên mang tag đã khai báo.",
				"No infrastructure-as-code marker found. Terraform leaves no tag of its own: it is detected only through a declared tag.")
		}},
		"environment_nonprod": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			env, ok := Environment(in.Cond.EnvironmentTagKey, in.Facts)
			switch {
			case !ok:
				return StatusFail, text("Tài nguyên không có tag môi trường %q, nên không xác định được là không phải production.",
					"The resource has no environment tag %q, so it cannot be shown to be non-production.", in.Cond.EnvironmentTagKey, in.Cond.EnvironmentTagKey)
			case slices.Contains(in.Cond.NonProduction, env):
				return StatusPass, text("Môi trường là %s.", "The environment is %s.", env, env)
			}
			return StatusFail, text("Môi trường là %q, không thuộc danh sách không phải production.",
				"The environment is %q, which is not in the non-production list.", env, env)
		}},
		"utilization_idle": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			switch {
			case in.Finding.Classification == "idle" && in.Finding.Verification == "confirmed":
				return StatusPass, text("Metric xác nhận tài nguyên idle.", "Metrics confirm that the resource is idle.")
			case in.Finding.Classification == "unknown" || in.Finding.Classification == "" || in.Finding.Verification == "unverified":
				return StatusUnknown, text("Chưa có bằng chứng metric cho tài nguyên này.", "There is no metric evidence for this resource yet.")
			}
			return StatusFail, text("Metric cho thấy tài nguyên %s; đề xuất bị %s.", "Metrics show the resource is %s; the recommendation is %s.",
				in.Finding.Classification, in.Finding.Verification, in.Finding.Classification, in.Finding.Verification)
		}},
		"evidence_fresh": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			max := in.Cond.EvidenceMaxAgeHours
			if in.Finding.EvidenceAt == nil {
				return StatusUnknown, text("Chưa có bằng chứng metric.", "There is no metric evidence yet.")
			}
			age := int(in.Now.Sub(*in.Finding.EvidenceAt).Hours())
			if max > 0 && age > max {
				return StatusFail, text("Bằng chứng đã %d giờ tuổi; chính sách cho phép tối đa %d giờ.",
					"The evidence is %d hours old; the policy allows at most %d hours.", age, max, age, max)
			}
			return StatusPass, text("Bằng chứng %d giờ tuổi.", "The evidence is %d hours old.", age, age)
		}},
		"lookback_days": {args: []string{"min"}, custom: true, run: func(in CheckInput, a map[string]string) (string, Text) {
			minDays, err := strconv.Atoi(a["min"])
			if err != nil || in.Finding.LookbackDays == 0 {
				return StatusUnknown, text("Không biết khoảng quan sát của đề xuất.", "The lookback period of the recommendation is not known.")
			}
			if in.Finding.LookbackDays < minDays {
				return StatusFail, text("Khoảng quan sát là %d ngày, ngắn hơn %d ngày.", "The lookback period is %d days, shorter than %d days.",
					in.Finding.LookbackDays, minDays, in.Finding.LookbackDays, minDays)
			}
			return StatusPass, text("Khoảng quan sát là %d ngày.", "The lookback period is %d days.", in.Finding.LookbackDays, in.Finding.LookbackDays)
		}},
		"finding_active": {custom: true, run: func(in CheckInput, _ map[string]string) (string, Text) {
			if in.Finding.Active {
				return StatusPass, text("Nguồn vẫn đưa ra đề xuất này.", "The source still makes this recommendation.")
			}
			return StatusFail, text("Nguồn không còn đưa ra đề xuất này: tài nguyên có thể đã đổi.",
				"The source no longer makes this recommendation: the resource may have changed.")
		}},
		"gp3_performance": {run: gp3Performance},
	}
}

func describe(rs []Relation) string {
	parts := make([]string, 0, len(rs))
	for i, r := range rs {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("+%d", len(rs)-3))
			break
		}
		parts = append(parts, r.ID)
	}
	return strings.Join(parts, ", ")
}

// Limits of gp3 volumes (Amazon EBS User Guide, General Purpose SSD volumes).
const (
	gp3BaselineIOPS       = 3000
	gp3BaselineThroughput = 125
	gp3MaxIOPS            = 80000
	gp3MaxThroughput      = 2000
	gp3IOPSPerGiB         = 500
	gp3IOPSPerThroughput  = 4 // 0.25 MiB/s per provisioned IOPS
)

// gp3Performance checks the requested IOPS and throughput against the gp3
// limits for the volume's size.
func gp3Performance(in CheckInput, _ map[string]string) (string, Text) {
	sizeText, ok := in.Facts.Attr("volume.size_gib")
	size, errSize := strconv.ParseInt(sizeText, 10, 64)
	iops, errIOPS := strconv.ParseInt(in.Vars["target_iops"], 10, 64)
	throughput, errThroughput := strconv.ParseInt(in.Vars["target_throughput"], 10, 64)
	if !ok || errSize != nil || errIOPS != nil || errThroughput != nil {
		return StatusUnknown, text("Chưa đủ dữ liệu để kiểm IOPS và throughput.", "Not enough data to check IOPS and throughput.")
	}
	maxIOPS := min(int64(gp3MaxIOPS), max(int64(gp3BaselineIOPS), size*gp3IOPSPerGiB))
	maxThroughput := min(int64(gp3MaxThroughput), iops/gp3IOPSPerThroughput)
	switch {
	case iops < gp3BaselineIOPS || iops > maxIOPS:
		return StatusFail, text("IOPS %d ngoài khoảng %d đến %d của volume %d GiB.", "IOPS %d is outside %d to %d for a %d GiB volume.",
			iops, gp3BaselineIOPS, maxIOPS, size, iops, gp3BaselineIOPS, maxIOPS, size)
	case throughput < gp3BaselineThroughput || throughput > maxThroughput:
		return StatusFail, text("Throughput %d MiB/s ngoài khoảng %d đến %d với %d IOPS.", "Throughput %d MiB/s is outside %d to %d at %d IOPS.",
			throughput, gp3BaselineThroughput, maxThroughput, iops, throughput, gp3BaselineThroughput, maxThroughput, iops)
	}
	return StatusPass, text("%d IOPS và %d MiB/s nằm trong giới hạn gp3.", "%d IOPS and %d MiB/s are within the gp3 limits.", iops, throughput, iops, throughput)
}

// runCheck evaluates one check of a definition. managed selects the level
// that applies right before an automation.
func runCheck(ref CheckRef, in CheckInput, managed bool) CheckResult {
	res := CheckResult{ID: ref.ID, Level: ref.LevelFor(managed)}
	spec, ok := checks[ref.ID]
	if !ok {
		res.Status, res.Message = StatusUnknown, text("Check %s không tồn tại.", "Check %s does not exist.", ref.ID, ref.ID)
		return res
	}
	args := make(map[string]string, len(ref.Args))
	for k, v := range ref.Args {
		expanded, err := Expand(v, in.Vars)
		if err != nil {
			res.Status, res.Message = StatusUnknown, text("Thiếu giá trị cho check: %v.", "A value for the check is missing: %v.", err, err)
			return res
		}
		args[k] = expanded
	}
	if len(args) > 0 {
		res.Args = args
	}
	res.Status, res.Message = spec.run(in, args)
	// A playbook's own wording explains a failure better than the generic one.
	if res.Status == StatusFail && !ref.Message.empty() {
		res.Message = ref.Message
	}
	return res
}

// CustomChecks lists the checks a tenant's playbook may use.
func CustomChecks() []string {
	var out []string
	for id, c := range checks {
		if c.custom {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
