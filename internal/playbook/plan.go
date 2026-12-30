package playbook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// ErrUnresolved is returned when a plan cannot be built from what the
// inspector read: a parameter without a value, or an attribute that a
// template or the change needs and that was not read.
var ErrUnresolved = errors.New("playbook: cannot build the plan")

// Plan statuses that Build produces.
const (
	PlanReady   = "ready"
	PlanBlocked = "blocked"
)

// maxValueLength bounds every parameter value. Systems Manager accepts at
// most 512 characters per automation parameter value.
const maxValueLength = 512

// Change is the concrete change of a plan: the attributes of the resource
// when the plan was built, and their values after the change.
type Change struct {
	Before map[string]string `json:"before"`
	After  map[string]string `json:"after"`
}

// RenderedParameter is a parameter with its value, for display.
type RenderedParameter struct {
	Name  string `json:"name"`
	Title Text   `json:"title"`
	Value string `json:"value"`
}

// RenderedIncurred is a cost the change adds, as a quantity.
type RenderedIncurred struct {
	Component string `json:"component"`
	Quantity  string `json:"quantity"`
	Unit      string `json:"unit"`
	Note      Text   `json:"note,omitzero"`
}

// Rendered is the playbook with every placeholder replaced. A plan stores it,
// so the approved text can be read again after the library moved on.
type Rendered struct {
	Title             Text                `json:"title"`
	Summary           Text                `json:"summary"`
	Downtime          string              `json:"downtime"`
	DryRun            string              `json:"dry_run"`
	RollbackImmediate bool                `json:"rollback_immediate"`
	Parameters        []RenderedParameter `json:"parameters"`
	Attestations      []Attestation       `json:"attestations"`
	Steps             []Step              `json:"steps"`
	RollbackSteps     []Step              `json:"rollback_steps"`
	VerifySteps       []Step              `json:"verify_steps"`
	Verification      Verification        `json:"verification"`
	Automation        *Automation         `json:"automation,omitempty"`
	IaC               []IaCHint           `json:"iac"`
	Notes             []Text              `json:"notes"`
}

// Savings keeps the three numbers of a plan apart: the provider's estimate,
// the cost the change adds (quantities, not money) and notes. Realized
// savings come later, from the cost data, in the ticket's follow-ups.
type Savings struct {
	EstimatedMonthly money.Decimal      `json:"estimated_monthly"`
	Currency         string             `json:"currency"`
	NoSavings        bool               `json:"no_savings"`
	Incurred         []RenderedIncurred `json:"incurred"`
	Notes            []Text             `json:"notes"`
}

// BuildInput is what a plan is built from.
type BuildInput struct {
	Definition   Definition
	Target       Target
	Facts        Facts
	Finding      FindingInfo
	Cond         Conditions
	Parameters   map[string]string // values the proposer gave
	Attestations []string          // IDs the proposer confirmed
	Now          time.Time
}

// Plan is the result of Build.
type Plan struct {
	Status       string
	Parameters   map[string]string
	Attestations []string
	Change       Change
	Checks       []CheckResult
	Rendered     Rendered
	Savings      Savings
	Hash         string
}

// CheckInputs validates what a proposer sends before anything is read:
// every confirmation the playbook asks for, and well-formed values for the
// parameters given. Values that need the resource (limits by volume size)
// are checked when the plan is built.
func CheckInputs(d Definition, params map[string]string, attestations []string) error {
	for _, a := range d.Attestations {
		if !slices.Contains(attestations, a.ID) {
			return invalid("the confirmation %q is required", a.ID)
		}
	}
	for _, id := range attestations {
		if !slices.ContainsFunc(d.Attestations, func(a Attestation) bool { return a.ID == id }) {
			return invalid("the playbook has no confirmation %q", id)
		}
	}
	if err := CheckValues(d, params); err != nil {
		return err
	}
	for _, p := range d.Parameters {
		if _, given := params[p.Name]; !given && p.Required && p.Source == sourceInput && p.Default == "" {
			return invalid("the parameter %q is required", p.Name)
		}
	}
	return nil
}

// CheckValues validates parameter values of a playbook, without requiring
// that every parameter has one.
func CheckValues(d Definition, params map[string]string) error {
	for name, v := range params {
		i := slices.IndexFunc(d.Parameters, func(p Parameter) bool { return p.Name == name })
		if i < 0 {
			return invalid("the playbook has no parameter %q", name)
		}
		if _, err := d.Parameters[i].check(v); err != nil {
			return err
		}
	}
	return nil
}

// check validates a value and returns its canonical form.
func (p Parameter) check(v string) (string, error) {
	if len(v) > maxValueLength {
		return "", invalid("parameter %s is longer than %d characters", p.Name, maxValueLength)
	}
	switch p.Type {
	case paramInt:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return "", invalid("parameter %s must be an integer", p.Name)
		}
		if n < *p.Min || n > *p.Max {
			return "", invalid("parameter %s must be between %d and %d", p.Name, *p.Min, *p.Max)
		}
		return strconv.FormatInt(n, 10), nil
	case paramEnum:
		if !slices.Contains(p.Allowed, v) {
			return "", invalid("parameter %s must be one of: %s", p.Name, strings.Join(p.Allowed, ", "))
		}
	case paramString:
		if p.Pattern != "" {
			re, err := regexp.Compile(p.Pattern)
			if err != nil || !re.MatchString(v) {
				return "", invalid("parameter %s does not match %s", p.Name, p.Pattern)
			}
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return "", invalid("parameter %s has control characters", p.Name)
		}
	}
	return v, nil
}

func baseVars(t Target, f Facts) map[string]string {
	vars := map[string]string{
		"resource_id": t.ResourceID, "resource_name": t.Name(), "resource_type": t.ResourceType,
		"account_id": t.AccountID, "region": t.Region, "provider": t.Provider,
		"fact:state": f.State, ExecutionIDField: "{{" + ExecutionIDField + "}}",
	}
	for k, v := range f.Attrs {
		vars["fact:"+k] = v
	}
	return vars
}

func unresolved(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnresolved, fmt.Sprintf(format, args...))
}

// Build makes the plan of a playbook for one resource. It returns ErrInvalid
// for inputs the proposer must fix and ErrUnresolved when the resource's
// state does not let the plan be built.
func Build(in BuildInput) (Plan, error) {
	d := in.Definition
	if err := CheckInputs(d, in.Parameters, in.Attestations); err != nil {
		return Plan{}, err
	}
	p := Plan{Attestations: slices.Clone(in.Attestations), Parameters: map[string]string{},
		Change: Change{Before: map[string]string{}, After: map[string]string{}}}
	sort.Strings(p.Attestations)
	if p.Attestations == nil {
		p.Attestations = []string{}
	}
	vars := baseVars(in.Target, in.Facts)
	check := CheckInput{Target: in.Target, Facts: in.Facts, Finding: in.Finding, Cond: in.Cond, Vars: vars, Now: in.Now}
	p.Savings = Savings{EstimatedMonthly: in.Finding.MonthlySavings.Round(2, money.HalfEven), Currency: in.Finding.Currency,
		NoSavings: d.NoSavings, Incurred: []RenderedIncurred{}, Notes: []Text{}}
	if d.NoSavings {
		p.Savings.EstimatedMonthly = money.Decimal{}
	}
	p.Rendered = Rendered{Title: d.Title, Summary: d.Summary, Downtime: d.Downtime, DryRun: d.DryRun, RollbackImmediate: d.RollbackImmediate,
		Parameters: []RenderedParameter{}, Attestations: slices.Clone(d.Attestations), Steps: []Step{}, RollbackSteps: []Step{},
		VerifySteps: []Step{}, IaC: []IaCHint{}, Notes: []Text{}}
	if p.Rendered.Attestations == nil {
		p.Rendered.Attestations = []Attestation{}
	}

	// A resource that is gone has no state to build a change from: the plan
	// is blocked by its checks and carries nothing to approve.
	if !in.Facts.Exists {
		for k, v := range in.Parameters {
			p.Parameters[k] = v
		}
		p.Checks = runChecks(d.Checks, check, false)
		p.Status = PlanBlocked
		p.Hash = Hash(d, in.Target, p.Parameters, p.Attestations, p.Change, nil)
		return p, nil
	}

	h := hooks[d.ID]
	var defaults map[string]string
	if h.defaults != nil {
		defaults = h.defaults(check)
	}
	for _, param := range d.Parameters {
		v, ok := in.Parameters[param.Name]
		if !ok {
			v, ok = defaults[param.Name]
		}
		if !ok && param.Default != "" {
			expanded, err := Expand(param.Default, vars)
			if err != nil {
				return Plan{}, unresolved("default of parameter %s: %v", param.Name, err)
			}
			v, ok = expanded, true
		}
		if !ok {
			if param.Required {
				return Plan{}, unresolved("parameter %s has no value and none could be derived from the resource", param.Name)
			}
			continue
		}
		canonical, err := param.check(v)
		if err != nil {
			return Plan{}, err
		}
		p.Parameters[param.Name] = canonical
		vars[param.Name] = canonical
		p.Rendered.Parameters = append(p.Rendered.Parameters, RenderedParameter{Name: param.Name, Title: param.Title, Value: canonical})
	}
	// Optional parameters without a value render as empty text.
	for _, param := range d.Parameters {
		if _, ok := vars[param.Name]; !ok {
			vars[param.Name] = ""
		}
	}
	if h.calc != nil {
		calc, notes := h.calc(check)
		for k, v := range calc {
			vars["calc:"+k] = v
		}
		p.Savings.Notes = append(p.Savings.Notes, notes...)
	}

	p.Checks = runChecks(d.Checks, check, false)

	for _, a := range d.Change.Before {
		v, ok := in.Facts.Attr(a)
		if !ok {
			return Plan{}, unresolved("the attribute %s of the resource was not read", a)
		}
		p.Change.Before[a] = v
	}
	for a, tmpl := range d.Change.After {
		v, err := Expand(tmpl, vars)
		if err != nil {
			return Plan{}, unresolved("change.after.%s: %v", a, err)
		}
		p.Change.After[a] = v
	}

	var err error
	if p.Rendered.Steps, err = renderSteps(d.Steps, vars); err != nil {
		return Plan{}, err
	}
	if p.Rendered.RollbackSteps, err = renderSteps(d.RollbackSteps, vars); err != nil {
		return Plan{}, err
	}
	if p.Rendered.VerifySteps, err = renderSteps(d.VerifySteps, vars); err != nil {
		return Plan{}, err
	}
	if p.Rendered.Verification, err = renderVerification(d.Verification, vars); err != nil {
		return Plan{}, err
	}
	if d.Automation != nil {
		a := Automation{Mechanism: d.Automation.Mechanism}
		if a.Apply, err = renderRef(d.Automation.Apply, vars); err != nil {
			return Plan{}, err
		}
		if d.Automation.Rollback != nil {
			r, err := renderRef(*d.Automation.Rollback, vars)
			if err != nil {
				return Plan{}, err
			}
			a.Rollback = &r
		}
		p.Rendered.Automation = &a
	}
	for _, hint := range d.IaC {
		props, err := expandMap(hint.Properties, vars, "iac")
		if err != nil {
			return Plan{}, err
		}
		p.Rendered.IaC = append(p.Rendered.IaC, IaCHint{Tool: hint.Tool, Resource: hint.Resource, Properties: props})
	}
	for _, n := range d.Notes {
		note, err := expandText(n, vars)
		if err != nil {
			return Plan{}, unresolved("notes: %v", err)
		}
		p.Rendered.Notes = append(p.Rendered.Notes, note)
	}
	for _, c := range d.Incurred {
		q, err := Expand(c.Quantity, vars)
		if err != nil {
			return Plan{}, unresolved("incurred.%s: %v", c.Component, err)
		}
		// A component the plan does not use (no IOPS above the baseline) is left out.
		if q == "" || q == "0" {
			continue
		}
		p.Savings.Incurred = append(p.Savings.Incurred, RenderedIncurred{Component: c.Component, Quantity: q, Unit: c.Unit, Note: c.Note})
	}

	p.Status = PlanReady
	if len(Blocking(p.Checks, false)) > 0 {
		p.Status = PlanBlocked
	}
	p.Hash = Hash(d, in.Target, p.Parameters, p.Attestations, p.Change, p.Rendered.Automation)
	return p, nil
}

func runChecks(refs []CheckRef, in CheckInput, managed bool) []CheckResult {
	out := make([]CheckResult, 0, len(refs))
	for _, ref := range refs {
		out = append(out, runCheck(ref, in, managed))
	}
	return out
}

func expandMap(m map[string]string, vars map[string]string, what string) (map[string]string, error) {
	out := make(map[string]string, len(m))
	for k, tmpl := range m {
		v, err := Expand(tmpl, vars)
		if err != nil {
			return nil, unresolved("%s.%s: %v", what, k, err)
		}
		out[k] = v
	}
	return out, nil
}

func renderRef(r AutomationRef, vars map[string]string) (AutomationRef, error) {
	params, err := expandMap(r.Parameters, vars, "automation."+r.Name)
	if err != nil {
		return AutomationRef{}, err
	}
	for k, v := range params {
		if len(v) > maxValueLength {
			return AutomationRef{}, unresolved("automation parameter %s of %s is longer than %d characters", k, r.Name, maxValueLength)
		}
	}
	return AutomationRef{Name: r.Name, Parameters: params}, nil
}

func renderVerification(v Verification, vars map[string]string) (Verification, error) {
	out := Verification{NewerThanStart: slices.Clone(v.NewerThanStart)}
	for _, e := range v.Expect {
		values := make([]string, 0, len(e.Values))
		for _, tmpl := range e.Values {
			val, err := Expand(tmpl, vars)
			if err != nil {
				return Verification{}, unresolved("verification: %v", err)
			}
			values = append(values, val)
		}
		out.Expect = append(out.Expect, Expect{Attrs: slices.Clone(e.Attrs), Values: values})
	}
	if v.Cost != nil {
		c := CostFilter{ServiceCode: v.Cost.ServiceCode}
		for _, list := range []struct {
			from []string
			to   *[]string
		}{{v.Cost.Usage, &c.Usage}, {v.Cost.Incurred, &c.Incurred}} {
			for _, tmpl := range list.from {
				val, err := Expand(tmpl, vars)
				if err != nil {
					return Verification{}, unresolved("verification.cost: %v", err)
				}
				*list.to = append(*list.to, val)
			}
		}
		out.Cost = &c
	}
	return out, nil
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@=+,%-]+$`)

// shellQuote quotes a value for a POSIX shell unless it is plainly safe. The
// commands of a plan are copied by people, so a value from a cloud API (a
// tag, a name) must never become shell syntax.
func shellQuote(v string) string {
	if shellSafe.MatchString(v) {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func renderSteps(steps []Step, vars map[string]string) ([]Step, error) {
	out := make([]Step, 0, len(steps))
	quoted := make(map[string]string, len(vars))
	for k, v := range vars {
		quoted[k] = shellQuote(v)
	}
	for i, s := range steps {
		text, err := expandText(s.Text, vars)
		if err != nil {
			return nil, unresolved("step %d: %v", i+1, err)
		}
		cmd, err := Expand(s.Command, quoted)
		if err != nil {
			return nil, unresolved("step %d: %v", i+1, err)
		}
		out = append(out, Step{Text: text, Command: cmd})
	}
	return out, nil
}

// Hash is the plan hash: the SHA-256 of the canonical JSON (sorted keys) of
// what an approval covers. It names the playbook version and its content
// hash, the one resource, the parameters, the confirmations, the change and
// the automation with its parameters. Check results and raw facts are
// evidence, not what is approved, and are left out.
func Hash(d Definition, t Target, params map[string]string, attestations []string, change Change, automation *Automation) string {
	if params == nil {
		params = map[string]string{}
	}
	if attestations == nil {
		attestations = []string{}
	}
	if change.Before == nil {
		change.Before = map[string]string{}
	}
	if change.After == nil {
		change.After = map[string]string{}
	}
	raw, err := json.Marshal(map[string]any{
		"playbook_id": d.ID, "playbook_version": d.Version, "playbook_hash": d.ContentHash(),
		"provider": t.Provider, "account_id": t.AccountID, "region": t.Region,
		"resource_type": t.ResourceType, "resource_id": t.ResourceID,
		"parameters": params, "attestations": attestations, "change": change, "automation": automation,
	})
	if err != nil {
		panic("playbook: plan is not serializable: " + err.Error())
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Kinds of an execution.
const (
	KindApply    = "apply"
	KindRollback = "rollback"
)

// Reasons a plan may not run, as stable codes.
const (
	ReasonResourceMissing = "resource_missing"
	ReasonResourceDrift   = "resource_drift"
	ReasonCheckFailed     = "check_failed"
	ReasonStaleEvidence   = "stale_evidence"
)

// RecheckInput is what the gate right before an automation looks at: the
// approved plan and the state of the resource as it is now.
type RecheckInput struct {
	Definition Definition
	Kind       string
	Target     Target
	Parameters map[string]string
	Change     Change
	Facts      Facts
	Finding    FindingInfo
	Cond       Conditions
	Now        time.Time
}

// Gate is the result of Recheck.
type Gate struct {
	OK     bool          `json:"ok"`
	Reason string        `json:"reason,omitempty"`
	Detail string        `json:"detail,omitempty"`
	Checks []CheckResult `json:"checks"`
}

// Recheck decides whether an approved plan may still run. An apply needs the
// resource to be in the state the plan recorded (change.before) and every
// blocking check to pass, with "could not be determined" counting as a
// failure. A rollback needs the state the apply produced (change.after) and
// the playbook's rollback checks.
func Recheck(in RecheckInput) Gate {
	d := in.Definition
	g := Gate{Checks: []CheckResult{}}
	if !in.Facts.Exists {
		g.Reason, g.Detail = ReasonResourceMissing, "the resource was not found"
		return g
	}
	want := in.Change.Before
	if in.Kind == KindRollback {
		want = in.Change.After
	}
	var drift []string
	for _, a := range sortedKeys(want) {
		got, ok := in.Facts.Attr(a)
		if !ok || got != want[a] {
			drift = append(drift, fmt.Sprintf("%s is %q, the plan expects %q", a, got, want[a]))
		}
	}
	if len(drift) > 0 {
		g.Reason, g.Detail = ReasonResourceDrift, strings.Join(drift, "; ")
		return g
	}
	vars := baseVars(in.Target, in.Facts)
	for k, v := range in.Parameters {
		vars[k] = v
	}
	check := CheckInput{Target: in.Target, Facts: in.Facts, Finding: in.Finding, Cond: in.Cond, Vars: vars, Now: in.Now}
	refs := d.Checks
	if in.Kind == KindRollback {
		// Undoing a change does not depend on the recommendation any more;
		// protection tags and the playbook's own conditions still apply.
		refs = slices.Concat([]CheckRef{checkExists, checkNotExcluded}, d.RollbackChecks)
	}
	g.Checks = runChecks(refs, check, true)
	if failed := Blocking(g.Checks, true); len(failed) > 0 {
		g.Reason = ReasonCheckFailed
		parts := make([]string, 0, len(failed))
		for _, r := range failed {
			if r.ID == "evidence_fresh" {
				g.Reason = ReasonStaleEvidence
			}
			parts = append(parts, r.ID+": "+r.Message.EN)
		}
		g.Detail = strings.Join(parts, "; ")
		return g
	}
	g.OK = true
	return g
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Results of a verification.
const (
	VerifyNone        = "none"
	VerifyPending     = "pending"
	VerifyPassed      = "passed"
	VerifyFailed      = "failed"
	VerifyUnavailable = "unavailable"
)

// VerifyItem is one comparison of a verification.
type VerifyItem struct {
	Attr string `json:"attr"`
	Want string `json:"want"`
	Got  string `json:"got"`
	OK   bool   `json:"ok"`
	Read bool   `json:"read"`
}

// VerifyResult is the outcome of comparing the resource with the plan.
type VerifyResult struct {
	Status string       `json:"status"`
	Items  []VerifyItem `json:"items"`
}

// VerifyOutcome compares the resource after an execution with the plan. An
// apply must show change.after (and what the playbook's verification
// expects); a rollback must show change.before. since is the start of the
// execution, for attributes that must be newer. Any mismatch fails; an
// attribute that could not be read makes the result unavailable.
func VerifyOutcome(kind string, change Change, v Verification, f Facts, since time.Time) VerifyResult {
	res := VerifyResult{Items: []VerifyItem{}}
	add := func(attr, want string, ok func(got string) bool) {
		got, read := f.Attr(attr)
		res.Items = append(res.Items, VerifyItem{Attr: attr, Want: want, Got: got, Read: read, OK: read && ok(got)})
	}
	if kind == KindRollback {
		if !f.Exists {
			res.Items = append(res.Items, VerifyItem{Attr: "exists", Want: "true", Got: "false", Read: true})
		}
		for _, a := range sortedKeys(change.Before) {
			want := change.Before[a]
			add(a, want, func(got string) bool { return got == want })
		}
		return res.finish()
	}
	gone := change.After["exists"] == "false"
	if !f.Exists {
		// A deleted resource has no other attribute to compare.
		res.Items = append(res.Items, VerifyItem{Attr: "exists", Want: strconv.FormatBool(!gone), Got: "false", Read: true, OK: gone})
		return res.finish()
	}
	covered := map[string]bool{}
	for _, e := range v.Expect {
		for _, a := range e.Attrs {
			covered[a] = true
		}
	}
	for _, a := range sortedKeys(change.After) {
		if covered[a] {
			continue
		}
		want := change.After[a]
		add(a, want, func(got string) bool { return got == want })
	}
	for _, e := range v.Expect {
		item := VerifyItem{Attr: strings.Join(e.Attrs, "|"), Want: strings.Join(e.Values, "|")}
		var seen []string
		for _, a := range e.Attrs {
			got, read := f.Attr(a)
			if !read {
				continue
			}
			item.Read = true
			seen = append(seen, got)
			if slices.Contains(e.Values, got) {
				item.OK = true
			}
		}
		item.Got = strings.Join(seen, "|")
		res.Items = append(res.Items, item)
	}
	for _, a := range v.NewerThanStart {
		add(a, "> "+since.UTC().Format(time.RFC3339), func(got string) bool {
			at, err := time.Parse(time.RFC3339, got)
			return err == nil && at.After(since)
		})
	}
	return res.finish()
}

func (r VerifyResult) finish() VerifyResult {
	r.Status = VerifyPassed
	for _, it := range r.Items {
		if it.Read && !it.OK {
			r.Status = VerifyFailed
			return r
		}
	}
	for _, it := range r.Items {
		if !it.Read {
			r.Status = VerifyUnavailable
			return r
		}
	}
	return r
}
