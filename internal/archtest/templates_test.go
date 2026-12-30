package archtest

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/hungxqt/cost-telemetry/internal/playbook"
)

// The templates a customer deploys for managed remediation (ADR-0017) are a
// contract with the playbook library: the names of the automations and of
// their parameters. They are also the only place where a change to a
// customer resource is allowed, so what they may do is pinned here.

var customerDir = filepath.Join("..", "..", "deploy", "customer")

func readCustomerFile(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{customerDir}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// loadYAML decodes a YAML file. CloudFormation's short tags (!Ref, !Sub, !If)
// decode as their plain scalar, sequence or mapping.
func loadYAML(t *testing.T, parts ...string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(readCustomerFile(t, parts...)), &doc); err != nil {
		t.Fatalf("%s: %v", filepath.Join(parts...), err)
	}
	return doc
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case nil:
		return nil
	}
	return []any{v}
}

// statements returns every IAM statement below v, including those inside
// Fn::If branches.
func statements(v any) []map[string]any {
	var out []map[string]any
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["Effect"]; ok {
			if _, ok := x["Action"]; ok {
				return []map[string]any{x}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			out = append(out, statements(x[k])...)
		}
	case []any:
		for _, e := range x {
			out = append(out, statements(e)...)
		}
	}
	return out
}

// actions returns the sorted actions of the statements with the effect.
func actions(stmts []map[string]any, effect string) []string {
	set := map[string]bool{}
	for _, s := range stmts {
		if s["Effect"] != effect {
			continue
		}
		for _, a := range asList(s["Action"]) {
			set[a.(string)] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func rolePolicies(t *testing.T, resources map[string]any, name string) []map[string]any {
	t.Helper()
	role := asMap(asMap(resources[name])["Properties"])
	if role == nil {
		t.Fatalf("template has no role %s", name)
	}
	return statements(role["Policies"])
}

func TestAWSRemediationTemplateMatchesLibrary(t *testing.T) {
	doc := loadYAML(t, "remediation", "aws", "remediation.cfn.yaml")
	resources := asMap(doc["Resources"])
	documents := map[string]map[string]any{}
	for _, r := range resources {
		res := asMap(r)
		if res["Type"] != "AWS::SSM::Document" {
			continue
		}
		props := asMap(res["Properties"])
		documents[props["Name"].(string)] = props
	}

	wanted := map[string]map[string]string{}
	for _, d := range playbook.Builtin() {
		if d.Automation == nil || d.Automation.Mechanism != playbook.MechanismAWSSSM {
			continue
		}
		wanted[d.Automation.Apply.Name] = d.Automation.Apply.Parameters
		if d.Automation.Rollback != nil {
			wanted[d.Automation.Rollback.Name] = d.Automation.Rollback.Parameters
		}
	}
	if len(wanted) == 0 {
		t.Fatal("the library has no Systems Manager automation")
	}
	if got, want := slices.Sorted(maps.Keys(documents)), slices.Sorted(maps.Keys(wanted)); !slices.Equal(got, want) {
		t.Fatalf("documents = %v, the library starts %v", got, want)
	}
	trigger := rolePolicies(t, resources, "TriggerRole")
	for name, params := range wanted {
		props := documents[name]
		content := asMap(props["Content"])
		if props["DocumentType"] != "Automation" || props["UpdateMethod"] != "NewVersion" {
			t.Errorf("%s: must be an Automation document whose changes create a new version", name)
		}
		// The caller never chooses the role a document runs with.
		if role, _ := content["assumeRole"].(string); !strings.Contains(role, ":role/${ExecutionRoleName}") {
			t.Errorf("%s: assumeRole must be the execution role, fixed in the document; got %q", name, role)
		}
		got := slices.Sorted(maps.Keys(asMap(content["parameters"])))
		if want := slices.Sorted(maps.Keys(params)); !slices.Equal(got, want) {
			t.Errorf("%s: parameters = %v, the library sends %v", name, got, want)
		}
		// Every automation is told which execution started it.
		if !slices.Contains(slices.Collect(maps.Values(params)), "{{"+playbook.ExecutionIDField+"}}") {
			t.Errorf("%s: the library must send the execution ID", name)
		}
		steps := asList(content["mainSteps"])
		if first := asMap(steps[0]); first["name"] != "AssertAutomationAllowed" || first["action"] != "aws:assertAwsResourceProperty" {
			t.Errorf("%s: the first step must read the customer's kill switch", name)
		}
		// Every change is preceded by a check of the approval tag.
		text := readCustomerFile(t, "remediation", "aws", "remediation.cfn.yaml")
		if !strings.Contains(text, `Name: "tag:ct:remediation"`) {
			t.Errorf("%s: documents must select resources by the tag ct:remediation", name)
		}
		// The trigger role may start the document only at a pinned version.
		pinned := false
		for _, s := range trigger {
			res := asList(s["Resource"])
			if s["Action"] != "ssm:StartAutomationExecution" || len(res) == 0 {
				continue
			}
			if arn, _ := res[0].(string); strings.Contains(arn, ":automation-definition/"+name+":${Version") {
				cond := asMap(asMap(s["Condition"])["StringEquals"])
				pinned = cond["ssm:DocumentVersion"] != nil
			}
		}
		if !pinned {
			t.Errorf("%s: the trigger role must start it only at the version the customer approved", name)
		}
	}
}

func TestAWSRemediationRolesAreLeastPrivilege(t *testing.T) {
	doc := loadYAML(t, "remediation", "aws", "remediation.cfn.yaml")
	resources := asMap(doc["Resources"])

	// The role the cell assumes starts, reads and stops automations. It has
	// no action that changes a resource.
	trigger := rolePolicies(t, resources, "TriggerRole")
	if got, want := actions(trigger, "Allow"), []string{"iam:PassRole", "ssm:AddTagsToResource", "ssm:DescribeAutomationExecutions",
		"ssm:GetAutomationExecution", "ssm:StartAutomationExecution", "ssm:StopAutomationExecution"}; !slices.Equal(got, want) {
		t.Errorf("trigger role allows %v, want %v", got, want)
	}
	for _, s := range trigger {
		if s["Action"] == "iam:PassRole" {
			if asMap(asMap(s["Condition"])["StringEquals"])["iam:PassedToService"] != "ssm.amazonaws.com" || strings.Contains(s["Resource"].(string), "*") {
				t.Error("iam:PassRole must name the execution role and Systems Manager only")
			}
		}
		// Details and stopping are limited to automations the cell started.
		if acts := asList(s["Action"]); slices.Contains(acts, any("ssm:GetAutomationExecution")) || slices.Contains(acts, any("ssm:StopAutomationExecution")) {
			if asMap(asMap(s["Condition"])["StringEquals"])["aws:ResourceTag/ct-remediation"] != "execution" {
				t.Error("reading and stopping an automation must require the cell's own tag")
			}
		}
		if s["Action"] == "ssm:AddTagsToResource" {
			cond := asMap(s["Condition"])
			if asMap(cond["ForAllValues:StringLike"])["aws:TagKeys"] == nil || asMap(cond["Null"])["aws:TagKeys"] != "false" {
				t.Error("tagging must be limited to the cell's tag keys, with a Null check: ForAllValues is true for an empty set")
			}
		}
	}
	trust := statements(asMap(asMap(resources["TriggerRole"])["Properties"])["AssumeRolePolicyDocument"])
	if len(trust) != 1 || asMap(asMap(trust[0]["Condition"])["StringEquals"])["sts:ExternalId"] == nil || asMap(trust[0]["Principal"])["AWS"] != "CellRemediationRoleArn" {
		t.Error("the trigger role must trust the cell's remediation role only, with an ExternalId")
	}

	// The role the documents run with: no delete, no terminate, no purchase.
	execution := rolePolicies(t, resources, "ExecutionRole")
	if got, want := actions(execution, "Allow"), []string{"ec2:CreateSnapshot", "ec2:CreateTags", "ec2:DescribeInstanceStatus", "ec2:DescribeInstances",
		"ec2:DescribeSnapshots", "ec2:DescribeVolumes", "ec2:DescribeVolumesModifications", "ec2:ModifyVolume", "ec2:StartInstances", "ec2:StopInstances",
		"kms:CreateGrant", "ssm:GetParameter"}; !slices.Equal(got, want) {
		t.Errorf("execution role allows %v, want %v", got, want)
	}
	changes := []string{"ec2:CreateSnapshot", "ec2:ModifyVolume", "ec2:StartInstances", "ec2:StopInstances"}
	for _, s := range execution {
		if s["Effect"] != "Allow" {
			continue
		}
		for _, a := range asList(s["Action"]) {
			res, _ := s["Resource"].(string)
			if !slices.Contains(changes, a.(string)) || strings.Contains(res, "::snapshot/") {
				continue
			}
			if asMap(asMap(s["Condition"])["StringEquals"])["aws:ResourceTag/ct:remediation"] != "allowed" {
				t.Errorf("%s must be limited to resources tagged ct:remediation=allowed", a)
			}
		}
	}
	if got := actions(execution, "Deny"); !slices.Equal(got, changes) {
		t.Errorf("protected resources must be denied for %v, got %v", changes, got)
	}
	for _, s := range execution {
		if s["Effect"] == "Deny" && asMap(asMap(s["Condition"])["Null"])["aws:ResourceTag/ct:protect"] != "false" {
			t.Error("the deny must apply to every resource that has the tag ct:protect")
		}
	}
	exTrust := statements(asMap(asMap(resources["ExecutionRole"])["Properties"])["AssumeRolePolicyDocument"])
	cond := asMap(exTrust[0]["Condition"])
	if len(exTrust) != 1 || asMap(exTrust[0]["Principal"])["Service"] != "ssm.amazonaws.com" || asMap(cond["StringEquals"])["aws:SourceAccount"] == nil ||
		asMap(cond["ArnLike"])["aws:SourceArn"] == nil {
		t.Error("the execution role must trust Systems Manager only, for automations of this account (confused deputy)")
	}
}

func TestTelemetryRoleOnlyReads(t *testing.T) {
	doc := loadYAML(t, "telemetry-read-role.cfn.yaml")
	stmts := rolePolicies(t, asMap(doc["Resources"]), "TelemetryReadRole")
	read := regexp.MustCompile(`^[a-z0-9-]+:(Describe|Get|List)[A-Za-z]+$`)
	got := actions(stmts, "Allow")
	for _, a := range got {
		if !read.MatchString(a) {
			t.Errorf("the telemetry role allows %s, which is not a read", a)
		}
	}
	// What the AWS inspector calls (internal/provider/aws/inspect.go).
	for _, a := range []string{"autoscaling:DescribeAutoScalingInstances", "ec2:DescribeInstanceAttribute", "ec2:DescribeInstanceTypes", "ec2:DescribeInstances",
		"ec2:DescribeSnapshots", "ec2:DescribeVolumes", "ec2:DescribeVolumesModifications", "elasticloadbalancing:DescribeLoadBalancers",
		"elasticloadbalancing:DescribeTargetGroups", "elasticloadbalancing:DescribeTargetHealth", "rds:DescribeDBInstances"} {
		if !slices.Contains(got, a) {
			t.Errorf("AllowResourceInspection must grant %s", a)
		}
	}
	if conds := asMap(doc["Conditions"]); conds["InspectResources"] == nil || asMap(asMap(doc["Parameters"])["AllowResourceInspection"])["Default"] != "false" {
		t.Error("resource inspection must be opt-in")
	}
}

func TestAzureAndGCPAutomationMatchesLibrary(t *testing.T) {
	bicep := readCustomerFile(t, "remediation", "azure", "remediation.bicep")
	seen := map[string]bool{}
	for _, d := range playbook.Builtin() {
		if d.Automation == nil {
			continue
		}
		refs := []playbook.AutomationRef{d.Automation.Apply}
		if d.Automation.Rollback != nil {
			refs = append(refs, *d.Automation.Rollback)
		}
		for _, ref := range refs {
			params := slices.Sorted(maps.Keys(ref.Parameters))
			switch d.Automation.Mechanism {
			case playbook.MechanismAzureRunbook:
				seen["azure"] = true
				script := readCustomerFile(t, "remediation", "azure", "runbooks", ref.Name+".ps1")
				declared := regexp.MustCompile(`(?m)^\s*\[Parameter\(Mandatory = \$true\)\]\[string\]\$([A-Za-z]+)`).FindAllStringSubmatch(script, -1)
				var got []string
				for _, m := range declared {
					got = append(got, m[1])
				}
				sort.Strings(got)
				if !slices.Equal(got, params) {
					t.Errorf("%s: runbook parameters = %v, the library sends %v", ref.Name, got, params)
				}
				if !strings.Contains(bicep, "name: '"+ref.Name+"'") {
					t.Errorf("%s: remediation.bicep does not declare the runbook", ref.Name)
				}
				for _, guard := range []string{"CT-AutomationState", "ct:protect", "ct:remediation", "Connect-AzAccount -Identity"} {
					if !strings.Contains(script, guard) {
						t.Errorf("%s: the runbook must check %s", ref.Name, guard)
					}
				}
			case playbook.MechanismGCPWorkflow:
				seen["gcp"] = true
				source := readCustomerFile(t, "remediation", "gcp", "workflows", ref.Name+".yaml")
				var wf map[string]any
				if err := yaml.Unmarshal([]byte(source), &wf); err != nil || asMap(wf["main"]) == nil {
					t.Fatalf("%s: not a workflow: %v", ref.Name, err)
				}
				for _, p := range params {
					if !strings.Contains(source, "args."+p) {
						t.Errorf("%s: the workflow does not read the argument %s", ref.Name, p)
					}
				}
				for _, guard := range []string{"CT_AUTOMATION_STATE", "CT_TARGET_PROJECTS", "ct-protect", "ct-remediation"} {
					if !strings.Contains(source, guard) {
						t.Errorf("%s: the workflow must check %s", ref.Name, guard)
					}
				}
			}
		}
	}
	if !seen["azure"] || !seen["gcp"] {
		t.Fatalf("the library has no Azure or Google Cloud automation: %v", seen)
	}
}

// TestCustomerTemplatesNeverDestroy scans everything a customer deploys. The
// product never deletes data, terminates compute or buys a commitment, with
// or without managed remediation.
func TestCustomerTemplatesNeverDestroy(t *testing.T) {
	forbidden := regexp.MustCompile(`(?i)\b(ec2|rds|s3|ebs|dynamodb|elasticloadbalancing):(Delete|Terminate|Purchase|Deregister)[A-Za-z]*|` +
		`savingsplans:|PurchaseReserved|iam:(Put|Attach|Create|Delete|Update)[A-Za-z]*|Remove-Az[A-Za-z]+|Set-AzVM\b|Update-AzVM\b|` +
		`\.(instances|disks|snapshots)\.delete|compute\.(instances|disks|snapshots)\.(delete|setMachineType|create)|` +
		`Microsoft\.[A-Za-z.]+/(delete|write)\b|Action:\s*["']?\*["']?\s*$|roles/(owner|editor)\b`)
	count := 0
	err := filepath.WalkDir(customerDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".md") || strings.Contains(path, ".terraform") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		count++
		for i, line := range strings.Split(string(raw), "\n") {
			if m := forbidden.FindString(line); m != "" {
				t.Errorf("%s:%d: %q is not allowed in a customer template", path, i+1, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count < 10 {
		t.Fatalf("scanned %d files; the customer templates were not found", count)
	}
}
