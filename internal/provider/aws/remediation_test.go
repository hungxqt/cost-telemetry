package aws

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing/types"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
	"github.com/hungxqt/cost-telemetry/internal/remediation"
)

func apiErr(code string) error {
	return &smithy.GenericAPIError{Code: code, Message: code + " happened", Fault: smithy.FaultClient}
}

// fakeAccount answers the Describe calls of one account. An entry in fail
// makes the named call return that error.
type fakeAccount struct {
	volumes       []ec2types.Volume
	modifications []ec2types.VolumeModification
	snapshots     []ec2types.Snapshot
	instances     []ec2types.Instance
	types         []ec2types.InstanceTypeInfo
	stopProtected bool
	asg           []astypes.AutoScalingInstanceDetails
	groups        []elbv2types.TargetGroup
	targets       map[string][]string // target group ARN -> target IDs
	classic       []elbtypes.LoadBalancerDescription
	databases     []rdstypes.DBInstance
	fail          map[string]error
	calls         map[string]int
}

func (f *fakeAccount) call(name string) error {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[name]++
	return f.fail[name]
}

func (f *fakeAccount) DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	return &ec2.DescribeVolumesOutput{Volumes: f.volumes}, f.call("DescribeVolumes")
}

func (f *fakeAccount) DescribeVolumesModifications(context.Context, *ec2.DescribeVolumesModificationsInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesModificationsOutput, error) {
	return &ec2.DescribeVolumesModificationsOutput{VolumesModifications: f.modifications}, f.call("DescribeVolumesModifications")
}

func (f *fakeAccount) DescribeSnapshots(_ context.Context, in *ec2.DescribeSnapshotsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSnapshotsOutput, error) {
	if !slices.Equal(in.OwnerIds, []string{"self"}) {
		return nil, errors.New("snapshots of other accounts were asked for")
	}
	return &ec2.DescribeSnapshotsOutput{Snapshots: f.snapshots}, f.call("DescribeSnapshots")
}

func (f *fakeAccount) DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: f.instances}}}, f.call("DescribeInstances")
}

func (f *fakeAccount) DescribeInstanceAttribute(context.Context, *ec2.DescribeInstanceAttributeInput, ...func(*ec2.Options)) (*ec2.DescribeInstanceAttributeOutput, error) {
	return &ec2.DescribeInstanceAttributeOutput{DisableApiStop: &ec2types.AttributeBooleanValue{Value: awssdk.Bool(f.stopProtected)}},
		f.call("DescribeInstanceAttribute")
}

func (f *fakeAccount) DescribeInstanceTypes(_ context.Context, in *ec2.DescribeInstanceTypesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstanceTypesOutput, error) {
	var out []ec2types.InstanceTypeInfo
	for _, t := range f.types {
		if slices.Contains(in.InstanceTypes, t.InstanceType) {
			out = append(out, t)
		}
	}
	return &ec2.DescribeInstanceTypesOutput{InstanceTypes: out}, f.call("DescribeInstanceTypes")
}

func (f *fakeAccount) DescribeAutoScalingInstances(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
	return &autoscaling.DescribeAutoScalingInstancesOutput{AutoScalingInstances: f.asg}, f.call("DescribeAutoScalingInstances")
}

func (f *fakeAccount) DescribeTargetGroups(context.Context, *elbv2.DescribeTargetGroupsInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupsOutput, error) {
	return &elbv2.DescribeTargetGroupsOutput{TargetGroups: f.groups}, f.call("DescribeTargetGroups")
}

func (f *fakeAccount) DescribeTargetHealth(_ context.Context, in *elbv2.DescribeTargetHealthInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error) {
	out := &elbv2.DescribeTargetHealthOutput{}
	for _, id := range f.targets[awssdk.ToString(in.TargetGroupArn)] {
		out.TargetHealthDescriptions = append(out.TargetHealthDescriptions, elbv2types.TargetHealthDescription{Target: &elbv2types.TargetDescription{Id: awssdk.String(id)}})
	}
	return out, f.call("DescribeTargetHealth")
}

func (f *fakeAccount) DescribeLoadBalancers(context.Context, *elb.DescribeLoadBalancersInput, ...func(*elb.Options)) (*elb.DescribeLoadBalancersOutput, error) {
	return &elb.DescribeLoadBalancersOutput{LoadBalancerDescriptions: f.classic}, f.call("DescribeLoadBalancers")
}

func (f *fakeAccount) DescribeDBInstances(context.Context, *rds.DescribeDBInstancesInput, ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	return &rds.DescribeDBInstancesOutput{DBInstances: f.databases}, f.call("DescribeDBInstances")
}

func inspectorOf(f *fakeAccount) Inspector {
	return Inspector{Clients: func(_ context.Context, _ provider.Source, account, region string) (InspectClients, error) {
		if account != "111122223333" || region != "ap-southeast-1" {
			return InspectClients{}, fmt.Errorf("clients asked for %s %s", account, region)
		}
		return InspectClients{EC2: f, AutoScaling: f, ELBv2: f, ELB: f, RDS: f}, nil
	}}
}

func target(resourceType, id string, hints map[string]string) playbook.Target {
	return playbook.Target{Provider: "aws", AccountID: "111122223333", Region: "ap-southeast-1", ResourceType: resourceType, ResourceID: id, Hints: hints}
}

func related(f playbook.Facts, kind string) []string {
	var out []string
	for _, r := range f.Related(kind) {
		out = append(out, r.ID)
	}
	return out
}

func TestInspectVolume(t *testing.T) {
	started := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	acct := &fakeAccount{
		volumes: []ec2types.Volume{{VolumeId: awssdk.String("vol-0abc"), State: ec2types.VolumeStateInUse, VolumeType: ec2types.VolumeTypeGp2,
			Size: awssdk.Int32(500), Iops: awssdk.Int32(1500), MultiAttachEnabled: awssdk.Bool(false), Encrypted: awssdk.Bool(true),
			Attachments: []ec2types.VolumeAttachment{{InstanceId: awssdk.String("i-0web"), Device: awssdk.String("/dev/sdf")}},
			Tags: []ec2types.Tag{{Key: awssdk.String("environment"), Value: awssdk.String("dev")},
				{Key: awssdk.String("aws:cloudformation:stack-id"), Value: awssdk.String("arn:aws:cloudformation:ap-southeast-1:111122223333:stack/data/1")},
				{Key: awssdk.String("aws:cloudformation:stack-name"), Value: awssdk.String("data")}}}},
		modifications: []ec2types.VolumeModification{
			{ModificationState: ec2types.VolumeModificationStateCompleted, StartTime: awssdk.Time(started.Add(-48 * time.Hour))},
			{ModificationState: ec2types.VolumeModificationStateOptimizing, StartTime: awssdk.Time(started)}},
		snapshots: []ec2types.Snapshot{{StartTime: awssdk.Time(started.Add(-time.Hour))}, {StartTime: awssdk.Time(started.Add(time.Hour))}},
		asg:       []astypes.AutoScalingInstanceDetails{{InstanceId: awssdk.String("i-0web"), AutoScalingGroupName: awssdk.String("web-asg")}},
	}
	f, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEBSVolume, "vol-0abc", nil))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"volume.type": "gp2", "volume.size_gib": "500", "volume.iops": "1500", "volume.throughput": "",
		"volume.multi_attach": "false", "volume.encrypted": "true", "volume.modification_state": "optimizing",
		"volume.modification_at": "2027-01-10T08:00:00Z", "volume.snapshot_count": "2", "volume.latest_snapshot_at": "2027-01-10T09:00:00Z"}
	for k, v := range want {
		if f.Attrs[k] != v {
			t.Errorf("%s = %q, want %q", k, f.Attrs[k], v)
		}
	}
	if !f.Exists || f.State != "in-use" || f.Tags["environment"] != "dev" || len(f.Unknown) != 0 {
		t.Errorf("facts = %+v", f)
	}
	if got := related(f, playbook.RelAttachedTo); !slices.Equal(got, []string{"i-0web"}) {
		t.Errorf("attached to %v", got)
	}
	if got := related(f, playbook.RelAttachedScalingGroup); !slices.Equal(got, []string{"web-asg"}) {
		t.Errorf("attached scaling group %v", got)
	}
	if by, ok := playbook.IaCManaged(nil, f); !ok || by != "cloudformation:data" {
		t.Errorf("IaC marker = %q, %v", by, ok)
	}

	// A volume that is gone is a fact, not an error.
	acct.fail = map[string]error{"DescribeVolumes": apiErr("InvalidVolume.NotFound")}
	if f, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEBSVolume, "vol-0abc", nil)); err != nil || f.Exists {
		t.Errorf("missing volume: %+v, %v", f, err)
	}
	// Without the Describe permission nothing is known, and the caller is told why.
	acct.fail = map[string]error{"DescribeVolumes": apiErr("UnauthorizedOperation")}
	_, err = inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEBSVolume, "vol-0abc", nil))
	if status, _ := provider.StatusOf(err); status != provider.StatusPermissionDenied {
		t.Errorf("denied volume: %v", err)
	}
	acct.fail = map[string]error{"DescribeVolumes": apiErr("RequestLimitExceeded")}
	_, err = inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEBSVolume, "vol-0abc", nil))
	if !provider.Retryable(err) {
		t.Errorf("throttled volume must be retryable: %v", err)
	}
	// What a missing permission hides is reported as not read, never as "none".
	acct.fail = map[string]error{"DescribeVolumesModifications": apiErr("UnauthorizedOperation"), "DescribeSnapshots": apiErr("UnauthorizedOperation"),
		"DescribeAutoScalingInstances": apiErr("AccessDenied")}
	f, err = inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEBSVolume, "vol-0abc", nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"volume.modification_state", "volume.snapshot_count", playbook.RelAttachedScalingGroup} {
		if !f.Unread(what) {
			t.Errorf("%s must be reported as not read: %v", what, f.Unknown)
		}
	}
	if _, ok := f.Attrs["volume.modification_state"]; ok {
		t.Error("an unread attribute has a value")
	}
	// Resources of other kinds, or without an account and Region, are refused.
	if _, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target("LambdaFunction", "fn", nil)); err == nil {
		t.Error("an unsupported resource type was inspected")
	}
	bad := target(playbook.TypeEBSVolume, "vol-0abc", nil)
	bad.Region = ""
	if _, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, bad); err == nil {
		t.Error("a target without a Region was inspected")
	}
}

func TestInspectInstance(t *testing.T) {
	acct := &fakeAccount{
		instances: []ec2types.Instance{{InstanceId: awssdk.String("i-0web"), InstanceType: "m5d.large", State: &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
			RootDeviceType: ec2types.DeviceTypeEbs, Architecture: ec2types.ArchitectureValuesX8664, VirtualizationType: ec2types.VirtualizationTypeHvm,
			VpcId: awssdk.String("vpc-1"), PrivateIpAddress: awssdk.String("10.0.0.5"),
			NetworkInterfaces: []ec2types.InstanceNetworkInterface{{Association: &ec2types.InstanceNetworkInterfaceAssociation{IpOwnerId: awssdk.String("amazon")}}},
			Tags:              []ec2types.Tag{{Key: awssdk.String("environment"), Value: awssdk.String("dev")}, {Key: awssdk.String("eks:cluster-name"), Value: awssdk.String("apps")}}}},
		types: []ec2types.InstanceTypeInfo{
			{InstanceType: "m5d.large", InstanceStorageSupported: awssdk.Bool(true),
				InstanceStorageInfo: &ec2types.InstanceStorageInfo{Disks: []ec2types.DiskInfo{{Count: awssdk.Int32(1)}}}},
			{InstanceType: "m7g.large", ProcessorInfo: &ec2types.ProcessorInfo{SupportedArchitectures: []ec2types.ArchitectureType{ec2types.ArchitectureTypeArm64}},
				SupportedVirtualizationTypes: []ec2types.VirtualizationType{ec2types.VirtualizationTypeHvm}}},
		stopProtected: true,
		asg:           []astypes.AutoScalingInstanceDetails{{InstanceId: awssdk.String("i-0web"), AutoScalingGroupName: awssdk.String("web-asg")}},
		groups: []elbv2types.TargetGroup{
			{TargetGroupArn: awssdk.String("tg-web"), TargetGroupName: awssdk.String("web"), TargetType: elbv2types.TargetTypeEnumInstance, VpcId: awssdk.String("vpc-1")},
			{TargetGroupArn: awssdk.String("tg-ip"), TargetGroupName: awssdk.String("ip"), TargetType: elbv2types.TargetTypeEnumIp, VpcId: awssdk.String("vpc-1")},
			{TargetGroupArn: awssdk.String("tg-other"), TargetGroupName: awssdk.String("other"), TargetType: elbv2types.TargetTypeEnumInstance, VpcId: awssdk.String("vpc-2")},
			{TargetGroupArn: awssdk.String("tg-fn"), TargetGroupName: awssdk.String("fn"), TargetType: elbv2types.TargetTypeEnumLambda}},
		targets: map[string][]string{"tg-web": {"i-0other", "i-0web"}, "tg-ip": {"10.0.0.5"}, "tg-other": {"i-0web"}},
		classic: []elbtypes.LoadBalancerDescription{{LoadBalancerName: awssdk.String("legacy"), Instances: []elbtypes.Instance{{InstanceId: awssdk.String("i-0web")}}}},
	}
	f, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEC2Instance, "i-0web", map[string]string{"recommended_type": "m7g.large"}))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"instance.type": "m5d.large", "instance.root_device_type": "ebs", "instance.instance_store_volumes": "1",
		"instance.lifecycle": "on-demand", "instance.stop_protection": "true", "instance.public_ip_ephemeral": "true",
		"instance.architecture": "x86_64", "instance.virtualization": "hvm", "instance.target_architectures": "arm64", "instance.target_virtualization": "hvm"}
	for k, v := range want {
		if f.Attrs[k] != v {
			t.Errorf("%s = %q, want %q", k, f.Attrs[k], v)
		}
	}
	if f.State != "running" || len(f.Unknown) != 0 {
		t.Errorf("state %s, unknown %v", f.State, f.Unknown)
	}
	if got := related(f, playbook.RelScalingGroup); !slices.Equal(got, []string{"web-asg"}) {
		t.Errorf("scaling group %v", got)
	}
	if got := related(f, playbook.RelCluster); !slices.Equal(got, []string{"eks:cluster-name=apps"}) {
		t.Errorf("cluster %v", got)
	}
	// The instance target, its private IP as an IP target, and the Classic
	// Load Balancer; not the group of another VPC.
	if got := related(f, playbook.RelLoadBalancer); !slices.Equal(got, []string{"web", "ip", "legacy"}) {
		t.Errorf("load balancers %v", got)
	}
	if acct.calls["DescribeTargetHealth"] != 2 {
		t.Errorf("%d target groups were read, want the 2 that can hold the instance", acct.calls["DescribeTargetHealth"])
	}

	// More target groups than the inspector reads: the relation is not
	// determined, which blocks an automation.
	many := *acct
	many.calls, many.classic, many.targets = nil, nil, nil
	many.groups = nil
	for n := range maxTargetGroups + 1 {
		many.groups = append(many.groups, elbv2types.TargetGroup{TargetGroupArn: awssdk.String(fmt.Sprint("tg-", n)), TargetType: elbv2types.TargetTypeEnumInstance,
			VpcId: awssdk.String("vpc-1")})
	}
	f, err = inspectorOf(&many).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEC2Instance, "i-0web", nil))
	if err != nil || !f.Unread(playbook.RelLoadBalancer) || many.calls["DescribeTargetHealth"] != maxTargetGroups {
		t.Errorf("many target groups: unknown %v, %d reads, %v", f.Unknown, many.calls["DescribeTargetHealth"], err)
	}

	// Missing permissions leave the relations not determined; the group's own
	// tag still shows membership.
	acct.fail = map[string]error{"DescribeAutoScalingInstances": apiErr("AccessDenied"), "DescribeTargetGroups": apiErr("AccessDenied"),
		"DescribeInstanceAttribute": apiErr("UnauthorizedOperation"), "DescribeInstanceTypes": apiErr("UnauthorizedOperation")}
	f, err = inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEC2Instance, "i-0web", nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{playbook.RelScalingGroup, playbook.RelLoadBalancer, "instance.stop_protection", "instance.instance_store_volumes"} {
		if !f.Unread(what) {
			t.Errorf("%s must be reported as not read: %v", what, f.Unknown)
		}
	}
	acct.instances[0].Tags = append(acct.instances[0].Tags, ec2types.Tag{Key: awssdk.String("aws:autoscaling:groupName"), Value: awssdk.String("web-asg")})
	f, _ = inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeEC2Instance, "i-0web", nil))
	if f.Unread(playbook.RelScalingGroup) || len(related(f, playbook.RelScalingGroup)) != 1 {
		t.Errorf("the Auto Scaling tag was ignored: %v", f.Relations)
	}
}

func TestInspectDatabase(t *testing.T) {
	acct := &fakeAccount{databases: []rdstypes.DBInstance{{DBInstanceIdentifier: awssdk.String("orders"), DBInstanceStatus: awssdk.String("available"),
		DBInstanceClass: awssdk.String("db.m5.xlarge"), MultiAZ: awssdk.Bool(false), Engine: awssdk.String("postgres"),
		PendingModifiedValues:            &rdstypes.PendingModifiedValues{DBInstanceClass: awssdk.String("db.m5.large")},
		ReadReplicaDBInstanceIdentifiers: []string{"orders-ro"}, TagList: []rdstypes.Tag{{Key: awssdk.String("environment"), Value: awssdk.String("prod")}}}}}
	f, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{},
		target(playbook.TypeRDSInstance, "arn:aws:rds:ap-southeast-1:111122223333:db:orders", nil))
	if err != nil {
		t.Fatal(err)
	}
	if f.State != "available" || f.Attrs["db.class"] != "db.m5.xlarge" || f.Attrs["db.pending_class"] != "db.m5.large" ||
		f.Attrs["db.pending_changes"] != "true" || f.Attrs["db.multi_az"] != "false" || f.Tags["environment"] != "prod" ||
		!slices.Equal(related(f, playbook.RelReplica), []string{"orders-ro"}) {
		t.Errorf("facts = %+v", f)
	}
	acct.fail = map[string]error{"DescribeDBInstances": apiErr("DBInstanceNotFound")}
	if f, err := inspectorOf(acct).Inspect(context.Background(), provider.Source{}, target(playbook.TypeRDSInstance, "orders", nil)); err != nil || f.Exists {
		t.Errorf("missing database: %+v, %v", f, err)
	}
}

// fakeSSM records what the executor asks of Systems Manager.
type fakeSSM struct {
	start     *ssm.StartAutomationExecutionInput
	describe  *ssm.DescribeAutomationExecutionsInput
	stop      *ssm.StopAutomationExecutionInput
	startErr  error
	statusErr error
	found     []ssmtypes.AutomationExecutionMetadata
	status    ssmtypes.AutomationExecutionStatus
	starts    int
}

func (f *fakeSSM) StartAutomationExecution(_ context.Context, in *ssm.StartAutomationExecutionInput, _ ...func(*ssm.Options)) (*ssm.StartAutomationExecutionOutput, error) {
	f.start = in
	f.starts++
	if f.startErr != nil {
		return nil, f.startErr
	}
	return &ssm.StartAutomationExecutionOutput{AutomationExecutionId: awssdk.String("auto-1")}, nil
}

func (f *fakeSSM) DescribeAutomationExecutions(_ context.Context, in *ssm.DescribeAutomationExecutionsInput, _ ...func(*ssm.Options)) (*ssm.DescribeAutomationExecutionsOutput, error) {
	f.describe = in
	return &ssm.DescribeAutomationExecutionsOutput{AutomationExecutionMetadataList: f.found}, nil
}

func (f *fakeSSM) GetAutomationExecution(context.Context, *ssm.GetAutomationExecutionInput, ...func(*ssm.Options)) (*ssm.GetAutomationExecutionOutput, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	return &ssm.GetAutomationExecutionOutput{AutomationExecution: &ssmtypes.AutomationExecution{AutomationExecutionStatus: f.status,
		FailureMessage: awssdk.String(""), Outputs: map[string][]string{"ModifyVolume.State": {"optimizing"}}}}, nil
}

func (f *fakeSSM) StopAutomationExecution(_ context.Context, in *ssm.StopAutomationExecutionInput, _ ...func(*ssm.Options)) (*ssm.StopAutomationExecutionOutput, error) {
	f.stop = in
	return &ssm.StopAutomationExecutionOutput{}, nil
}

const execID = "0b0c0d0e-1111-4222-8333-444455556666"

func TestAutomationStartsOnlyThePinnedDocument(t *testing.T) {
	api := &fakeSSM{}
	var region string
	a := Automation{Client: func(_ context.Context, _ remediation.ConnectionInfo, r string) (SSMAPI, error) {
		region = r
		return api, nil
	}}
	conn := remediation.ConnectionInfo{AccountID: "111122223333", ExternalID: "x", Config: map[string]string{
		"trigger_role_name": "ct-remediation-trigger", "document_versions": `{"CT-EbsGp2ToGp3":"7"}`}}
	in := remediation.StartInput{ExecutionID: execID, PlanHash: "abc123", Region: "ap-southeast-1", Automation: "CT-EbsGp2ToGp3",
		Parameters: map[string]string{"VolumeId": "vol-0abc", "TargetIops": "3000"}}
	id, err := a.Start(context.Background(), conn, in)
	if err != nil || id != "auto-1" || region != "ap-southeast-1" {
		t.Fatalf("start = %q, %v (region %s)", id, err, region)
	}
	s := api.start
	if awssdk.ToString(s.DocumentName) != "CT-EbsGp2ToGp3" || awssdk.ToString(s.DocumentVersion) != "7" || awssdk.ToString(s.ClientToken) != execID ||
		!slices.Equal(s.Parameters["VolumeId"], []string{"vol-0abc"}) || !slices.Equal(s.Parameters["TargetIops"], []string{"3000"}) ||
		len(s.Tags) != 2 || awssdk.ToString(s.Tags[0].Key) != "ct-execution-"+execID || awssdk.ToString(s.Tags[0].Value) != "abc123" ||
		awssdk.ToString(s.Tags[1].Key) != "ct-remediation" || awssdk.ToString(s.Tags[1].Value) != "execution" {
		t.Fatalf("request = %+v", s)
	}
	// A document without a pinned version is never started, and never with
	// $DEFAULT or $LATEST.
	in.Automation = "CT-Ec2StopInstance"
	if _, err := a.Start(context.Background(), conn, in); !errors.Is(err, remediation.ErrRejected) || api.starts != 1 {
		t.Fatalf("unpinned document: %v (%d starts)", err, api.starts)
	}
	in.Automation = "CT-EbsGp2ToGp3"

	// A refusal by the service means nothing started; anything else is unclear.
	for code, refused := range map[string]bool{"AccessDeniedException": true, "AutomationDefinitionVersionNotFoundException": true,
		"InvalidAutomationExecutionParametersException": true, "AutomationExecutionLimitExceededException": true,
		"ThrottlingException": false, "IdempotentParameterMismatch": false, "InternalServerError": false, "ExpiredTokenException": false} {
		api.startErr = apiErr(code)
		_, err := a.Start(context.Background(), conn, in)
		if err == nil || errors.Is(err, remediation.ErrRejected) != refused {
			t.Errorf("%s: %v, want refused = %v", code, err, refused)
		}
	}
	api.startErr = errors.New("read tcp: connection reset by peer")
	if _, err := a.Start(context.Background(), conn, in); err == nil || errors.Is(err, remediation.ErrRejected) {
		t.Errorf("a broken connection must leave the outcome open: %v", err)
	}
	api.startErr = &smithy.GenericAPIError{Code: "SomethingNew", Fault: smithy.FaultServer}
	if _, err := a.Start(context.Background(), conn, in); errors.Is(err, remediation.ErrRejected) {
		t.Errorf("a server fault must leave the outcome open: %v", err)
	}

	// The lookup finds the automation by the execution's tag key.
	if _, found, err := a.Lookup(context.Background(), conn, in); err != nil || found {
		t.Fatalf("lookup with nothing started: %v, %v", found, err)
	}
	if f := api.describe.Filters; len(f) != 1 || f[0].Key != ssmtypes.AutomationExecutionFilterKeyTagKey || !slices.Equal(f[0].Values, []string{"ct-execution-" + execID}) {
		t.Fatalf("lookup filter = %+v", f)
	}
	api.found = []ssmtypes.AutomationExecutionMetadata{{AutomationExecutionId: awssdk.String("auto-9"), DocumentName: awssdk.String("CT-EbsGp2ToGp3")}}
	if id, found, err := a.Lookup(context.Background(), conn, in); err != nil || !found || id != "auto-9" {
		t.Fatalf("lookup = %q, %v, %v", id, found, err)
	}

	// The trigger role is the customer's, by name; nothing else can be assumed.
	real := Automation{}
	for name, c := range map[string]remediation.ConnectionInfo{
		"other role":     {AccountID: "111122223333", ExternalID: "x", Config: map[string]string{"trigger_role_name": "OrganizationAccountAccessRole"}},
		"no ExternalId":  {AccountID: "111122223333", Config: map[string]string{"trigger_role_name": "ct-remediation-trigger"}},
		"not an account": {AccountID: "1111", ExternalID: "x", Config: map[string]string{"trigger_role_name": "ct-remediation-trigger"}},
	} {
		if _, err := real.client(context.Background(), c, "ap-southeast-1"); !errors.Is(err, remediation.ErrRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAutomationStatusAndStop(t *testing.T) {
	api := &fakeSSM{}
	a := Automation{Client: func(context.Context, remediation.ConnectionInfo, string) (SSMAPI, error) { return api, nil }}
	run := remediation.Run{Region: "ap-southeast-1", ExternalID: "auto-1"}
	for status, want := range map[ssmtypes.AutomationExecutionStatus]string{
		ssmtypes.AutomationExecutionStatusPending: playbook.RunRunning, ssmtypes.AutomationExecutionStatusInprogress: playbook.RunRunning,
		ssmtypes.AutomationExecutionStatusCancelling: playbook.RunRunning, ssmtypes.AutomationExecutionStatusWaiting: playbook.RunWaiting,
		ssmtypes.AutomationExecutionStatusSuccess: playbook.RunSucceeded, ssmtypes.AutomationExecutionStatusFailed: playbook.RunFailed,
		ssmtypes.AutomationExecutionStatusTimedout: playbook.RunTimedOut, ssmtypes.AutomationExecutionStatusCancelled: playbook.RunCancelled,
		ssmtypes.AutomationExecutionStatus("AddedLater"): playbook.RunRunning,
	} {
		api.status = status
		st, err := a.Status(context.Background(), remediation.ConnectionInfo{}, run)
		if err != nil || st.State != want || st.Outputs["ModifyVolume.State"] != "optimizing" {
			t.Errorf("%s: %+v, %v, want %s", status, st, err, want)
		}
	}
	api.statusErr = apiErr("AutomationExecutionNotFoundException")
	if _, err := a.Status(context.Background(), remediation.ConnectionInfo{}, run); !errors.Is(err, remediation.ErrLost) {
		t.Errorf("unknown automation: %v", err)
	}
	if err := a.Stop(context.Background(), remediation.ConnectionInfo{}, run); err != nil || api.stop.Type != ssmtypes.StopTypeCancel ||
		awssdk.ToString(api.stop.AutomationExecutionId) != "auto-1" {
		t.Errorf("stop = %+v, %v", api.stop, err)
	}
	if (Automation{}).Mechanism() != playbook.MechanismAWSSSM {
		t.Error("mechanism")
	}
}
