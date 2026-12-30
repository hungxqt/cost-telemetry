package playbook

import (
	"errors"
	"testing"
	"time"
)

func managedPolicy() Policy {
	p := Policy{Mode: ModeManaged, Rules: []Rule{{Providers: []string{"aws"}, Accounts: []string{"111122223333"},
		Environments: []string{"dev", "test"}, Regions: []string{"ap-southeast-1"}, ResourceTypes: []string{TypeEBSVolume, TypeEC2Instance},
		MaxRisk: RiskMedium}}}
	return p.Normalize()
}

func evalInput(t *testing.T) EvalInput {
	t.Helper()
	return EvalInput{DeploymentMode: ModeManaged, Policy: managedPolicy(), Definition: must(t, "aws.ec2.stop-idle-nonprod"), Kind: KindApply,
		Target: instanceTarget(), Facts: instanceFacts(), Now: testNow}
}

func TestEffectiveMode(t *testing.T) {
	for _, c := range []struct{ deployment, tenant, want string }{
		{ModeOff, ModeManaged, ModeOff}, {"", ModeManaged, ModeOff}, {ModeAssisted, ModeManaged, ModeAssisted},
		{ModeManaged, ModeAssisted, ModeAssisted}, {ModeManaged, ModeManaged, ModeManaged}, {ModeManaged, ModeReadOnly, ModeReadOnly},
		{ModeAssisted, ModeReadOnly, ModeReadOnly}, {ModeAssisted, ModeAssisted, ModeAssisted}, {ModeManaged, "", ModeReadOnly},
		{ModeManaged, "anything", ModeReadOnly},
	} {
		if got := EffectiveMode(c.deployment, c.tenant); got != c.want {
			t.Errorf("EffectiveMode(%q, %q) = %s, want %s", c.deployment, c.tenant, got, c.want)
		}
	}
}

func TestDefaultPolicyIsReadOnlyAndValid(t *testing.T) {
	p := DefaultPolicy()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.Mode != ModeReadOnly || len(p.Rules) != 0 || p.IaC.OnManaged != LevelBlock || p.ApprovalTTLHours != 72 ||
		len(p.ExclusionTags) != 1 || p.ExclusionTags[0].Key != ProtectTag {
		t.Fatalf("%+v", p)
	}
	// Even in a managed deployment, the default policy runs nothing.
	in := evalInput(t)
	in.Policy = p
	if d := Evaluate(in); d.Allowed || d.Reason != DenyTenantMode {
		t.Fatalf("%+v", d)
	}
}

func TestPolicyValidation(t *testing.T) {
	if err := managedPolicy().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(p *Policy){
		"mode":                     func(p *Policy) { p.Mode = "auto" },
		"provider":                 func(p *Policy) { p.Rules[0].Providers = []string{"oci"} },
		"risk":                     func(p *Policy) { p.Rules[0].MaxRisk = "any" },
		"playbook ID":              func(p *Policy) { p.Rules[0].Playbooks = []string{"Stop Everything"} },
		"custom without a version": func(p *Policy) { p.Rules[0].Playbooks = []string{"custom.stop"} },
		"padded account":           func(p *Policy) { p.Rules[0].Accounts = []string{" 111122223333"} },
		"upper case environment":   func(p *Policy) { p.NonProductionEnvironments = []string{"Dev"} },
		"exclusion tag key":        func(p *Policy) { p.ExclusionTags = []TagMatch{{Value: "x"}} },
		"iac":                      func(p *Policy) { p.IaC.OnManaged = "ignore" },
		"window day": func(p *Policy) {
			p.ChangeWindows = []Window{{Days: []string{"monday"}, Start: "22:00", End: "04:00", Timezone: "UTC"}}
		},
		"window time": func(p *Policy) {
			p.ChangeWindows = []Window{{Days: []string{"mon"}, Start: "25:00", End: "04:00", Timezone: "UTC"}}
		},
		"window of no length": func(p *Policy) {
			p.ChangeWindows = []Window{{Days: []string{"mon"}, Start: "04:00", End: "04:00", Timezone: "UTC"}}
		},
		"window time zone": func(p *Policy) {
			p.ChangeWindows = []Window{{Days: []string{"mon"}, Start: "22:00", End: "04:00", Timezone: "Mars/Olympus"}}
		},
		"window without time zone": func(p *Policy) { p.ChangeWindows = []Window{{Days: []string{"mon"}, Start: "22:00", End: "04:00"}} },
		"freeze order":             func(p *Policy) { p.Freezes = []Freeze{{From: "2027-02-05", To: "2027-01-25"}} },
		"freeze date":              func(p *Policy) { p.Freezes = []Freeze{{From: "25/01/2027", To: "2027-02-05"}} },
		"limits":                   func(p *Policy) { p.Limits.MaxConcurrent = 500 },
		"approval validity":        func(p *Policy) { p.ApprovalTTLHours = 721 },
		"evidence age":             func(p *Policy) { p.EvidenceMaxAgeHours = -1 },
		"timeout":                  func(p *Policy) { p.ExecutionTimeoutMinutes = 2 },
	}
	for name, mutate := range cases {
		p := managedPolicy()
		mutate(&p)
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
}

func TestEvaluate(t *testing.T) {
	if d := Evaluate(evalInput(t)); !d.Allowed || d.Reason != "" {
		t.Fatalf("the matching execution is denied: %+v", d)
	}
	cases := map[string]struct {
		mutate func(in *EvalInput)
		reason string
	}{
		"deployment assisted": {func(in *EvalInput) { in.DeploymentMode = ModeAssisted }, DenyDeployment},
		"deployment off":      {func(in *EvalInput) { in.DeploymentMode = ModeOff }, DenyDeployment},
		"tenant assisted":     {func(in *EvalInput) { in.Policy.Mode = ModeAssisted }, DenyTenantMode},
		"kill switch":         {func(in *EvalInput) { in.KillSwitch = true }, DenyKillSwitch},
		"assisted playbook":   {func(in *EvalInput) { in.Definition = must(t, "aws.ec2.rightsize") }, DenyNoAutomation},
		"rollback of a playbook without one": {func(in *EvalInput) {
			in.Definition, in.Kind, in.Target, in.Facts = must(t, "aws.ebs.snapshot-volume"), KindRollback, volumeTarget(), volumeFacts("10", "gp2")
		}, DenyNoAutomation},
		"protect tag": {func(in *EvalInput) { in.Facts.Tags[ProtectTag] = "" }, DenyExcludedTag},
		"exclusion tag value": {func(in *EvalInput) {
			in.Policy.ExclusionTags = []TagMatch{{Key: "tier", Value: "gold"}}
			in.Facts.Tags["tier"] = "gold"
		}, DenyExcludedTag},
		"CloudFormation stack": {func(in *EvalInput) { in.Facts.Relations = []Relation{{Kind: RelIaCStack, ID: "stack/web"}} }, DenyIaCManaged},
		"declared IaC tag": {func(in *EvalInput) {
			in.Policy.IaC.TagKeys = []string{"terraform"}
			in.Facts.Tags["terraform"] = "true"
		}, DenyIaCManaged},
		"other account":             {func(in *EvalInput) { in.Target.AccountID = "999999999999" }, DenyNoRule},
		"other region":              {func(in *EvalInput) { in.Target.Region = "us-east-1" }, DenyNoRule},
		"other resource type":       {func(in *EvalInput) { in.Target.ResourceType = TypeRDSInstance }, DenyNoRule},
		"other provider":            {func(in *EvalInput) { in.Target.Provider = "azure" }, DenyNoRule},
		"production":                {func(in *EvalInput) { in.Facts.Tags["environment"] = "prod" }, DenyNoRule},
		"no environment tag":        {func(in *EvalInput) { delete(in.Facts.Tags, "environment") }, DenyNoRule},
		"risk above the rule":       {func(in *EvalInput) { in.Policy.Rules[0].MaxRisk = RiskLow }, DenyNoRule},
		"risk without a rule value": {func(in *EvalInput) { in.Policy.Rules[0].MaxRisk = "" }, DenyNoRule},
		"playbook not listed":       {func(in *EvalInput) { in.Policy.Rules[0].Playbooks = []string{"aws.ebs.gp2-to-gp3"} }, DenyNoRule},
		"no rules":                  {func(in *EvalInput) { in.Policy.Rules = nil }, DenyNoRule},
		"frozen": {func(in *EvalInput) {
			in.Policy.Freezes = []Freeze{{From: "2027-01-10", To: "2027-01-12", Reason: "Tet"}}
		}, DenyFrozen},
		"outside the window": {func(in *EvalInput) {
			in.Policy.ChangeWindows = []Window{{Days: []string{"sat", "sun"}, Start: "22:00", End: "04:00", Timezone: "Asia/Ho_Chi_Minh"}}
		}, DenyOutsideWindow},
		"concurrent":    {func(in *EvalInput) { in.Usage.Concurrent = 2 }, DenyConcurrent},
		"daily":         {func(in *EvalInput) { in.Usage.LastDay = 20 }, DenyDaily},
		"account daily": {func(in *EvalInput) { in.Usage.AccountLastDay = 10 }, DenyAccountDaily},
		"change ticket": {func(in *EvalInput) { in.Policy.RequireChangeRef = true; in.ChangeRef = "  " }, DenyChangeRef},
	}
	for name, c := range cases {
		in := evalInput(t)
		in.Policy.Rules = append([]Rule{}, in.Policy.Rules...)
		c.mutate(&in)
		if d := Evaluate(in); d.Allowed || d.Reason != c.reason || d.Detail == "" {
			t.Errorf("%s: %+v, want %s", name, d, c.reason)
		}
	}

	// IaC as a warning lets the execution through and says so.
	in := evalInput(t)
	in.Policy.IaC.OnManaged = LevelWarn
	in.Facts.Relations = []Relation{{Kind: RelIaCStack, ID: "stack/web"}}
	if d := Evaluate(in); !d.Allowed || len(d.Warnings) != 1 || d.Warnings[0] != DenyIaCManaged {
		t.Errorf("IaC as a warning: %+v", d)
	}
	// Azure tag keys are case-insensitive; AWS keys are not.
	in = evalInput(t)
	in.Facts.Tags = map[string]string{"environment": "dev", "CT:Protect": "1"}
	if d := Evaluate(in); !d.Allowed {
		t.Errorf("an AWS tag with another case excluded the resource: %+v", d)
	}
	in.Facts.Provider = "azure"
	if d := Evaluate(in); d.Reason != DenyExcludedTag {
		t.Errorf("an Azure tag with another case did not exclude the resource: %+v", d)
	}
	// With a change ticket the policy that requires one allows the run.
	in = evalInput(t)
	in.Policy.RequireChangeRef, in.ChangeRef = true, "CHG-1042"
	if d := Evaluate(in); !d.Allowed {
		t.Errorf("%+v", d)
	}
}

func TestEvaluateCustomPlaybookNeedsItsExactVersion(t *testing.T) {
	in := evalInput(t)
	in.Definition = customDefinition()
	if d := Evaluate(in); d.Reason != DenyNoRule {
		t.Fatalf("a rule without playbooks allowed a tenant's playbook: %+v", d)
	}
	in.Policy.Rules[0].Playbooks = []string{"custom.tag-and-stop@2"}
	if d := Evaluate(in); d.Reason != DenyNoRule {
		t.Fatalf("another version was allowed: %+v", d)
	}
	in.Policy.Rules[0].Playbooks = []string{"custom.tag-and-stop@1"}
	if d := Evaluate(in); !d.Allowed {
		t.Fatalf("the exact version was denied: %+v", d)
	}
	// A rule that names playbooks still allows a built-in one by ID or by version.
	in = evalInput(t)
	for _, ref := range []string{"aws.ec2.stop-idle-nonprod", "aws.ec2.stop-idle-nonprod@1"} {
		in.Policy.Rules[0].Playbooks = []string{ref}
		if d := Evaluate(in); !d.Allowed {
			t.Errorf("%s: %+v", ref, d)
		}
	}
	in.Policy.Rules[0].Playbooks = []string{"aws.ec2.stop-idle-nonprod@2"}
	if d := Evaluate(in); d.Allowed {
		t.Error("another version of a built-in playbook was allowed")
	}
}

func TestChangeWindows(t *testing.T) {
	hcm, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day int, clock string) time.Time { // January 2027: the 9th is a Saturday
		tm, err := time.ParseInLocation("2006-01-02 15:04", "2027-01-"+pad(day)+" "+clock, hcm)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UTC()
	}
	night := Window{Days: []string{"sat", "sun"}, Start: "22:00", End: "04:00", Timezone: "Asia/Ho_Chi_Minh"}
	for _, c := range []struct {
		when time.Time
		in   bool
	}{
		{at(9, "21:59"), false}, {at(9, "22:00"), true}, {at(9, "23:59"), true},
		{at(10, "00:00"), true}, {at(10, "03:59"), true}, {at(10, "04:00"), false}, // Sunday morning belongs to Saturday's window
		{at(10, "22:30"), true}, {at(11, "03:00"), true}, // Monday morning belongs to Sunday's window
		{at(11, "22:30"), false}, {at(12, "03:00"), false}, {at(9, "03:00"), false}, // Saturday morning would belong to Friday
	} {
		if got := night.contains(c.when); got != c.in {
			t.Errorf("%s in the night window: %v, want %v", c.when.In(hcm).Format("Mon 15:04"), got, c.in)
		}
	}
	day := Window{Days: []string{"tue"}, Start: "09:00", End: "17:00", Timezone: "Asia/Ho_Chi_Minh"}
	for _, c := range []struct {
		when time.Time
		in   bool
	}{{at(12, "08:59"), false}, {at(12, "09:00"), true}, {at(12, "16:59"), true}, {at(12, "17:00"), false}, {at(13, "10:00"), false}} {
		if got := day.contains(c.when); got != c.in {
			t.Errorf("%s in the day window: %v, want %v", c.when.In(hcm).Format("Mon 15:04"), got, c.in)
		}
	}
	// The window is evaluated in its own time zone: 02:00 UTC on Tuesday is
	// 09:00 in Ho Chi Minh City, and 10:00 UTC is 17:00, after the window.
	if !day.contains(time.Date(2027, 1, 12, 2, 0, 0, 0, time.UTC)) || day.contains(time.Date(2027, 1, 12, 10, 0, 0, 0, time.UTC)) {
		t.Error("the window ignores its time zone")
	}
}

func pad(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func TestFreezes(t *testing.T) {
	p := managedPolicy()
	p.Freezes = []Freeze{{From: "2027-01-25", To: "2027-02-05", Reason: "Tet", Timezone: "Asia/Ho_Chi_Minh"}}
	for _, c := range []struct {
		when   time.Time
		frozen bool
	}{
		{time.Date(2027, 1, 24, 16, 59, 0, 0, time.UTC), false}, // 23:59 on the 24th in Ho Chi Minh City
		{time.Date(2027, 1, 24, 17, 0, 0, 0, time.UTC), true},   // 00:00 on the 25th
		{time.Date(2027, 2, 5, 16, 59, 0, 0, time.UTC), true},   // the last day is included
		{time.Date(2027, 2, 5, 17, 0, 0, 0, time.UTC), false},
	} {
		if _, got := p.frozen(c.when); got != c.frozen {
			t.Errorf("%s frozen: %v, want %v", c.when, got, c.frozen)
		}
	}
	if !TouchesManaged(managedPolicy(), DefaultPolicy()) || !TouchesManaged(DefaultPolicy(), managedPolicy()) || TouchesManaged(DefaultPolicy(), DefaultPolicy()) {
		t.Error("TouchesManaged")
	}
}
