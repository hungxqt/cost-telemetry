package playbook

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	// Change windows name IANA time zones; the binary must not depend on the
	// host having a time zone database.
	_ "time/tzdata"
)

// Remediation modes. The deployment setting adds "off": the feature does not
// exist in that deployment.
const (
	ModeOff      = "off"
	ModeReadOnly = "read_only"
	ModeAssisted = "assisted"
	ModeManaged  = "managed"
)

func modeRank(m string) int {
	switch m {
	case ModeAssisted:
		return 1
	case ModeManaged:
		return 2
	}
	return 0 // off and read_only
}

// EffectiveMode is the lower of the deployment's mode and the tenant's: a
// tenant cannot get more than the deployment allows, and a deployment that
// allows managed remediation gives it to no tenant that did not opt in.
func EffectiveMode(deployment, tenant string) string {
	if deployment == ModeOff || deployment == "" {
		return ModeOff
	}
	if modeRank(tenant) < modeRank(deployment) {
		deployment = tenant
	}
	if modeRank(deployment) == 0 {
		return ModeReadOnly
	}
	return deployment
}

// Rule allows managed executions for what matches every field. An empty
// list does not restrict, except Playbooks: empty means every built-in
// playbook and no playbook of the tenant. A tenant's playbook must be named
// with its exact version, "custom.name@3".
type Rule struct {
	Providers     []string `json:"providers,omitempty"`
	Accounts      []string `json:"accounts,omitempty"`
	Environments  []string `json:"environments,omitempty"`
	Regions       []string `json:"regions,omitempty"`
	ResourceTypes []string `json:"resource_types,omitempty"`
	Playbooks     []string `json:"playbooks,omitempty"`
	MaxRisk       string   `json:"max_risk,omitempty"` // default low
}

// IaCPolicy says how resources managed by infrastructure as code are found
// and whether an automation may change them.
type IaCPolicy struct {
	TagKeys   []string `json:"tag_keys,omitempty"`
	OnManaged string   `json:"on_managed,omitempty"` // block (default) or warn
}

// Window is a weekly change window. When End is not after Start, the window
// runs past midnight into the next day.
type Window struct {
	Days     []string `json:"days"`
	Start    string   `json:"start"` // HH:MM
	End      string   `json:"end"`
	Timezone string   `json:"timezone"` // IANA name
}

// Freeze is a period, in whole days, in which no automation starts.
type Freeze struct {
	From     string `json:"from"` // YYYY-MM-DD, inclusive
	To       string `json:"to"`   // YYYY-MM-DD, inclusive
	Reason   string `json:"reason,omitempty"`
	Timezone string `json:"timezone,omitempty"` // default UTC
}

// Limits bound how much automation runs.
type Limits struct {
	MaxConcurrent       int `json:"max_concurrent"`
	MaxPerDay           int `json:"max_per_day"`
	MaxPerAccountPerDay int `json:"max_per_account_per_day"`
}

// Policy is a tenant's execution policy. The zero value, normalized, is
// read-only with the safe defaults.
type Policy struct {
	Mode                      string     `json:"mode"`
	Rules                     []Rule     `json:"rules"`
	EnvironmentTagKey         string     `json:"environment_tag_key"`
	NonProductionEnvironments []string   `json:"non_production_environments"`
	ExclusionTags             []TagMatch `json:"exclusion_tags"`
	IaC                       IaCPolicy  `json:"iac"`
	ChangeWindows             []Window   `json:"change_windows"`
	Freezes                   []Freeze   `json:"freezes"`
	Limits                    Limits     `json:"limits"`
	ApprovalTTLHours          int        `json:"approval_ttl_hours"`
	EvidenceMaxAgeHours       int        `json:"evidence_max_age_hours"`
	ExecutionTimeoutMinutes   int        `json:"execution_timeout_minutes"`
	RequireChangeRef          bool       `json:"require_change_ref"`
}

// ProtectTag is the exclusion tag of the default policy and of the customer
// templates: a resource that carries it is never changed.
const ProtectTag = "ct:protect"

// DefaultPolicy is the policy of a tenant that never saved one.
func DefaultPolicy() Policy { return Policy{}.Normalize() }

// Normalize fills in the defaults of unset fields.
func (p Policy) Normalize() Policy {
	if p.Mode == "" {
		p.Mode = ModeReadOnly
	}
	if p.Rules == nil {
		p.Rules = []Rule{}
	}
	if p.EnvironmentTagKey == "" {
		p.EnvironmentTagKey = "environment"
	}
	if p.NonProductionEnvironments == nil {
		p.NonProductionEnvironments = []string{"dev", "test", "sandbox"}
	}
	if p.ExclusionTags == nil {
		p.ExclusionTags = []TagMatch{{Key: ProtectTag}}
	}
	if p.IaC.OnManaged == "" {
		p.IaC.OnManaged = LevelBlock
	}
	if p.IaC.TagKeys == nil {
		p.IaC.TagKeys = []string{}
	}
	if p.ChangeWindows == nil {
		p.ChangeWindows = []Window{}
	}
	if p.Freezes == nil {
		p.Freezes = []Freeze{}
	}
	if p.Limits.MaxConcurrent == 0 {
		p.Limits.MaxConcurrent = 2
	}
	if p.Limits.MaxPerDay == 0 {
		p.Limits.MaxPerDay = 20
	}
	if p.Limits.MaxPerAccountPerDay == 0 {
		p.Limits.MaxPerAccountPerDay = 10
	}
	if p.ApprovalTTLHours == 0 {
		p.ApprovalTTLHours = 72
	}
	if p.EvidenceMaxAgeHours == 0 {
		p.EvidenceMaxAgeHours = 48
	}
	if p.ExecutionTimeoutMinutes == 0 {
		p.ExecutionTimeoutMinutes = 60
	}
	return p
}

// Conditions returns the parts of the policy that checks use.
func (p Policy) Conditions() Conditions {
	return Conditions{ExclusionTags: p.ExclusionTags, IaCTagKeys: p.IaC.TagKeys, EnvironmentTagKey: p.EnvironmentTagKey,
		NonProduction: p.NonProductionEnvironments, EvidenceMaxAgeHours: p.EvidenceMaxAgeHours}
}

var (
	clockPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	refPattern   = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*){1,4}(@[1-9][0-9]{0,5})?$`)
	weekdays     = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func bounded(values []string, limit, length int, what string) error {
	if len(values) > limit {
		return invalid("%s has more than %d entries", what, limit)
	}
	for _, v := range values {
		if v == "" || len(v) > length || strings.TrimSpace(v) != v {
			return invalid("%s has an empty, padded or too long entry", what)
		}
	}
	return nil
}

// Validate checks a normalized policy.
func (p Policy) Validate() error {
	if !slices.Contains([]string{ModeReadOnly, ModeAssisted, ModeManaged}, p.Mode) {
		return invalid("mode must be read_only, assisted or managed")
	}
	if len(p.Rules) > 50 {
		return invalid("at most 50 rules")
	}
	for i, r := range p.Rules {
		what := fmt.Sprintf("rules[%d]", i)
		for name, list := range map[string][]string{"accounts": r.Accounts, "environments": r.Environments, "regions": r.Regions,
			"resource_types": r.ResourceTypes} {
			if err := bounded(list, 200, 256, what+"."+name); err != nil {
				return err
			}
		}
		for _, v := range r.Providers {
			if !slices.Contains([]string{"aws", "azure", "gcp"}, v) {
				return invalid("%s.providers: unknown provider %q", what, v)
			}
		}
		if len(r.Playbooks) > 100 {
			return invalid("%s.playbooks has more than 100 entries", what)
		}
		for _, v := range r.Playbooks {
			if !refPattern.MatchString(v) {
				return invalid("%s.playbooks: %q is not a playbook ID", what, v)
			}
			// A tenant's playbook is allowed one exact version at a time, so
			// that registering a new version never widens what may run.
			if strings.HasPrefix(v, "custom.") && !strings.Contains(v, "@") {
				return invalid("%s.playbooks: %q must name a version, for example %s@1", what, v, v)
			}
		}
		if r.MaxRisk != "" && !slices.Contains([]string{RiskLow, RiskMedium, RiskHigh}, r.MaxRisk) {
			return invalid("%s.max_risk must be low, medium or high", what)
		}
	}
	if len(p.EnvironmentTagKey) > 128 {
		return invalid("environment_tag_key is too long")
	}
	if err := bounded(p.NonProductionEnvironments, 50, 64, "non_production_environments"); err != nil {
		return err
	}
	for _, e := range p.NonProductionEnvironments {
		if e != strings.ToLower(e) {
			return invalid("non_production_environments must be lower case: %q", e)
		}
	}
	if len(p.ExclusionTags) > 50 {
		return invalid("at most 50 exclusion tags")
	}
	for _, tag := range p.ExclusionTags {
		if tag.Key == "" || len(tag.Key) > 256 || len(tag.Value) > 256 {
			return invalid("exclusion tags need a key of 1-256 characters")
		}
	}
	if err := bounded(p.IaC.TagKeys, 20, 256, "iac.tag_keys"); err != nil {
		return err
	}
	if p.IaC.OnManaged != LevelBlock && p.IaC.OnManaged != LevelWarn {
		return invalid("iac.on_managed must be block or warn")
	}
	if len(p.ChangeWindows) > 20 {
		return invalid("at most 20 change windows")
	}
	for i, w := range p.ChangeWindows {
		if len(w.Days) == 0 || len(w.Days) > 7 {
			return invalid("change_windows[%d] needs 1-7 days", i)
		}
		for _, d := range w.Days {
			if !slices.Contains(weekdays, d) {
				return invalid("change_windows[%d]: day %q must be one of %s", i, d, strings.Join(weekdays, ", "))
			}
		}
		if !clockPattern.MatchString(w.Start) || !clockPattern.MatchString(w.End) || w.Start == w.End {
			return invalid("change_windows[%d]: start and end must be different HH:MM times", i)
		}
		if _, err := time.LoadLocation(w.Timezone); err != nil || w.Timezone == "" || w.Timezone == "Local" {
			return invalid("change_windows[%d]: timezone must be an IANA name such as Asia/Ho_Chi_Minh", i)
		}
	}
	if len(p.Freezes) > 50 {
		return invalid("at most 50 freezes")
	}
	for i, f := range p.Freezes {
		from, err1 := time.Parse(time.DateOnly, f.From)
		to, err2 := time.Parse(time.DateOnly, f.To)
		if err1 != nil || err2 != nil || to.Before(from) {
			return invalid("freezes[%d]: from and to must be dates (YYYY-MM-DD) with from <= to", i)
		}
		if len(f.Reason) > 200 {
			return invalid("freezes[%d]: reason is too long", i)
		}
		if f.Timezone != "" {
			if _, err := time.LoadLocation(f.Timezone); err != nil || f.Timezone == "Local" {
				return invalid("freezes[%d]: timezone must be an IANA name", i)
			}
		}
	}
	l := p.Limits
	if l.MaxConcurrent < 1 || l.MaxConcurrent > 50 || l.MaxPerDay < 1 || l.MaxPerDay > 1000 ||
		l.MaxPerAccountPerDay < 1 || l.MaxPerAccountPerDay > 1000 {
		return invalid("limits: max_concurrent 1-50, max_per_day and max_per_account_per_day 1-1000")
	}
	switch {
	case p.ApprovalTTLHours < 1 || p.ApprovalTTLHours > 720:
		return invalid("approval_ttl_hours must be between 1 and 720 (30 days)")
	case p.EvidenceMaxAgeHours < 1 || p.EvidenceMaxAgeHours > 720:
		return invalid("evidence_max_age_hours must be between 1 and 720")
	case p.ExecutionTimeoutMinutes < 5 || p.ExecutionTimeoutMinutes > 1440:
		return invalid("execution_timeout_minutes must be between 5 and 1440")
	}
	return nil
}

// Reasons a policy denies an execution, as stable codes. They are stored in
// the execution and the audit log and shown to users.
const (
	DenyDeployment    = "deployment_mode"
	DenyTenantMode    = "tenant_mode"
	DenyKillSwitch    = "kill_switch"
	DenyNoAutomation  = "no_automation"
	DenyExcludedTag   = "excluded_tag"
	DenyIaCManaged    = "iac_managed"
	DenyNoRule        = "no_rule"
	DenyOutsideWindow = "outside_window"
	DenyFrozen        = "frozen"
	DenyConcurrent    = "limit_concurrent"
	DenyDaily         = "limit_daily"
	DenyAccountDaily  = "limit_account_daily"
	DenyChangeRef     = "change_ref_required"
)

// Usage is how much automation the tenant ran, for the limits. The
// execution being evaluated is not counted.
type Usage struct {
	Concurrent     int
	LastDay        int
	AccountLastDay int
}

// EvalInput is what Evaluate decides on.
type EvalInput struct {
	DeploymentMode string
	Policy         Policy
	KillSwitch     bool
	Definition     Definition
	Kind           string
	Target         Target
	Facts          Facts
	Usage          Usage
	ChangeRef      string
	Now            time.Time
}

// Decision is the result of Evaluate.
type Decision struct {
	Allowed  bool     `json:"allowed"`
	Reason   string   `json:"reason,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func deny(reason, format string, args ...any) Decision {
	return Decision{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

func allows(list []string, v string) bool { return len(list) == 0 || slices.Contains(list, v) }

func (r Rule) matches(d Definition, t Target, env string, hasEnv bool) bool {
	risk := r.MaxRisk
	if risk == "" {
		risk = RiskLow
	}
	switch {
	case !allows(r.Providers, t.Provider), !allows(r.Accounts, t.AccountID), !allows(r.Regions, t.Region),
		!allows(r.ResourceTypes, t.ResourceType):
		return false
	case len(r.Environments) > 0 && (!hasEnv || !slices.Contains(r.Environments, env)):
		return false
	case RiskRank(d.Risk) > RiskRank(risk):
		return false
	}
	if len(r.Playbooks) == 0 {
		return d.Origin() == OriginBuiltin
	}
	if d.Origin() == OriginCustom {
		return slices.Contains(r.Playbooks, d.Ref())
	}
	return slices.Contains(r.Playbooks, d.ID) || slices.Contains(r.Playbooks, d.Ref())
}

// Evaluate decides whether a managed execution may start. It is a pure
// function: the API calls it when the execution is requested and the engine
// calls it again right before the automation starts, with the resource's
// current state. The default is to deny.
func Evaluate(in EvalInput) Decision {
	p := in.Policy
	switch {
	case in.DeploymentMode != ModeManaged:
		return deny(DenyDeployment, "managed remediation is not enabled in this deployment")
	case p.Mode != ModeManaged:
		return deny(DenyTenantMode, "the tenant's execution policy is %s", p.Mode)
	case in.KillSwitch:
		return deny(DenyKillSwitch, "the kill switch is on")
	case !in.Definition.Managed() || (in.Kind == KindRollback && in.Definition.Automation.Rollback == nil):
		return deny(DenyNoAutomation, "playbook %s has no automation for %s", in.Definition.Ref(), in.Kind)
	}
	if m, ok := Excluded(p.ExclusionTags, in.Facts); ok {
		return deny(DenyExcludedTag, "the resource carries the exclusion tag %s", m.Key)
	}
	var out Decision
	if by, ok := IaCManaged(p.IaC.TagKeys, in.Facts); ok {
		if p.IaC.OnManaged != LevelWarn {
			return deny(DenyIaCManaged, "the resource is managed by infrastructure as code (%s)", by)
		}
		out.Warnings = append(out.Warnings, DenyIaCManaged)
	}
	env, hasEnv := Environment(p.EnvironmentTagKey, in.Facts)
	if !slices.ContainsFunc(p.Rules, func(r Rule) bool { return r.matches(in.Definition, in.Target, env, hasEnv) }) {
		return deny(DenyNoRule, "no rule of the policy allows %s on %s in account %s, Region %s, environment %q",
			in.Definition.Ref(), in.Target.ResourceType, in.Target.AccountID, in.Target.Region, env)
	}
	if f, ok := p.frozen(in.Now); ok {
		return deny(DenyFrozen, "change freeze from %s to %s: %s", f.From, f.To, f.Reason)
	}
	if len(p.ChangeWindows) > 0 && !slices.ContainsFunc(p.ChangeWindows, func(w Window) bool { return w.contains(in.Now) }) {
		return deny(DenyOutsideWindow, "now is outside every change window of the policy")
	}
	switch {
	case in.Usage.Concurrent >= p.Limits.MaxConcurrent:
		return deny(DenyConcurrent, "%d executions are running; the policy allows %d at a time", in.Usage.Concurrent, p.Limits.MaxConcurrent)
	case in.Usage.LastDay >= p.Limits.MaxPerDay:
		return deny(DenyDaily, "%d executions in the last 24 hours; the policy allows %d", in.Usage.LastDay, p.Limits.MaxPerDay)
	case in.Usage.AccountLastDay >= p.Limits.MaxPerAccountPerDay:
		return deny(DenyAccountDaily, "%d executions in account %s in the last 24 hours; the policy allows %d",
			in.Usage.AccountLastDay, in.Target.AccountID, p.Limits.MaxPerAccountPerDay)
	case p.RequireChangeRef && strings.TrimSpace(in.ChangeRef) == "":
		return deny(DenyChangeRef, "the policy requires the customer's change ticket")
	}
	out.Allowed = true
	return out
}

func clock(s string) int {
	t, _ := time.Parse("15:04", s)
	return t.Hour()*60 + t.Minute()
}

func (w Window) contains(now time.Time) bool {
	loc, err := time.LoadLocation(w.Timezone)
	if err != nil {
		return false
	}
	local := now.In(loc)
	minute := local.Hour()*60 + local.Minute()
	today := weekdays[local.Weekday()]
	yesterday := weekdays[(int(local.Weekday())+6)%7]
	start, end := clock(w.Start), clock(w.End)
	if start < end {
		return slices.Contains(w.Days, today) && minute >= start && minute < end
	}
	// Past midnight: the window belongs to the day it starts on.
	return (slices.Contains(w.Days, today) && minute >= start) || (slices.Contains(w.Days, yesterday) && minute < end)
}

func (p Policy) frozen(now time.Time) (Freeze, bool) {
	for _, f := range p.Freezes {
		loc := time.UTC
		if f.Timezone != "" {
			l, err := time.LoadLocation(f.Timezone)
			if err != nil {
				return f, true // an unreadable freeze fails closed
			}
			loc = l
		}
		day := now.In(loc).Format(time.DateOnly)
		if day >= f.From && day <= f.To {
			return f, true
		}
	}
	return Freeze{}, false
}

// TouchesManaged reports whether moving from the active policy to next
// needs a second person: either side allows automation.
func TouchesManaged(active, next Policy) bool {
	return active.Mode == ModeManaged || next.Mode == ModeManaged
}
