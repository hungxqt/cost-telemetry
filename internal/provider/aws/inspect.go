package aws

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancing"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/hungxqt/cost-telemetry/internal/playbook"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// EC2API, AutoScalingAPI, ELBv2API, ELBAPI and RDSAPI are the read-only
// operations the inspector uses. Every one is a Describe call.
type EC2API interface {
	DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, opts ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error)
	DescribeVolumesModifications(ctx context.Context, in *ec2.DescribeVolumesModificationsInput, opts ...func(*ec2.Options)) (*ec2.DescribeVolumesModificationsOutput, error)
	DescribeSnapshots(ctx context.Context, in *ec2.DescribeSnapshotsInput, opts ...func(*ec2.Options)) (*ec2.DescribeSnapshotsOutput, error)
	DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	DescribeInstanceAttribute(ctx context.Context, in *ec2.DescribeInstanceAttributeInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstanceAttributeOutput, error)
	DescribeInstanceTypes(ctx context.Context, in *ec2.DescribeInstanceTypesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstanceTypesOutput, error)
}

// AutoScalingAPI tells whether an instance belongs to an Auto Scaling group.
type AutoScalingAPI interface {
	DescribeAutoScalingInstances(ctx context.Context, in *autoscaling.DescribeAutoScalingInstancesInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error)
}

// ELBv2API lists target groups and their targets.
type ELBv2API interface {
	DescribeTargetGroups(ctx context.Context, in *elbv2.DescribeTargetGroupsInput, opts ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupsOutput, error)
	DescribeTargetHealth(ctx context.Context, in *elbv2.DescribeTargetHealthInput, opts ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error)
}

// ELBAPI lists Classic Load Balancers and their instances.
type ELBAPI interface {
	DescribeLoadBalancers(ctx context.Context, in *elb.DescribeLoadBalancersInput, opts ...func(*elb.Options)) (*elb.DescribeLoadBalancersOutput, error)
}

// RDSAPI describes a database instance.
type RDSAPI interface {
	DescribeDBInstances(ctx context.Context, in *rds.DescribeDBInstancesInput, opts ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error)
}

// InspectClients are the clients of one account and Region.
type InspectClients struct {
	EC2         EC2API
	AutoScaling AutoScalingAPI
	ELBv2       ELBv2API
	ELB         ELBAPI
	RDS         RDSAPI
}

// maxTargetGroups bounds the search for an instance among load balancer
// targets. Past it the relation is reported as not determined, which blocks
// an automation and warns in a plan.
const maxTargetGroups = 100

// Inspector reads the state of EBS volumes, EC2 instances and RDS databases
// for playbook plans (ADR-0017). It uses the telemetry role of the workload
// account, the role that also reads CloudWatch, deployed with
// AllowResourceInspection: Describe permissions only.
type Inspector struct {
	Adapter Adapter
	// Clients is replaced in tests; nil builds clients with the telemetry role.
	Clients func(ctx context.Context, src provider.Source, account, region string) (InspectClients, error)
}

// workload returns a configuration with the telemetry role of one workload
// account. ok is false when the source has no telemetry role.
func (a Adapter) workload(src provider.Source, account, region string) (awssdk.Config, bool, error) {
	row := src.Row
	if !isAWS(row) || row.TelemetryRoleName == nil || *row.TelemetryRoleName == "" || strings.HasPrefix(row.ExportUri, "file://") {
		return awssdk.Config{}, false, nil
	}
	if row.ExternalID == nil {
		return awssdk.Config{}, false, errors.New("aws: source has no ExternalId")
	}
	roleARN := "arn:" + partitionOf(row.RoleArn) + ":iam::" + account + ":role/" + *row.TelemetryRoleName
	cfg := a.Config.Copy()
	cfg.Region = region
	externalID := *row.ExternalID
	creds := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(a.Config), roleARN, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = awssdk.String(externalID)
		o.RoleSessionName = "ct-telemetry-" + src.Tenant.String()
		o.Duration = time.Hour
	})
	cfg.Credentials = awssdk.NewCredentialsCache(creds)
	return cfg, true, nil
}

func partitionOf(roleARN *string) string {
	if roleARN != nil {
		if parts := strings.Split(*roleARN, ":"); len(parts) > 1 && parts[1] != "" {
			return parts[1]
		}
	}
	return "aws"
}

func (i Inspector) clients(ctx context.Context, src provider.Source, account, region string) (InspectClients, error) {
	if i.Clients != nil {
		return i.Clients(ctx, src, account, region)
	}
	cfg, ok, err := i.Adapter.workload(src, account, region)
	if err != nil {
		return InspectClients{}, err
	}
	if !ok {
		return InspectClients{}, provider.Errorf(provider.StatusNotConfigured, "no_telemetry_role",
			"aws: source %s has no telemetry role; deploy telemetry-read-role with AllowResourceInspection and set the role name", src.Row.SourceID)
	}
	return InspectClients{EC2: ec2.NewFromConfig(cfg), AutoScaling: autoscaling.NewFromConfig(cfg), ELBv2: elbv2.NewFromConfig(cfg),
		ELB: elb.NewFromConfig(cfg), RDS: rds.NewFromConfig(cfg)}, nil
}

var (
	accountPattern = func(s string) bool { return len(s) == 12 && strings.Trim(s, "0123456789") == "" }
	notFoundCodes  = map[string]bool{"InvalidVolume.NotFound": true, "InvalidInstanceID.NotFound": true, "DBInstanceNotFound": true,
		"DBInstanceNotFoundFault": true}
)

// apiCode returns the error code of an AWS API error.
func apiCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func denied(err error) bool {
	code := apiCode(err)
	return code == "UnauthorizedOperation" || code == "AuthFailure" || strings.HasPrefix(code, "AccessDenied")
}

// inspectError turns an AWS error into a provider.Error.
func inspectError(err error, what string) error {
	switch code := apiCode(err); {
	case denied(err):
		return provider.Wrap(provider.StatusPermissionDenied, "inspect_forbidden", err, "aws: "+what+": access denied; the telemetry role needs AllowResourceInspection")
	case code != "" && !strings.Contains(code, "Throttl") && !strings.Contains(code, "RequestLimit") && !strings.Contains(code, "Unavailable") &&
		!strings.Contains(code, "InternalError") && !strings.Contains(code, "InternalFailure"):
		return provider.Wrap(provider.StatusFailed, "inspect_error", err, "aws: "+what+": "+code)
	}
	return provider.Wrap(provider.StatusUnavailable, "inspect_unavailable", err, "aws: "+what)
}

func tagsOf(list []ec2types.Tag) map[string]string {
	out := make(map[string]string, len(list))
	for _, t := range list {
		out[awssdk.ToString(t.Key)] = awssdk.ToString(t.Value)
	}
	return out
}

func stamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func num[T int32 | int64](v *T) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(int64(*v), 10)
}

// stack adds the CloudFormation stack that created the resource.
func stack(f *playbook.Facts) {
	if id := f.Tags["aws:cloudformation:stack-id"]; id != "" {
		name := f.Tags["aws:cloudformation:stack-name"]
		if name == "" {
			name = id
		}
		f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelIaCStack, ID: "cloudformation:" + name, Detail: id})
	}
}

// Inspect implements remediation.Inspector.
func (i Inspector) Inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error) {
	if !accountPattern(t.AccountID) || t.Region == "" || t.Region == "global" {
		return playbook.Facts{}, provider.Errorf(provider.StatusFailed, "target", "aws: the resource has no account or Region")
	}
	c, err := i.clients(ctx, src, t.AccountID, t.Region)
	if err != nil {
		return playbook.Facts{}, err
	}
	f := playbook.Facts{Tags: map[string]string{}, Attrs: map[string]string{}, Relations: []playbook.Relation{}, Unknown: []string{},
		ObservedAt: time.Now().UTC()}
	switch t.ResourceType {
	case playbook.TypeEBSVolume:
		err = i.volume(ctx, c, t, &f)
	case playbook.TypeEC2Instance:
		err = i.instance(ctx, c, t, &f)
	case playbook.TypeRDSInstance:
		err = i.database(ctx, c, t, &f)
	default:
		return f, provider.Errorf(provider.StatusUnsupported, "resource_type", "aws: resources of type %s cannot be inspected", t.ResourceType)
	}
	sort.Strings(f.Unknown)
	return f, err
}

// unread marks what a missing permission or an outage kept from being read.
// The plan's checks then report "not determined" instead of passing.
func unread(f *playbook.Facts, what ...string) {
	for _, w := range what {
		if !f.Unread(w) {
			f.Unknown = append(f.Unknown, w)
		}
	}
}

func (i Inspector) volume(ctx context.Context, c InspectClients, t playbook.Target, f *playbook.Facts) error {
	id := t.Name()
	out, err := c.EC2.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{id}})
	if notFoundCodes[apiCode(err)] || (err == nil && len(out.Volumes) == 0) {
		return nil
	}
	if err != nil {
		return inspectError(err, "describe volume")
	}
	v := out.Volumes[0]
	f.Exists, f.State, f.Tags = true, string(v.State), tagsOf(v.Tags)
	f.Attrs["volume.type"] = string(v.VolumeType)
	f.Attrs["volume.size_gib"] = num(v.Size)
	f.Attrs["volume.iops"] = num(v.Iops)
	f.Attrs["volume.throughput"] = num(v.Throughput)
	f.Attrs["volume.multi_attach"] = strconv.FormatBool(awssdk.ToBool(v.MultiAttachEnabled))
	f.Attrs["volume.encrypted"] = strconv.FormatBool(awssdk.ToBool(v.Encrypted))
	stack(f)
	var instances []string
	for _, a := range v.Attachments {
		if inst := awssdk.ToString(a.InstanceId); inst != "" {
			instances = append(instances, inst)
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelAttachedTo, ID: inst, Detail: awssdk.ToString(a.Device)})
		}
	}

	mods, err := c.EC2.DescribeVolumesModifications(ctx, &ec2.DescribeVolumesModificationsInput{VolumeIds: []string{id}})
	switch {
	case err == nil:
		f.Attrs["volume.modification_state"], f.Attrs["volume.modification_at"] = "", ""
		var latest *ec2types.VolumeModification
		for n := range mods.VolumesModifications {
			m := &mods.VolumesModifications[n]
			if latest == nil || (m.StartTime != nil && latest.StartTime != nil && m.StartTime.After(*latest.StartTime)) {
				latest = m
			}
		}
		if latest != nil {
			f.Attrs["volume.modification_state"], f.Attrs["volume.modification_at"] = string(latest.ModificationState), stamp(latest.StartTime)
		}
	case apiCode(err) == "InvalidVolumeModification.NotFound":
		f.Attrs["volume.modification_state"], f.Attrs["volume.modification_at"] = "", ""
	default:
		unread(f, "volume.modification_state", "volume.modification_at")
	}

	snaps, err := c.EC2.DescribeSnapshots(ctx, &ec2.DescribeSnapshotsInput{OwnerIds: []string{"self"}, MaxResults: awssdk.Int32(200),
		Filters: []ec2types.Filter{{Name: awssdk.String("volume-id"), Values: []string{id}}}})
	if err != nil {
		unread(f, "volume.snapshot_count", "volume.latest_snapshot_at")
	} else {
		var latest *time.Time
		for _, s := range snaps.Snapshots {
			if s.StartTime != nil && (latest == nil || s.StartTime.After(*latest)) {
				latest = s.StartTime
			}
		}
		f.Attrs["volume.snapshot_count"], f.Attrs["volume.latest_snapshot_at"] = strconv.Itoa(len(snaps.Snapshots)), stamp(latest)
	}

	if len(instances) > 0 {
		groups, err := c.AutoScaling.DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{InstanceIds: instances})
		if err != nil {
			unread(f, playbook.RelAttachedScalingGroup)
		} else {
			for _, g := range groups.AutoScalingInstances {
				f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelAttachedScalingGroup,
					ID: awssdk.ToString(g.AutoScalingGroupName), Detail: awssdk.ToString(g.InstanceId)})
			}
		}
	}
	return nil
}

// clusterTags mark an instance as a node of something that manages it.
var clusterTags = []string{"eks:cluster-name", "aws:eks:cluster-name", "alpha.eksctl.io/cluster-name", "karpenter.sh/nodepool",
	"aws:elasticmapreduce:job-flow-id", "elasticbeanstalk:environment-id", "aws:ecs:clusterName", "aws:batch:compute-environment",
	"parallelcluster:cluster-name"}

func (i Inspector) instance(ctx context.Context, c InspectClients, t playbook.Target, f *playbook.Facts) error {
	id := t.Name()
	out, err := c.EC2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{id}})
	if notFoundCodes[apiCode(err)] {
		return nil
	}
	if err != nil {
		return inspectError(err, "describe instance")
	}
	var inst *ec2types.Instance
	for r := range out.Reservations {
		for n := range out.Reservations[r].Instances {
			inst = &out.Reservations[r].Instances[n]
		}
	}
	if inst == nil {
		return nil
	}
	f.Exists, f.Tags = true, tagsOf(inst.Tags)
	if inst.State != nil {
		f.State = string(inst.State.Name)
	}
	current := string(inst.InstanceType)
	f.Attrs["instance.type"] = current
	f.Attrs["instance.root_device_type"] = string(inst.RootDeviceType)
	f.Attrs["instance.architecture"] = string(inst.Architecture)
	f.Attrs["instance.virtualization"] = string(inst.VirtualizationType)
	lifecycle := string(inst.InstanceLifecycle)
	if lifecycle == "" {
		lifecycle = "on-demand"
	}
	f.Attrs["instance.lifecycle"] = lifecycle
	// An address owned by "amazon" is assigned at launch and changes when
	// the instance stops; an Elastic IP is owned by the account.
	ephemeral := false
	private := map[string]bool{awssdk.ToString(inst.PrivateIpAddress): true}
	for _, ni := range inst.NetworkInterfaces {
		if ni.Association != nil && awssdk.ToString(ni.Association.IpOwnerId) == "amazon" {
			ephemeral = true
		}
		for _, p := range ni.PrivateIpAddresses {
			private[awssdk.ToString(p.PrivateIpAddress)] = true
		}
	}
	f.Attrs["instance.public_ip_ephemeral"] = strconv.FormatBool(ephemeral)
	stack(f)

	for k, v := range f.Tags {
		for _, marker := range clusterTags {
			if k == marker {
				f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelCluster, ID: k + "=" + v})
			}
		}
		if strings.HasPrefix(k, "kubernetes.io/cluster/") || strings.HasPrefix(k, "k8s.io/cluster-autoscaler/") {
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelCluster, ID: k})
		}
	}

	// The instance store volumes of the type: their data is erased on stop.
	// The types of the instance and of the target are read in one call.
	types := []ec2types.InstanceType{inst.InstanceType}
	target := t.Hints["target_instance_type"]
	if target == "" {
		target = t.Hints["recommended_type"]
	}
	if target != "" && target != current {
		types = append(types, ec2types.InstanceType(target))
	}
	info, err := c.EC2.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{InstanceTypes: types})
	if err != nil && len(types) > 1 && strings.HasPrefix(apiCode(err), "InvalidInstanceType") {
		// The target type does not exist in this Region: no architecture matches.
		f.Attrs["instance.target_architectures"], f.Attrs["instance.target_virtualization"] = "", ""
		info, err = c.EC2.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{InstanceTypes: types[:1]})
	}
	if err != nil {
		unread(f, "instance.instance_store_volumes", "instance.target_architectures", "instance.target_virtualization")
	} else {
		for _, it := range info.InstanceTypes {
			if string(it.InstanceType) == current {
				disks := int32(0)
				if awssdk.ToBool(it.InstanceStorageSupported) && it.InstanceStorageInfo != nil {
					for _, d := range it.InstanceStorageInfo.Disks {
						disks += awssdk.ToInt32(d.Count)
					}
					disks = max(disks, 1)
				}
				f.Attrs["instance.instance_store_volumes"] = strconv.Itoa(int(disks))
			}
			if target != "" && string(it.InstanceType) == target {
				var arch, virt []string
				if it.ProcessorInfo != nil {
					for _, a := range it.ProcessorInfo.SupportedArchitectures {
						arch = append(arch, string(a))
					}
				}
				for _, v := range it.SupportedVirtualizationTypes {
					virt = append(virt, string(v))
				}
				f.Attrs["instance.target_architectures"], f.Attrs["instance.target_virtualization"] = strings.Join(arch, ","), strings.Join(virt, ",")
			}
		}
		if _, ok := f.Attrs["instance.instance_store_volumes"]; !ok {
			unread(f, "instance.instance_store_volumes")
		}
	}

	attr, err := c.EC2.DescribeInstanceAttribute(ctx, &ec2.DescribeInstanceAttributeInput{InstanceId: awssdk.String(id),
		Attribute: ec2types.InstanceAttributeNameDisableApiStop})
	if err != nil || attr.DisableApiStop == nil {
		unread(f, "instance.stop_protection")
	} else {
		f.Attrs["instance.stop_protection"] = strconv.FormatBool(awssdk.ToBool(attr.DisableApiStop.Value))
	}

	groups, err := c.AutoScaling.DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{InstanceIds: []string{id}})
	switch {
	case err == nil:
		for _, g := range groups.AutoScalingInstances {
			f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelScalingGroup, ID: awssdk.ToString(g.AutoScalingGroupName)})
		}
	case f.Tags["aws:autoscaling:groupName"] != "":
		// The group's own tag is enough to know the instance belongs to one.
		f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelScalingGroup, ID: f.Tags["aws:autoscaling:groupName"]})
	default:
		unread(f, playbook.RelScalingGroup)
	}

	i.loadBalancers(ctx, c, id, awssdk.ToString(inst.VpcId), private, f)
	return nil
}

// loadBalancers looks for the instance among the targets of the Region's
// target groups and Classic Load Balancers.
func (i Inspector) loadBalancers(ctx context.Context, c InspectClients, id, vpc string, private map[string]bool, f *playbook.Facts) {
	var groups []elbv2types.TargetGroup
	var marker *string
	for {
		out, err := c.ELBv2.DescribeTargetGroups(ctx, &elbv2.DescribeTargetGroupsInput{Marker: marker, PageSize: awssdk.Int32(400)})
		if err != nil {
			unread(f, playbook.RelLoadBalancer)
			return
		}
		for _, g := range out.TargetGroups {
			// Lambda and ALB targets are not instances; other VPCs cannot hold this one.
			if (g.TargetType == elbv2types.TargetTypeEnumInstance || g.TargetType == elbv2types.TargetTypeEnumIp) &&
				(vpc == "" || awssdk.ToString(g.VpcId) == vpc) {
				groups = append(groups, g)
			}
		}
		if marker = out.NextMarker; marker == nil || *marker == "" {
			break
		}
		if len(groups) > maxTargetGroups {
			break
		}
	}
	if len(groups) > maxTargetGroups {
		unread(f, playbook.RelLoadBalancer)
		groups = groups[:maxTargetGroups]
	}
	for _, g := range groups {
		health, err := c.ELBv2.DescribeTargetHealth(ctx, &elbv2.DescribeTargetHealthInput{TargetGroupArn: g.TargetGroupArn})
		if err != nil {
			unread(f, playbook.RelLoadBalancer)
			continue
		}
		for _, h := range health.TargetHealthDescriptions {
			if h.Target == nil {
				continue
			}
			if target := awssdk.ToString(h.Target.Id); target == id || (g.TargetType == elbv2types.TargetTypeEnumIp && private[target]) {
				f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelLoadBalancer, ID: awssdk.ToString(g.TargetGroupName),
					Detail: awssdk.ToString(g.TargetGroupArn)})
				break
			}
		}
	}
	var next *string
	for range 10 {
		out, err := c.ELB.DescribeLoadBalancers(ctx, &elb.DescribeLoadBalancersInput{Marker: next, PageSize: awssdk.Int32(400)})
		if err != nil {
			unread(f, playbook.RelLoadBalancer)
			return
		}
		for _, lb := range out.LoadBalancerDescriptions {
			for _, in := range lb.Instances {
				if awssdk.ToString(in.InstanceId) == id {
					f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelLoadBalancer, ID: awssdk.ToString(lb.LoadBalancerName), Detail: "classic"})
				}
			}
		}
		if next = out.NextMarker; next == nil || *next == "" {
			return
		}
	}
	unread(f, playbook.RelLoadBalancer) // more Classic Load Balancers than were read
}

func (i Inspector) database(ctx context.Context, c InspectClients, t playbook.Target, f *playbook.Facts) error {
	out, err := c.RDS.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: awssdk.String(t.Name())})
	if notFoundCodes[apiCode(err)] || (err == nil && len(out.DBInstances) == 0) {
		return nil
	}
	if err != nil {
		return inspectError(err, "describe database")
	}
	d := out.DBInstances[0]
	f.Exists, f.State = true, awssdk.ToString(d.DBInstanceStatus)
	for _, tag := range d.TagList {
		f.Tags[awssdk.ToString(tag.Key)] = awssdk.ToString(tag.Value)
	}
	f.Attrs["db.class"] = awssdk.ToString(d.DBInstanceClass)
	f.Attrs["db.multi_az"] = strconv.FormatBool(awssdk.ToBool(d.MultiAZ))
	f.Attrs["db.engine"] = awssdk.ToString(d.Engine)
	pending, class := false, ""
	if p := d.PendingModifiedValues; p != nil {
		class = awssdk.ToString(p.DBInstanceClass)
		pending = p.DBInstanceClass != nil || p.AllocatedStorage != nil || p.EngineVersion != nil || p.MultiAZ != nil || p.StorageType != nil ||
			p.Iops != nil || p.StorageThroughput != nil || p.DBInstanceIdentifier != nil || p.MasterUserPassword != nil || p.Port != nil ||
			p.DBSubnetGroupName != nil || p.CACertificateIdentifier != nil || p.LicenseModel != nil || p.BackupRetentionPeriod != nil
	}
	f.Attrs["db.pending_class"], f.Attrs["db.pending_changes"] = class, strconv.FormatBool(pending)
	for _, r := range d.ReadReplicaDBInstanceIdentifiers {
		f.Relations = append(f.Relations, playbook.Relation{Kind: playbook.RelReplica, ID: r})
	}
	stack(f)
	return nil
}
