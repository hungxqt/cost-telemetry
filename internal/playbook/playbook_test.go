package playbook

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

var testNow = time.Date(2027, 1, 12, 3, 0, 0, 0, time.UTC) // a Tuesday

func dec(s string) money.Decimal {
	d, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

func volumeFacts(size, volType string) Facts {
	return Facts{Exists: true, Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: TypeEBSVolume,
		ResourceID: "vol-0abc", State: "in-use", Tags: map[string]string{"environment": "dev"},
		Attrs: map[string]string{"volume.type": volType, "volume.size_gib": size, "volume.iops": "300", "volume.throughput": "",
			"volume.multi_attach": "false", "volume.modification_state": "", "volume.modification_at": "", "volume.snapshot_count": "0",
			"volume.latest_snapshot_at": ""},
		ObservedAt: testNow}
}

func volumeTarget() Target {
	return Target{Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: TypeEBSVolume, ResourceID: "vol-0abc"}
}

func instanceFacts() Facts {
	return Facts{Exists: true, Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: TypeEC2Instance,
		ResourceID: "i-0abc", State: "running", Tags: map[string]string{"environment": "dev"},
		Attrs: map[string]string{"instance.type": "m5.large", "instance.root_device_type": "ebs", "instance.instance_store_volumes": "0",
			"instance.stop_protection": "false", "instance.lifecycle": "on-demand", "instance.public_ip_ephemeral": "false"},
		ObservedAt: testNow}
}

func instanceTarget() Target {
	return Target{Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: TypeEC2Instance, ResourceID: "i-0abc"}
}

func idleFinding() FindingInfo {
	at := testNow.Add(-6 * time.Hour)
	return FindingInfo{Active: true, Classification: "idle", Verification: "confirmed", EvidenceAt: &at, LookbackDays: 14,
		ActionType: ActionStop, MonthlySavings: dec("70.08"), Currency: "USD"}
}

func must(t *testing.T, id string) Definition {
	t.Helper()
	d, ok := BuiltinByID(id)
	if !ok {
		t.Fatalf("no built-in playbook %s", id)
	}
	return d
}

var idleConfirmed = []string{"not_standby", "no_periodic_workload", "owner_informed"}

// goldenHashes pins the content of every built-in playbook version. A plan
// records this hash and an approval covers it, so a definition must never
// change without a new version. When this test fails: restore the
// definition, or raise its Version and replace the hash here.
var goldenHashes = map[string]string{
	"aws.ebs.gp2-to-gp3@1":               "c0550e189d1a9635bd584d6b76b1ea7ca8f1c6cbbb10e059fd9372bf9f6b3ddf",
	"aws.ec2.stop-idle-nonprod@1":        "59cb3e086bcd4de64b146b357e52d656c3a36951ef572f22febf67c5b3605327",
	"aws.ebs.delete-unattached@1":        "7e0491375235eb71de1bfbfcc135cd1b620bdd35c6545f8926a47b0d66985a1d",
	"aws.ebs.snapshot-volume@1":          "c69a6399a0efcf4f0b4f5731d8cf975dbc9853c50254a915b092ebbca1df5e25",
	"aws.ec2.rightsize@1":                "f07f2fe2dfa5afb97ca2eae07d06efcae1bb5348532848b12c0559ae4be31678",
	"aws.rds.rightsize@1":                "36aac79a547c67179b52b408c3c9c38192dc3fbadb6bcd8cb27f6109971e4b15",
	"azure.vm.deallocate-idle-nonprod@1": "9f948679505285c7256d9cfbd18cd55f718f710aee934ac0e9c9a283eb01ac00",
	"gcp.compute.stop-idle-nonprod@1":    "916b6b3c022e46fe50a74737deb0c1d0fb52ff1c7e434974842f786beba49d16",
}

func TestBuiltinDefinitions(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Builtin() {
		if err := d.Validate(false); err != nil {
			t.Errorf("%s: %v", d.Ref(), err)
		}
		if seen[d.ID] {
			t.Errorf("%s is defined twice", d.ID)
		}
		seen[d.ID] = true
		if d.Origin() != OriginBuiltin {
			t.Errorf("%s: origin %s", d.ID, d.Origin())
		}
		if got, want := d.ContentHash(), goldenHashes[d.Ref()]; got != want {
			t.Errorf("%s changed without a new version: content hash %s, pinned %s", d.Ref(), got, want)
		}
		// Every text exists in both languages.
		raw, _ := json.Marshal(d)
		if strings.Contains(string(raw), `"vi":""`) || strings.Contains(string(raw), `"en":""`) {
			t.Errorf("%s has a text without one of its languages", d.ID)
		}
		// Changes that lose data or cannot be undone never get an automation.
		if d.Reversibility == ReverseIrreversible && d.Managed() {
			t.Errorf("%s is irreversible and has an automation", d.ID)
		}
		if d.Risk == RiskHigh && d.Managed() {
			t.Errorf("%s is high risk and has an automation", d.ID)
		}
	}
	if len(seen) != len(goldenHashes) {
		t.Errorf("%d built-in playbooks, %d pinned hashes", len(seen), len(goldenHashes))
	}
	// The default for an unattached volume is the playbook that saves money
	// (assisted only), not the snapshot step.
	if got := Applicable(Builtin(), "aws", TypeEBSVolume, ActionDelete); len(got) != 2 || got[0].ID != "aws.ebs.delete-unattached" {
		t.Errorf("playbooks for deleting a volume: %v", got)
	}
	for _, id := range []string{"aws.ebs.delete-unattached", "aws.ec2.rightsize", "aws.rds.rightsize"} {
		if must(t, id).Managed() {
			t.Errorf("%s must be assisted only", id)
		}
	}
	// No playbook buys commitments, deletes snapshots or migrates architectures.
	for _, action := range []string{"PurchaseSavingsPlans", "PurchaseReservedInstances", "MigrateToGraviton", "ScaleIn"} {
		for _, rt := range []string{TypeEC2Instance, TypeEBSVolume, TypeRDSInstance, "Ec2AutoScalingGroup", "EbsSnapshot"} {
			if got := Applicable(Builtin(), "aws", rt, action); len(got) != 0 {
				t.Errorf("%s %s has playbooks: %v", action, rt, got)
			}
		}
	}
}

func customDefinition() Definition {
	return Definition{
		ID: "custom.tag-and-stop", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEC2Instance, ActionType: ActionStop}},
		Title:     Text{EN: "Stop through our runbook"}, Summary: Text{EN: "Stops an instance with the team's own document."},
		Risk: RiskMedium, Reversibility: ReverseManual, DryRun: DryRunNone, Downtime: DowntimeOutage,
		Parameters: []Parameter{{Name: "ticket", Type: paramString, Required: true, Source: sourceInput, Pattern: `^CHG-[0-9]{4,8}$`, Title: Text{EN: "Change ticket"}}},
		Checks: []CheckRef{{ID: "resource_exists", Level: LevelBlock}, {ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "running"}},
			{ID: "environment_nonprod", Level: LevelBlock}},
		Change:        ChangeSpec{Before: []string{"state"}, After: map[string]string{"state": "stopped"}},
		Steps:         []Step{{Text: Text{EN: "Run the team's document for {{resource_name}} under {{ticket}}."}}},
		RollbackSteps: []Step{{Text: Text{EN: "Start {{resource_name}} again."}}},
		Automation: &Automation{Mechanism: MechanismAWSSSM, Apply: AutomationRef{Name: "Team-StopInstance",
			Parameters: map[string]string{"InstanceId": "{{resource_name}}", "Ticket": "{{ticket}}", "ExecutionId": "{{execution_id}}"}}},
	}
}

func TestCustomDefinitionValidation(t *testing.T) {
	if err := customDefinition().Validate(true); err != nil {
		t.Fatalf("valid custom definition: %v", err)
	}
	cases := map[string]func(d *Definition){
		"built-in ID":                           func(d *Definition) { d.ID = "aws.ec2.stop" },
		"provider":                              func(d *Definition) { d.Provider = "oracle" },
		"version":                               func(d *Definition) { d.Version = 0 },
		"no applies_to":                         func(d *Definition) { d.AppliesTo = nil },
		"risk":                                  func(d *Definition) { d.Risk = "none" },
		"unknown check":                         func(d *Definition) { d.Checks = append(d.Checks, CheckRef{ID: "run_script", Level: LevelBlock}) },
		"built-in only check":                   func(d *Definition) { d.Checks = append(d.Checks, CheckRef{ID: "gp3_performance", Level: LevelBlock}) },
		"check without its argument":            func(d *Definition) { d.Checks[1].Args = nil },
		"check with an extra argument":          func(d *Definition) { d.Checks[0].Args = map[string]string{"x": "1"} },
		"no resource_exists":                    func(d *Definition) { d.Checks = d.Checks[1:] },
		"resource_exists as warning":            func(d *Definition) { d.Checks[0].Level = LevelWarn },
		"free text parameter":                   func(d *Definition) { d.Parameters[0].Pattern = "" },
		"unanchored pattern":                    func(d *Definition) { d.Parameters[0].Pattern = "CHG-[0-9]+" },
		"pattern that does not compile":         func(d *Definition) { d.Parameters[0].Pattern = "^([0-9]$" },
		"parameter shadows a target field":      func(d *Definition) { d.Parameters[0].Name = "region" },
		"undeclared placeholder":                func(d *Definition) { d.Steps[0].Text.EN = "Run {{command}}" },
		"calc placeholder":                      func(d *Definition) { d.Steps[0].Command = "echo {{calc:anything}}" },
		"execution ID outside automation":       func(d *Definition) { d.Steps[0].Command = "echo {{execution_id}}" },
		"no steps":                              func(d *Definition) { d.Steps = nil },
		"manual without rollback steps":         func(d *Definition) { d.RollbackSteps = nil },
		"automatic without rollback automation": func(d *Definition) { d.Reversibility = ReverseAutomatic },
		"irreversible with automation":          func(d *Definition) { d.Reversibility = ReverseIrreversible },
		"mechanism of another provider":         func(d *Definition) { d.Automation.Mechanism = MechanismGCPWorkflow },
		"automation name":                       func(d *Definition) { d.Automation.Apply.Name = "a b; rm" },
		"automation placeholder":                func(d *Definition) { d.Automation.Apply.Parameters["X"] = "{{secret}}" },
		"attribute name":                        func(d *Definition) { d.Change.Before = []string{"State; DROP"} },
		"integer without bounds":                func(d *Definition) { d.Parameters = append(d.Parameters, Parameter{Name: "n", Type: paramInt}) },
		"IaC tool": func(d *Definition) {
			d.IaC = []IaCHint{{Tool: "pulumi", Resource: "x", Properties: map[string]string{"a": "b"}}}
		},
		"managed level": func(d *Definition) { d.Checks[2].ManagedLevel = "fatal" },
	}
	for name, mutate := range cases {
		d := customDefinition()
		d.Parameters = append([]Parameter{}, d.Parameters...)
		d.Checks = append([]CheckRef{}, d.Checks...)
		d.Steps = append([]Step{}, d.Steps...)
		mutate(&d)
		if err := d.Validate(true); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	// The same definition is not a built-in one.
	if err := customDefinition().Validate(false); !errors.Is(err, ErrInvalid) {
		t.Errorf("custom ID as built-in: %v", err)
	}
}

func TestGp3DefaultsKeepGp2Performance(t *testing.T) {
	d := must(t, "aws.ebs.gp2-to-gp3")
	for _, c := range []struct{ size, iops, throughput, extraIOPS string }{
		{"8", "3000", "125", ""}, {"170", "3000", "125", ""}, {"171", "3000", "250", ""}, {"1000", "3000", "250", ""},
		{"1001", "3003", "250", "3"}, {"2000", "6000", "250", "3000"}, {"6000", "16000", "250", "13000"}, {"16384", "16000", "250", "13000"},
	} {
		p, err := Build(BuildInput{Definition: d, Target: volumeTarget(), Facts: volumeFacts(c.size, "gp2"),
			Finding: FindingInfo{Active: true, MonthlySavings: dec("12.5"), Currency: "USD"}, Cond: DefaultPolicy().Conditions(), Now: testNow})
		if err != nil {
			t.Fatalf("size %s: %v", c.size, err)
		}
		if p.Parameters["target_iops"] != c.iops || p.Parameters["target_throughput"] != c.throughput {
			t.Errorf("size %s: %v, want %s IOPS and %s MiB/s", c.size, p.Parameters, c.iops, c.throughput)
		}
		if p.Status != PlanReady {
			t.Errorf("size %s: status %s, checks %+v", c.size, p.Status, Blocking(p.Checks, false))
		}
		if p.Change.Before["volume.type"] != "gp2" || p.Change.After["volume.type"] != "gp3" || p.Change.After["volume.iops"] != c.iops {
			t.Errorf("size %s: change %+v", c.size, p.Change)
		}
		var extra string
		for _, in := range p.Savings.Incurred {
			if in.Component == "gp3_iops_above_baseline" {
				extra = in.Quantity
			}
		}
		if extra != c.extraIOPS {
			t.Errorf("size %s: incurred IOPS %q, want %q", c.size, extra, c.extraIOPS)
		}
		// Paying for more than the baseline is said in the plan.
		if (len(p.Savings.Notes) > 0) != (len(p.Savings.Incurred) > 0) {
			t.Errorf("size %s: %d notes for %d incurred components", c.size, len(p.Savings.Notes), len(p.Savings.Incurred))
		}
		if got := p.Rendered.Automation.Apply.Parameters; got["VolumeId"] != "vol-0abc" || got["TargetIops"] != c.iops || got["ExecutionId"] != "{{execution_id}}" {
			t.Errorf("size %s: automation parameters %v", c.size, got)
		}
	}
}

func TestGp3PerformanceLimits(t *testing.T) {
	d := must(t, "aws.ebs.gp2-to-gp3")
	build := func(size string, params map[string]string) (Plan, error) {
		return Build(BuildInput{Definition: d, Target: volumeTarget(), Facts: volumeFacts(size, "gp2"), Finding: FindingInfo{Active: true},
			Cond: DefaultPolicy().Conditions(), Parameters: params, Now: testNow})
	}
	for _, c := range []struct {
		size, iops, throughput string
		status                 string
	}{
		{"100", "3000", "125", PlanReady},
		{"100", "50000", "125", PlanReady},   // 500 IOPS per GiB
		{"100", "50001", "125", PlanBlocked}, // above 500 IOPS per GiB
		{"4", "3000", "125", PlanReady},      // the baseline is always allowed
		{"4", "3001", "125", PlanBlocked},
		{"1000", "4000", "1000", PlanReady},   // 0.25 MiB/s per IOPS
		{"1000", "4000", "1001", PlanBlocked}, // more throughput than the IOPS allow
		{"1000", "80000", "2000", PlanReady},
	} {
		p, err := build(c.size, map[string]string{"target_iops": c.iops, "target_throughput": c.throughput})
		if err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if p.Status != c.status {
			t.Errorf("%+v: status %s", c, p.Status)
		}
	}
	for _, params := range []map[string]string{{"target_iops": "2999"}, {"target_iops": "80001"}, {"target_throughput": "2001"},
		{"target_iops": "many"}, {"unknown": "1"}} {
		if _, err := build("100", params); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: got %v, want ErrInvalid", params, err)
		}
	}
	// A size that was not read leaves the parameters without a value.
	f := volumeFacts("", "gp2")
	delete(f.Attrs, "volume.size_gib")
	if _, err := Build(BuildInput{Definition: d, Target: volumeTarget(), Facts: f, Now: testNow}); !errors.Is(err, ErrUnresolved) {
		t.Errorf("unread size: %v", err)
	}
}

func TestPlanHashCoversWhatIsApproved(t *testing.T) {
	d := must(t, "aws.ebs.gp2-to-gp3")
	build := func(mutate func(in *BuildInput)) string {
		in := BuildInput{Definition: d, Target: volumeTarget(), Facts: volumeFacts("500", "gp2"), Finding: FindingInfo{Active: true},
			Cond: DefaultPolicy().Conditions(), Now: testNow}
		if mutate != nil {
			mutate(&in)
		}
		p, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		return p.Hash
	}
	base := build(nil)
	if base != build(nil) || len(base) != 64 {
		t.Fatalf("the plan hash is not stable: %s", base)
	}
	// Evidence does not change the hash: the time, tags and check results.
	same := map[string]func(in *BuildInput){
		"time":    func(in *BuildInput) { in.Now = testNow.Add(48 * time.Hour) },
		"tags":    func(in *BuildInput) { in.Facts.Tags = map[string]string{"team": "data"} },
		"finding": func(in *BuildInput) { in.Finding.Active = false },
	}
	for name, m := range same {
		if build(m) != base {
			t.Errorf("%s changed the plan hash", name)
		}
	}
	different := map[string]func(in *BuildInput){
		"parameter":    func(in *BuildInput) { in.Parameters = map[string]string{"target_iops": "4000"} },
		"resource":     func(in *BuildInput) { in.Target.ResourceID = "vol-0def" },
		"account":      func(in *BuildInput) { in.Target.AccountID = "444455556666" },
		"region":       func(in *BuildInput) { in.Target.Region = "us-east-1" },
		"state before": func(in *BuildInput) { in.Facts.Attrs["volume.iops"] = "1500" },
		"playbook text": func(in *BuildInput) {
			in.Definition.Steps = append([]Step{{Text: Text{EN: "x", VI: "x"}}}, in.Definition.Steps...)
		},
		"version": func(in *BuildInput) { in.Definition.Version = 2 },
		"automation": func(in *BuildInput) {
			a := *in.Definition.Automation
			a.Apply.Name = "Other"
			in.Definition.Automation = &a
		},
	}
	for name, m := range different {
		if build(m) == base {
			t.Errorf("%s did not change the plan hash", name)
		}
	}
}

func TestStopIdlePlan(t *testing.T) {
	d := must(t, "aws.ec2.stop-idle-nonprod")
	in := func() BuildInput {
		return BuildInput{Definition: d, Target: instanceTarget(), Facts: instanceFacts(), Finding: idleFinding(),
			Cond: DefaultPolicy().Conditions(), Attestations: idleConfirmed, Now: testNow}
	}
	p, err := Build(in())
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PlanReady || p.Change.After["state"] != "stopped" {
		t.Fatalf("status %s, blocking %+v", p.Status, Blocking(p.Checks, false))
	}
	// No check message carries a formatting error.
	for _, c := range p.Checks {
		if strings.Contains(c.Message.VI+c.Message.EN, "%!") {
			t.Errorf("check %s: %q / %q", c.ID, c.Message.VI, c.Message.EN)
		}
	}
	blocked := map[string]func(in *BuildInput){
		"scaling group":   func(in *BuildInput) { in.Facts.Relations = []Relation{{Kind: RelScalingGroup, ID: "web-asg"}} },
		"cluster":         func(in *BuildInput) { in.Facts.Relations = []Relation{{Kind: RelCluster, ID: "eks:prod"}} },
		"load balancer":   func(in *BuildInput) { in.Facts.Relations = []Relation{{Kind: RelLoadBalancer, ID: "tg/web"}} },
		"instance store":  func(in *BuildInput) { in.Facts.Attrs["instance.instance_store_volumes"] = "2" },
		"stop protection": func(in *BuildInput) { in.Facts.Attrs["instance.stop_protection"] = "true" },
		"spot":            func(in *BuildInput) { in.Facts.Attrs["instance.lifecycle"] = "spot" },
		"production":      func(in *BuildInput) { in.Facts.Tags["environment"] = "prod" },
		"no environment":  func(in *BuildInput) { delete(in.Facts.Tags, "environment") },
		"protected":       func(in *BuildInput) { in.Facts.Tags[ProtectTag] = "true" },
		"not idle":        func(in *BuildInput) { in.Finding.Classification = "active"; in.Finding.Verification = "contradicted" },
		"stopped already": func(in *BuildInput) { in.Facts.State = "stopped" },
	}
	for name, m := range blocked {
		i := in()
		m(&i)
		p, err := Build(i)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.Status != PlanBlocked {
			t.Errorf("%s: the plan is %s", name, p.Status)
		}
	}
	// A confirmation that is missing or unknown is refused before anything is read.
	for _, a := range [][]string{nil, {"not_standby"}, append([]string{"made_up"}, idleConfirmed...)} {
		i := in()
		i.Attestations = a
		if _, err := Build(i); !errors.Is(err, ErrInvalid) {
			t.Errorf("attestations %v: %v", a, err)
		}
	}
}

func TestUnknownBlocksOnlyAnAutomation(t *testing.T) {
	d := must(t, "aws.ec2.stop-idle-nonprod")
	f := instanceFacts()
	f.Unknown = []string{RelLoadBalancer} // more target groups than the inspector checks
	p, err := Build(BuildInput{Definition: d, Target: instanceTarget(), Facts: f, Finding: idleFinding(), Cond: DefaultPolicy().Conditions(),
		Attestations: idleConfirmed, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PlanReady {
		t.Fatalf("an undetermined check blocked the plan: %+v", Blocking(p.Checks, false))
	}
	g := Recheck(RecheckInput{Definition: d, Kind: KindApply, Target: instanceTarget(), Parameters: p.Parameters, Change: p.Change, Facts: f,
		Finding: idleFinding(), Cond: DefaultPolicy().Conditions(), Now: testNow})
	if g.OK || g.Reason != ReasonCheckFailed || !strings.Contains(g.Detail, "no_relation") {
		t.Fatalf("an undetermined check let an automation through: %+v", g)
	}
}

func TestRecheck(t *testing.T) {
	d := must(t, "aws.ec2.stop-idle-nonprod")
	p, err := Build(BuildInput{Definition: d, Target: instanceTarget(), Facts: instanceFacts(), Finding: idleFinding(),
		Cond: DefaultPolicy().Conditions(), Attestations: idleConfirmed, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	in := func() RecheckInput {
		return RecheckInput{Definition: d, Kind: KindApply, Target: instanceTarget(), Parameters: p.Parameters, Change: p.Change,
			Facts: instanceFacts(), Finding: idleFinding(), Cond: DefaultPolicy().Conditions(), Now: testNow}
	}
	if g := Recheck(in()); !g.OK {
		t.Fatalf("unchanged resource: %+v", g)
	}
	cases := map[string]struct {
		mutate func(in *RecheckInput)
		reason string
	}{
		"gone":           {func(in *RecheckInput) { in.Facts = Facts{} }, ReasonResourceMissing},
		"type changed":   {func(in *RecheckInput) { in.Facts.Attrs["instance.type"] = "m5.xlarge" }, ReasonResourceDrift},
		"state changed":  {func(in *RecheckInput) { in.Facts.State = "stopped" }, ReasonResourceDrift},
		"joined an ASG":  {func(in *RecheckInput) { in.Facts.Relations = []Relation{{Kind: RelScalingGroup, ID: "asg"}} }, ReasonCheckFailed},
		"stale evidence": {func(in *RecheckInput) { at := testNow.Add(-49 * time.Hour); in.Finding.EvidenceAt = &at }, ReasonStaleEvidence},
		"no evidence":    {func(in *RecheckInput) { in.Finding.EvidenceAt = nil }, ReasonStaleEvidence},
		"finding gone":   {func(in *RecheckInput) { in.Finding.Active = false }, ReasonCheckFailed},
		"tagged protect": {func(in *RecheckInput) { in.Facts.Tags[ProtectTag] = "" }, ReasonCheckFailed},
	}
	for name, c := range cases {
		i := in()
		c.mutate(&i)
		if g := Recheck(i); g.OK || g.Reason != c.reason {
			t.Errorf("%s: %+v, want %s", name, g, c.reason)
		}
	}
	// A rollback needs the state the apply produced, not the recommendation.
	rb := in()
	rb.Kind = KindRollback
	if g := Recheck(rb); g.OK || g.Reason != ReasonResourceDrift {
		t.Errorf("rollback of a running instance: %+v", g)
	}
	rb.Facts.State = "stopped"
	rb.Finding = FindingInfo{}
	if g := Recheck(rb); !g.OK {
		t.Errorf("rollback of a stopped instance: %+v", g)
	}
	rb.Facts.Tags[ProtectTag] = "true"
	if g := Recheck(rb); g.OK {
		t.Error("a rollback ignored the protection tag")
	}

	// gp3 back to gp2 waits for the modification to complete.
	gp3 := must(t, "aws.ebs.gp2-to-gp3")
	plan, err := Build(BuildInput{Definition: gp3, Target: volumeTarget(), Facts: volumeFacts("100", "gp2"), Finding: FindingInfo{Active: true},
		Cond: DefaultPolicy().Conditions(), Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	after := volumeFacts("100", "gp3")
	after.Attrs["volume.iops"], after.Attrs["volume.throughput"], after.Attrs["volume.modification_state"] = "3000", "125", "optimizing"
	undo := RecheckInput{Definition: gp3, Kind: KindRollback, Target: volumeTarget(), Parameters: plan.Parameters, Change: plan.Change,
		Facts: after, Cond: DefaultPolicy().Conditions(), Now: testNow}
	if g := Recheck(undo); g.OK || g.Reason != ReasonCheckFailed {
		t.Errorf("rollback while optimizing: %+v", g)
	}
	after.Attrs["volume.modification_state"] = "completed"
	if g := Recheck(undo); !g.OK {
		t.Errorf("rollback after completion: %+v", g)
	}
}

func TestVerifyOutcome(t *testing.T) {
	gp3 := must(t, "aws.ebs.gp2-to-gp3")
	plan, err := Build(BuildInput{Definition: gp3, Target: volumeTarget(), Facts: volumeFacts("100", "gp2"), Finding: FindingInfo{Active: true},
		Cond: DefaultPolicy().Conditions(), Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	after := volumeFacts("100", "gp3")
	after.Attrs["volume.iops"], after.Attrs["volume.throughput"], after.Attrs["volume.modification_state"] = "3000", "125", "optimizing"
	if r := VerifyOutcome(KindApply, plan.Change, plan.Rendered.Verification, after, testNow); r.Status != VerifyPassed {
		t.Errorf("gp3 applied: %+v", r)
	}
	after.Attrs["volume.iops"] = "2000"
	if r := VerifyOutcome(KindApply, plan.Change, plan.Rendered.Verification, after, testNow); r.Status != VerifyFailed {
		t.Errorf("wrong IOPS: %+v", r)
	}
	if r := VerifyOutcome(KindApply, plan.Change, plan.Rendered.Verification, volumeFacts("100", "gp2"), testNow); r.Status != VerifyFailed {
		t.Errorf("nothing changed: %+v", r)
	}
	unread := volumeFacts("100", "gp3")
	unread.Attrs["volume.iops"], unread.Attrs["volume.throughput"] = "3000", "125"
	delete(unread.Attrs, "volume.modification_state")
	if r := VerifyOutcome(KindApply, plan.Change, plan.Rendered.Verification, unread, testNow); r.Status != VerifyUnavailable {
		t.Errorf("unread modification state: %+v", r)
	}
	if r := VerifyOutcome(KindRollback, plan.Change, plan.Rendered.Verification, volumeFacts("100", "gp2"), testNow); r.Status != VerifyPassed {
		t.Errorf("rolled back: %+v", r)
	}
	if r := VerifyOutcome(KindRollback, plan.Change, plan.Rendered.Verification, after, testNow); r.Status != VerifyFailed {
		t.Errorf("not rolled back: %+v", r)
	}

	// A pending class counts until the maintenance window.
	rds := must(t, "aws.rds.rightsize")
	db := Facts{Exists: true, Provider: "aws", State: "available", Attrs: map[string]string{"db.class": "db.m5.xlarge", "db.pending_class": "",
		"db.pending_changes": "false", "db.multi_az": "true"}}
	dbTarget := Target{Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: TypeRDSInstance,
		ResourceID: "arn:aws:rds:ap-southeast-1:111122223333:db:orders"}
	dbPlan, err := Build(BuildInput{Definition: rds, Target: dbTarget, Facts: db, Finding: FindingInfo{Active: true, RecommendedType: "db.m5.large"},
		Cond: DefaultPolicy().Conditions(), Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if got := dbPlan.Rendered.Steps[1].Command; !strings.Contains(got, "--db-instance-identifier orders ") || !strings.Contains(got, "--no-apply-immediately") {
		t.Errorf("RDS command: %s", got)
	}
	db.Attrs["db.pending_class"] = "db.m5.large"
	if r := VerifyOutcome(KindApply, dbPlan.Change, dbPlan.Rendered.Verification, db, testNow); r.Status != VerifyPassed {
		t.Errorf("pending class: %+v", r)
	}
	db.Attrs["db.pending_class"] = ""
	if r := VerifyOutcome(KindApply, dbPlan.Change, dbPlan.Rendered.Verification, db, testNow); r.Status != VerifyFailed {
		t.Errorf("class not changed: %+v", r)
	}

	// A deleted volume verifies by being gone; a snapshot by being newer.
	del := must(t, "aws.ebs.delete-unattached")
	unattached := volumeFacts("100", "gp2")
	unattached.State = "available"
	delPlan, err := Build(BuildInput{Definition: del, Target: volumeTarget(), Facts: unattached, Finding: FindingInfo{Active: true},
		Cond: DefaultPolicy().Conditions(), Attestations: []string{"data_not_needed", "snapshot_decided"}, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if r := VerifyOutcome(KindApply, delPlan.Change, delPlan.Rendered.Verification, Facts{}, testNow); r.Status != VerifyPassed {
		t.Errorf("deleted volume: %+v", r)
	}
	if r := VerifyOutcome(KindApply, delPlan.Change, delPlan.Rendered.Verification, unattached, testNow); r.Status != VerifyFailed {
		t.Errorf("volume still there: %+v", r)
	}
	snap := must(t, "aws.ebs.snapshot-volume")
	snapPlan, err := Build(BuildInput{Definition: snap, Target: volumeTarget(), Facts: unattached, Cond: DefaultPolicy().Conditions(),
		Parameters: map[string]string{"purpose": "keep data of the old batch volume"}, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if !snapPlan.Savings.NoSavings || !snapPlan.Savings.EstimatedMonthly.IsZero() || len(snapPlan.Savings.Incurred) != 1 {
		t.Errorf("a snapshot must show no savings and its storage: %+v", snapPlan.Savings)
	}
	if got := snapPlan.Rendered.Steps[0].Command; !strings.HasSuffix(got, "--description 'keep data of the old batch volume'") {
		t.Errorf("the purpose is not quoted: %s", got)
	}
	unattached.Attrs["volume.latest_snapshot_at"] = testNow.Add(time.Minute).Format(time.RFC3339)
	if r := VerifyOutcome(KindApply, snapPlan.Change, snapPlan.Rendered.Verification, unattached, testNow); r.Status != VerifyPassed {
		t.Errorf("new snapshot: %+v", r)
	}
	unattached.Attrs["volume.latest_snapshot_at"] = testNow.Add(-time.Hour).Format(time.RFC3339)
	if r := VerifyOutcome(KindApply, snapPlan.Change, snapPlan.Rendered.Verification, unattached, testNow); r.Status != VerifyFailed {
		t.Errorf("old snapshot: %+v", r)
	}
	if _, err := Build(BuildInput{Definition: snap, Target: volumeTarget(), Facts: unattached, Parameters: map[string]string{"purpose": "x; rm -rf /"},
		Now: testNow}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a purpose with shell syntax: %v", err)
	}
}

func TestMissingResourceBlocksThePlan(t *testing.T) {
	p, err := Build(BuildInput{Definition: must(t, "aws.ebs.gp2-to-gp3"), Target: volumeTarget(), Facts: Facts{}, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != PlanBlocked || p.Checks[0].ID != "resource_exists" || p.Checks[0].Status != StatusFail || len(p.Hash) != 64 {
		t.Fatalf("%+v", p)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"vol-0abc": "vol-0abc", "a b": "'a b'", "it's": `'it'\''s'`, "$(id)": "'$(id)'", "": "''",
		"x;y": "'x;y'", "arn:aws:rds:eu-west-1:1:db:x": "arn:aws:rds:eu-west-1:1:db:x"} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestExecutionTransitions(t *testing.T) {
	allowed := [][2]string{{ExecPending, ExecPrechecking}, {ExecPending, ExecCancelled}, {ExecPrechecking, ExecStarting},
		{ExecPrechecking, ExecBlocked}, {ExecStarting, ExecRunning}, {ExecStarting, ExecUnknown}, {ExecStarting, ExecFailed},
		{ExecRunning, ExecSucceeded}, {ExecRunning, ExecFailed}, {ExecRunning, ExecTimedOut}, {ExecRunning, ExecCancelled},
		{ExecRunning, ExecUnknown}, {ExecUnknown, ExecSucceeded}, {ExecUnknown, ExecFailed},
		// The sweep gives up an execution no task picked up; nothing was started.
		{ExecPending, ExecFailed}, {ExecPrechecking, ExecFailed}}
	for _, p := range allowed {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must be allowed", p[0], p[1])
		}
	}
	// A finished execution never runs again, and nothing skips the recorded intent.
	for _, p := range [][2]string{{ExecSucceeded, ExecRunning}, {ExecFailed, ExecPending}, {ExecBlocked, ExecStarting}, {ExecPending, ExecStarting},
		{ExecPending, ExecRunning}, {ExecPrechecking, ExecRunning}, {ExecStarting, ExecSucceeded}, {ExecStarting, ExecCancelled},
		{ExecCancelled, ExecRunning}, {ExecTimedOut, ExecRunning}, {ExecUnknown, ExecRunning}, {ExecUnknown, ExecCancelled}} {
		if CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must not be allowed", p[0], p[1])
		}
	}
	for _, s := range []string{ExecPending, ExecPrechecking, ExecStarting, ExecRunning} {
		if !ExecActive(s) || ExecFinal(s) {
			t.Errorf("%s must hold the resource", s)
		}
	}
	for _, s := range []string{ExecSucceeded, ExecFailed, ExecBlocked, ExecTimedOut, ExecCancelled, ExecUnknown} {
		if ExecActive(s) {
			t.Errorf("%s must not hold the resource", s)
		}
	}
	want := []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, w := range want {
		if got := NextCheck(i); got != w {
			t.Errorf("NextCheck(%d) = %s, want %s", i, got, w)
		}
	}
}

func TestHandoff(t *testing.T) {
	d := must(t, "aws.ebs.gp2-to-gp3")
	f := volumeFacts("2000", "gp2")
	f.Tags["aws:cloudformation:stack-id"] = "arn:aws:cloudformation:ap-southeast-1:111122223333:stack/data/1"
	f.Relations = []Relation{{Kind: RelIaCStack, ID: "stack/data"}}
	p, err := Build(BuildInput{Definition: d, Target: volumeTarget(), Facts: f, Finding: FindingInfo{Active: true, MonthlySavings: dec("40"), Currency: "USD"},
		Cond: DefaultPolicy().Conditions(), Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	until := testNow.Add(72 * time.Hour)
	h := Handoff{PlaybookID: d.ID, PlaybookVersion: d.Version, PlaybookHash: d.ContentHash(), Origin: OriginBuiltin, Risk: d.Risk,
		Reversibility: d.Reversibility, Target: volumeTarget(), PlanSeq: 2, PlanStatus: p.Status, PlanHash: p.Hash, InspectedAt: &testNow,
		ActionID: "0e0f", ActionSummary: "Move data volumes | to gp3", ActionStatus: "approved", ApprovedHash: p.Hash, ApprovedUntil: &until,
		Change: p.Change, Checks: p.Checks, Rendered: p.Rendered, Savings: p.Savings, IaCManaged: "stack/data", GeneratedAt: testNow}
	for _, lang := range []string{"vi", "en"} {
		out := string(RenderHandoff(lang, h))
		for _, want := range []string{p.Hash, "vol-0abc", "aws.ebs.gp2-to-gp3", "--iops 6000", "2027-01-15T03:00:00Z", "stack/data",
			"# Terraform: aws_ebs_volume", "iops = 6000", "VolumeType: \"gp3\"", `Move data volumes \| to gp3`, "IOPS-month", "40.00 USD"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s hand-off lacks %q", lang, want)
			}
		}
		if strings.Contains(out, "{{") || strings.Contains(out, "%!") {
			t.Errorf("%s hand-off has an unresolved placeholder or a formatting error:\n%s", lang, out)
		}
	}
	vi, en := string(RenderHandoff("vi", h)), string(RenderHandoff("en", h))
	if !strings.Contains(vi, "không tức thời") || !strings.Contains(en, "not immediate") {
		t.Error("the hand-off must say that the rollback is not immediate")
	}
	if !strings.Contains(en, "none: the provider cannot simulate this change") {
		t.Error("the hand-off must not present precondition checks as a dry run")
	}
	// An approval of another plan is not shown as covering this one.
	h.ApprovedHash = strings.Repeat("0", 64)
	if out := string(RenderHandoff("en", h)); !strings.Contains(out, "covers another plan") {
		t.Error("an approval of another plan is shown as valid")
	}
	// Values from a cloud API cannot break out of the table or a code block.
	h.Target.ResourceID = "vol-1`|<script>"
	h.Rendered.Steps = []Step{{Text: Text{EN: "run"}, Command: "echo ``` ; rm"}}
	out := string(RenderHandoff("en", h))
	if !strings.Contains(out, "`vol-1'\\|<script>`") || strings.Contains(out, "vol-1`") || !strings.Contains(out, "````sh") {
		t.Errorf("unsafe values are not neutralized:\n%s", out)
	}
}
