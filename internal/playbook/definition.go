// Package playbook models Optimization Playbooks (ADR-0017): versioned
// definitions of how one kind of optimization recommendation is carried
// out, the plan that binds a definition to one resource, the tenant's
// execution policy and the state machine of an execution.
//
// The package is pure: it reads no database and calls no cloud. Resource
// state arrives as Facts from a provider's inspector, so the same checks,
// parameters and verification serve every cloud.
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
)

// ErrInvalid is returned for a definition or input that fails validation.
var ErrInvalid = errors.New("playbook: invalid")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Text is a string in the two languages of the product.
type Text struct {
	VI string `json:"vi"`
	EN string `json:"en"`
}

// In returns the text in lang, English when the language has none.
func (t Text) In(lang string) string {
	if lang == "vi" && t.VI != "" {
		return t.VI
	}
	if t.EN != "" {
		return t.EN
	}
	return t.VI
}

func (t Text) empty() bool { return t.VI == "" && t.EN == "" }

// Risk levels, in increasing order.
const (
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

// RiskRank orders risks; unknown values rank highest.
func RiskRank(r string) int {
	switch r {
	case RiskLow:
		return 0
	case RiskMedium:
		return 1
	case RiskHigh:
		return 2
	}
	return 3
}

// Reversibility says how a change is undone. The four classes are kept
// apart on purpose: an automatic rollback, a manual restore, an action that
// only compensates, and a change that cannot be undone are different promises.
const (
	ReverseAutomatic    = "automatic"
	ReverseManual       = "manual"
	ReverseCompensating = "compensating"
	ReverseIrreversible = "irreversible"
)

// DryRun says what a provider can check before the change. Precondition
// checks of this product are never called a dry run.
const (
	DryRunNone            = "none"
	DryRunPermissionCheck = "permission_check"
	DryRunProvider        = "provider"
)

// Downtime caused by the change.
const (
	DowntimeNone    = "none"
	DowntimeRestart = "restart"
	DowntimeOutage  = "outage"
)

// Automation mechanisms of the providers.
const (
	MechanismAWSSSM       = "aws_ssm_automation"
	MechanismAzureRunbook = "azure_automation_runbook"
	MechanismGCPWorkflow  = "gcp_workflow" //nolint:gosec // G101: the name of a mechanism, not a credential
)

// Origins of a playbook.
const (
	OriginBuiltin = "builtin"
	OriginCustom  = "custom"
)

// Levels of a check.
const (
	LevelBlock = "block"
	LevelWarn  = "warn"
)

const (
	paramString   = "string"
	paramInt      = "integer"
	paramEnum     = "enum"
	sourceInput   = "input"
	sourceDerived = "derived"
)

// Applies names a kind of recommendation: a resource type and an action
// type of a finding.
type Applies struct {
	ResourceType string `json:"resource_type"`
	ActionType   string `json:"action_type"`
}

// Parameter is a value the plan fixes. Every value is text; integers are
// validated and kept in their decimal form, so a plan hashes the same
// everywhere.
type Parameter struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"` // string, integer or enum
	Required bool     `json:"required,omitempty"`
	Source   string   `json:"source,omitempty"` // derived (default) or input
	Pattern  string   `json:"pattern,omitempty"`
	Min      *int64   `json:"min,omitempty"`
	Max      *int64   `json:"max,omitempty"`
	Allowed  []string `json:"allowed,omitempty"`
	Default  string   `json:"default,omitempty"` // may hold placeholders
	Title    Text     `json:"title"`
}

// Attestation is a statement the proposer must confirm because no check can
// establish it (for example: the instance is not a standby).
type Attestation struct {
	ID   string `json:"id"`
	Text Text   `json:"text"`
}

// CheckRef runs a built-in check. Level is block or warn; Args are the
// check's arguments, and Message replaces the check's own text.
// ManagedLevel, when set, is the level right before a managed execution: a
// check that only warns in a plan (stale evidence) can block an automation.
type CheckRef struct {
	ID           string            `json:"id"`
	Level        string            `json:"level"`
	ManagedLevel string            `json:"managed_level,omitempty"`
	Args         map[string]string `json:"args,omitempty"`
	Message      Text              `json:"message,omitzero"`
}

// LevelFor returns the level of the check, for a plan or (managed) right
// before an automation.
func (c CheckRef) LevelFor(managed bool) string {
	if managed && c.ManagedLevel != "" {
		return c.ManagedLevel
	}
	return c.Level
}

// Step is one manual step, with an optional command to copy.
type Step struct {
	Text    Text   `json:"text"`
	Command string `json:"command,omitempty"`
}

// ChangeSpec declares the concrete change: the attributes whose current
// values are recorded as the state before (and compared again right before
// an execution), and the attributes after the change.
type ChangeSpec struct {
	Before []string          `json:"before"`
	After  map[string]string `json:"after"` // attribute -> value, may hold placeholders
}

// Expect passes when any of Attrs has any of Values.
type Expect struct {
	Attrs  []string `json:"attrs"`
	Values []string `json:"values"`
}

// CostFilter narrows the follow-up's cost comparison to the usage types the
// change moves, and names those where the change adds cost.
type CostFilter struct {
	ServiceCode string   `json:"service_code"`
	Usage       []string `json:"usage"`              // SQL LIKE patterns of usage types
	Incurred    []string `json:"incurred,omitempty"` // patterns of the cost the change adds
}

// Verification says how the result is checked after the change. Every
// attribute of ChangeSpec.After must have its value, except those an Expect
// entry names: for these the entry decides (a new instance class may still
// be pending until the maintenance window).
type Verification struct {
	Expect []Expect `json:"expect,omitempty"`
	// NewerThanStart lists time attributes (RFC 3339) that must be later
	// than the start of the execution.
	NewerThanStart []string    `json:"newer_than_start,omitempty"`
	Cost           *CostFilter `json:"cost,omitempty"`
}

// Incurred is a cost the change adds, as a quantity. The product has no
// price list, so it is never turned into money here.
type Incurred struct {
	Component string `json:"component"`
	Quantity  string `json:"quantity"` // may hold placeholders
	Unit      string `json:"unit"`
	Note      Text   `json:"note,omitzero"`
}

// AutomationRef names an automation owned by the customer and maps its
// parameters to values, which may hold placeholders.
type AutomationRef struct {
	Name       string            `json:"name"`
	Parameters map[string]string `json:"parameters,omitempty"`
}

// Automation binds a playbook to a provider mechanism. A playbook without it
// is assisted only.
type Automation struct {
	Mechanism string         `json:"mechanism"`
	Apply     AutomationRef  `json:"apply"`
	Rollback  *AutomationRef `json:"rollback,omitempty"`
}

// IaCHint maps the change to properties of an infrastructure-as-code
// resource, for resources that IaC manages.
type IaCHint struct {
	Tool       string            `json:"tool"` // terraform or cloudformation
	Resource   string            `json:"resource"`
	Properties map[string]string `json:"properties"`
}

// Definition is one version of a playbook.
type Definition struct {
	ID                string        `json:"id"`
	Version           int           `json:"version"`
	Provider          string        `json:"provider"`
	AppliesTo         []Applies     `json:"applies_to"`
	Title             Text          `json:"title"`
	Summary           Text          `json:"summary"`
	Risk              string        `json:"risk"`
	Reversibility     string        `json:"reversibility"`
	RollbackImmediate bool          `json:"rollback_immediate"`
	DryRun            string        `json:"dry_run"`
	Downtime          string        `json:"downtime"`
	NoSavings         bool          `json:"no_savings,omitempty"` // the playbook itself saves nothing (a preparation step)
	Parameters        []Parameter   `json:"parameters,omitempty"`
	Attestations      []Attestation `json:"attestations,omitempty"`
	Checks            []CheckRef    `json:"checks"`
	RollbackChecks    []CheckRef    `json:"rollback_checks,omitempty"` // besides "the state is change.after"
	Change            ChangeSpec    `json:"change"`
	Steps             []Step        `json:"steps"`
	RollbackSteps     []Step        `json:"rollback_steps,omitempty"`
	VerifySteps       []Step        `json:"verify_steps,omitempty"`
	Verification      Verification  `json:"verification"`
	Incurred          []Incurred    `json:"incurred,omitempty"`
	Automation        *Automation   `json:"automation,omitempty"`
	IaC               []IaCHint     `json:"iac,omitempty"`
	Notes             []Text        `json:"notes,omitempty"`

	custom bool // set while validating a tenant's playbook
}

// Ref is "id@version".
func (d Definition) Ref() string { return d.ID + "@" + strconv.Itoa(d.Version) }

// Managed reports whether the playbook can run through an automation.
func (d Definition) Managed() bool { return d.Automation != nil }

// Origin is builtin, or custom for playbooks a tenant registered.
func (d Definition) Origin() string {
	if strings.HasPrefix(d.ID, "custom.") {
		return OriginCustom
	}
	return OriginBuiltin
}

// AppliesToFinding reports whether the playbook covers a recommendation.
func (d Definition) AppliesToFinding(provider, resourceType, actionType string) bool {
	if d.Provider != provider {
		return false
	}
	for _, a := range d.AppliesTo {
		if a.ResourceType == resourceType && a.ActionType == actionType {
			return true
		}
	}
	return false
}

// ContentHash is the SHA-256 of the definition's canonical JSON. A plan
// records it, so a definition that changes without a new version is noticed.
func (d Definition) ContentHash() string {
	raw, err := json.Marshal(d)
	if err != nil {
		// Definition holds only strings, numbers, bools, slices and maps.
		panic("playbook: definition is not serializable: " + err.Error())
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

var (
	builtinIDPattern = regexp.MustCompile(`^(aws|azure|gcp)(\.[a-z0-9][a-z0-9-]*){2,4}$`)
	customIDPattern  = regexp.MustCompile(`^custom(\.[a-z0-9][a-z0-9-]*){1,4}$`)
	namePattern      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	attrPattern      = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*){0,3}$`)
	placeholder      = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.:]+)\s*\}\}`)
	automationName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{2,127}$`)
)

// ExecutionIDField is a placeholder of automation parameters only. A plan
// keeps it as it is; the engine replaces it with the ID of the execution.
const ExecutionIDField = "execution_id"

// targetFields are the placeholders every playbook may use besides its own
// parameters and "fact:<attribute>". Built-in playbooks also use
// "calc:<name>", values their Go hook computes (IOPS above the baseline);
// tenants' playbooks have no code and therefore no calc values.
var targetFields = []string{"resource_id", "resource_name", "resource_type", "account_id", "region", "provider"}

func validText(t Text, max int, what string) error {
	if t.empty() {
		return invalid("%s needs text in vi or en", what)
	}
	if len(t.VI) > max || len(t.EN) > max {
		return invalid("%s is longer than %d characters", what, max)
	}
	return nil
}

// placeholders returns the names used in s.
func placeholders(s string) []string {
	var out []string
	for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

func (d Definition) knownPlaceholder(name string) bool {
	if slices.Contains(targetFields, name) {
		return true
	}
	if attr, ok := strings.CutPrefix(name, "fact:"); ok {
		return attrPattern.MatchString(attr) || attr == "state"
	}
	if calc, ok := strings.CutPrefix(name, "calc:"); ok {
		return !d.custom && namePattern.MatchString(calc)
	}
	for _, p := range d.Parameters {
		if p.Name == name {
			return true
		}
	}
	return false
}

func (d Definition) checkTemplate(s, what string) error {
	if len(s) > 2000 {
		return invalid("%s is longer than 2000 characters", what)
	}
	for _, name := range placeholders(s) {
		if !d.knownPlaceholder(name) {
			return invalid("%s uses the undeclared placeholder {{%s}}", what, name)
		}
	}
	return nil
}

func (d Definition) checkSteps(steps []Step, what string, required bool) error {
	if required && len(steps) == 0 {
		return invalid("%s needs at least one step", what)
	}
	if len(steps) > 30 {
		return invalid("%s has more than 30 steps", what)
	}
	for i, s := range steps {
		w := fmt.Sprintf("%s[%d]", what, i)
		if err := validText(s.Text, 1000, w+".text"); err != nil {
			return err
		}
		for _, t := range []string{s.Text.VI, s.Text.EN, s.Command} {
			if err := d.checkTemplate(t, w); err != nil {
				return err
			}
		}
	}
	return nil
}

func validAttr(a string) bool { return a == "state" || a == "exists" || attrPattern.MatchString(a) }

// Validate checks a definition. Custom definitions (custom is true) must use
// the custom ID prefix; built-in ones the provider prefix.
func (d Definition) Validate(custom bool) error {
	d.custom = custom
	switch {
	case custom && !customIDPattern.MatchString(d.ID):
		return invalid("id must look like custom.<name>")
	case !custom && !builtinIDPattern.MatchString(d.ID):
		return invalid("id %q must look like <provider>.<service>.<name>", d.ID)
	case d.Version < 1 || d.Version > 100000:
		return invalid("version must be a positive integer")
	case !slices.Contains([]string{"aws", "azure", "gcp"}, d.Provider):
		return invalid("provider must be aws, azure or gcp")
	case !custom && !strings.HasPrefix(d.ID, d.Provider+"."):
		return invalid("id %q must start with the provider", d.ID)
	case len(d.AppliesTo) == 0 || len(d.AppliesTo) > 20:
		return invalid("applies_to needs 1 to 20 entries")
	case !slices.Contains([]string{RiskLow, RiskMedium, RiskHigh}, d.Risk):
		return invalid("risk must be low, medium or high")
	case !slices.Contains([]string{ReverseAutomatic, ReverseManual, ReverseCompensating, ReverseIrreversible}, d.Reversibility):
		return invalid("reversibility must be automatic, manual, compensating or irreversible")
	case !slices.Contains([]string{DryRunNone, DryRunPermissionCheck, DryRunProvider}, d.DryRun):
		return invalid("dry_run must be none, permission_check or provider")
	case !slices.Contains([]string{DowntimeNone, DowntimeRestart, DowntimeOutage}, d.Downtime):
		return invalid("downtime must be none, restart or outage")
	}
	for _, a := range d.AppliesTo {
		if a.ResourceType == "" || len(a.ResourceType) > 100 || a.ActionType == "" || len(a.ActionType) > 64 {
			return invalid("applies_to entries need a resource_type and an action_type")
		}
	}
	if err := validText(d.Title, 200, "title"); err != nil {
		return err
	}
	if err := validText(d.Summary, 1000, "summary"); err != nil {
		return err
	}
	if len(d.Parameters) > 20 {
		return invalid("at most 20 parameters")
	}
	seen := map[string]bool{}
	for _, p := range d.Parameters {
		if err := p.validate(custom); err != nil {
			return err
		}
		if seen[p.Name] || slices.Contains(targetFields, p.Name) {
			return invalid("parameter %q is declared twice or shadows a target field", p.Name)
		}
		seen[p.Name] = true
	}
	for _, p := range d.Parameters {
		if err := d.checkTemplate(p.Default, "parameter "+p.Name+" default"); err != nil {
			return err
		}
	}
	if len(d.Attestations) > 10 {
		return invalid("at most 10 attestations")
	}
	ids := map[string]bool{}
	for _, a := range d.Attestations {
		if !namePattern.MatchString(a.ID) || ids[a.ID] {
			return invalid("attestation id %q is invalid or repeated", a.ID)
		}
		ids[a.ID] = true
		if err := validText(a.Text, 500, "attestation "+a.ID); err != nil {
			return err
		}
	}
	if len(d.Checks) == 0 || len(d.Checks) > 40 {
		return invalid("checks needs 1 to 40 entries")
	}
	if err := d.validChecks(d.Checks, "checks"); err != nil {
		return err
	}
	if !slices.ContainsFunc(d.Checks, func(c CheckRef) bool { return c.ID == "resource_exists" && c.Level == LevelBlock }) {
		return invalid("checks must include resource_exists at level block")
	}
	if len(d.RollbackChecks) > 20 {
		return invalid("rollback_checks has more than 20 entries")
	}
	if err := d.validChecks(d.RollbackChecks, "rollback_checks"); err != nil {
		return err
	}
	if len(d.Change.Before) > 20 || len(d.Change.After) > 20 {
		return invalid("change has more than 20 attributes")
	}
	for _, a := range d.Change.Before {
		if !validAttr(a) {
			return invalid("change.before: %q is not an attribute name", a)
		}
	}
	for a, v := range d.Change.After {
		if !validAttr(a) {
			return invalid("change.after: %q is not an attribute name", a)
		}
		if err := d.checkTemplate(v, "change.after."+a); err != nil {
			return err
		}
	}
	if err := d.checkSteps(d.Steps, "steps", true); err != nil {
		return err
	}
	if err := d.checkSteps(d.RollbackSteps, "rollback_steps", d.Reversibility == ReverseManual || d.Reversibility == ReverseCompensating); err != nil {
		return err
	}
	if err := d.checkSteps(d.VerifySteps, "verify_steps", false); err != nil {
		return err
	}
	for i, e := range d.Verification.Expect {
		if len(e.Attrs) == 0 || len(e.Values) == 0 || len(e.Attrs) > 5 || len(e.Values) > 20 {
			return invalid("verification.expect[%d] needs 1-5 attrs and 1-20 values", i)
		}
		for _, a := range e.Attrs {
			if !validAttr(a) {
				return invalid("verification.expect[%d]: %q is not an attribute name", i, a)
			}
		}
		for _, v := range e.Values {
			if err := d.checkTemplate(v, fmt.Sprintf("verification.expect[%d]", i)); err != nil {
				return err
			}
		}
	}
	for _, a := range d.Verification.NewerThanStart {
		if !validAttr(a) {
			return invalid("verification.newer_than_start: %q is not an attribute name", a)
		}
	}
	if c := d.Verification.Cost; c != nil {
		if c.ServiceCode == "" || len(c.ServiceCode) > 100 || len(c.Usage) == 0 || len(c.Usage) > 10 || len(c.Incurred) > 10 {
			return invalid("verification.cost needs a service_code and 1-10 usage patterns")
		}
		for _, p := range append(slices.Clone(c.Usage), c.Incurred...) {
			if p == "" || len(p) > 200 {
				return invalid("verification.cost patterns must have 1-200 characters")
			}
			if err := d.checkTemplate(p, "verification.cost"); err != nil {
				return err
			}
		}
	}
	if len(d.Incurred) > 10 {
		return invalid("at most 10 incurred cost components")
	}
	for i, c := range d.Incurred {
		if !namePattern.MatchString(c.Component) || c.Unit == "" || len(c.Unit) > 40 {
			return invalid("incurred[%d] needs a component name and a unit", i)
		}
		if err := d.checkTemplate(c.Quantity, fmt.Sprintf("incurred[%d].quantity", i)); err != nil {
			return err
		}
	}
	if err := d.validateAutomation(); err != nil {
		return err
	}
	if len(d.IaC) > 6 {
		return invalid("at most 6 IaC hints")
	}
	for i, h := range d.IaC {
		if (h.Tool != "terraform" && h.Tool != "cloudformation") || h.Resource == "" || len(h.Resource) > 100 || len(h.Properties) == 0 || len(h.Properties) > 20 {
			return invalid("iac[%d] needs a tool (terraform or cloudformation), a resource and 1-20 properties", i)
		}
		for k, v := range h.Properties {
			if k == "" || len(k) > 100 {
				return invalid("iac[%d]: invalid property name", i)
			}
			if err := d.checkTemplate(v, fmt.Sprintf("iac[%d].%s", i, k)); err != nil {
				return err
			}
		}
	}
	if len(d.Notes) > 10 {
		return invalid("at most 10 notes")
	}
	for i, n := range d.Notes {
		if err := validText(n, 1000, fmt.Sprintf("notes[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

func (d Definition) validChecks(refs []CheckRef, what string) error {
	for i, c := range refs {
		spec, ok := checks[c.ID]
		if !ok {
			return invalid("%s[%d]: unknown check %q", what, i, c.ID)
		}
		if d.custom && !spec.custom {
			return invalid("%s[%d]: check %q is not available to custom playbooks", what, i, c.ID)
		}
		if c.Level != LevelBlock && c.Level != LevelWarn {
			return invalid("%s[%d]: level must be block or warn", what, i)
		}
		if c.ManagedLevel != "" && c.ManagedLevel != LevelBlock && c.ManagedLevel != LevelWarn {
			return invalid("%s[%d]: managed_level must be block or warn", what, i)
		}
		for _, a := range spec.args {
			if c.Args[a] == "" {
				return invalid("%s[%d]: check %q needs the argument %q", what, i, c.ID, a)
			}
		}
		for k, v := range c.Args {
			if !slices.Contains(spec.args, k) && !slices.Contains(spec.optional, k) {
				return invalid("%s[%d]: check %q has no argument %q", what, i, c.ID, k)
			}
			if err := d.checkTemplate(v, fmt.Sprintf("%s[%d].args.%s", what, i, k)); err != nil {
				return err
			}
		}
		for _, k := range []string{"attr", "list_attr"} {
			if a := c.Args[k]; a != "" && !validAttr(a) {
				return invalid("%s[%d]: %q is not an attribute name", what, i, a)
			}
		}
		if !c.Message.empty() {
			if err := validText(c.Message, 500, fmt.Sprintf("%s[%d].message", what, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p Parameter) validate(custom bool) error {
	if !namePattern.MatchString(p.Name) {
		return invalid("parameter name %q must be lower_snake_case", p.Name)
	}
	if p.Source != "" && p.Source != sourceInput && p.Source != sourceDerived {
		return invalid("parameter %s: source must be derived or input", p.Name)
	}
	switch p.Type {
	case paramString:
		// A custom playbook's free text reaches a customer automation, so it
		// must be constrained.
		if custom && p.Pattern == "" {
			return invalid("parameter %s: a string parameter needs a pattern", p.Name)
		}
		if p.Pattern != "" {
			if len(p.Pattern) > 200 || !strings.HasPrefix(p.Pattern, "^") || !strings.HasSuffix(p.Pattern, "$") {
				return invalid("parameter %s: pattern must be anchored with ^ and $ and at most 200 characters", p.Name)
			}
			if _, err := regexp.Compile(p.Pattern); err != nil {
				return invalid("parameter %s: pattern does not compile", p.Name)
			}
		}
	case paramInt:
		if p.Min == nil || p.Max == nil || *p.Min > *p.Max {
			return invalid("parameter %s: an integer parameter needs min <= max", p.Name)
		}
	case paramEnum:
		if len(p.Allowed) == 0 || len(p.Allowed) > 50 {
			return invalid("parameter %s: an enum parameter needs 1-50 allowed values", p.Name)
		}
	default:
		return invalid("parameter %s: type must be string, integer or enum", p.Name)
	}
	return nil
}

func (d Definition) validateAutomation() error {
	a := d.Automation
	if a == nil {
		if d.Reversibility == ReverseAutomatic {
			return invalid("reversibility automatic needs an automation with a rollback")
		}
		return nil
	}
	want := map[string]string{"aws": MechanismAWSSSM, "azure": MechanismAzureRunbook, "gcp": MechanismGCPWorkflow}[d.Provider]
	if a.Mechanism != want {
		return invalid("automation.mechanism must be %s for provider %s", want, d.Provider)
	}
	refs := []*AutomationRef{&a.Apply}
	if a.Rollback != nil {
		refs = append(refs, a.Rollback)
	}
	if d.Reversibility == ReverseAutomatic && a.Rollback == nil {
		return invalid("reversibility automatic needs automation.rollback")
	}
	if d.Reversibility == ReverseIrreversible {
		return invalid("an irreversible change cannot have an automation")
	}
	for _, r := range refs {
		if !automationName.MatchString(r.Name) {
			return invalid("automation name %q is invalid", r.Name)
		}
		if len(r.Parameters) > 20 {
			return invalid("automation %s has more than 20 parameters", r.Name)
		}
		for k, v := range r.Parameters {
			if k == "" || len(k) > 50 {
				return invalid("automation %s: invalid parameter name", r.Name)
			}
			// The engine fills in the execution ID when it starts the automation.
			if err := d.checkTemplate(strings.ReplaceAll(v, "{{"+ExecutionIDField+"}}", ""), "automation."+r.Name+"."+k); err != nil {
				return err
			}
		}
	}
	return nil
}

// Expand replaces the placeholders of s with vars. A placeholder without a
// value is an error: a plan never carries an unresolved template.
func Expand(s string, vars map[string]string) (string, error) {
	var missing []string
	out := placeholder.ReplaceAllStringFunc(s, func(m string) string {
		name := placeholder.FindStringSubmatch(m)[1]
		v, ok := vars[name]
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", fmt.Errorf("playbook: no value for %s", strings.Join(slices.Compact(missing), ", "))
	}
	return out, nil
}

// expandText expands both languages.
func expandText(t Text, vars map[string]string) (Text, error) {
	vi, err := Expand(t.VI, vars)
	if err != nil {
		return Text{}, err
	}
	en, err := Expand(t.EN, vars)
	return Text{VI: vi, EN: en}, err
}
