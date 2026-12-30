package playbook

import (
	"slices"
	"strconv"
	"strings"
)

// Resource and action types of the recommendations the built-in playbooks
// cover (Cost Optimization Hub, Azure Advisor, Google Cloud Recommender).
const (
	TypeEBSVolume   = "EbsVolume"
	TypeEC2Instance = "Ec2Instance"
	TypeRDSInstance = "RdsDbInstance"
	TypeAzureVM     = "Microsoft.Compute/virtualMachines"
	TypeGCPInstance = "compute.googleapis.com/Instance"

	ActionUpgrade   = "Upgrade"
	ActionStop      = "Stop"
	ActionDelete    = "Delete"
	ActionRightsize = "Rightsize"
)

// hook is the Go part of a built-in playbook. Tenants' playbooks have none.
type hook struct {
	// defaults derives parameter values from the resource and the finding.
	defaults func(in CheckInput) map[string]string
	// calc computes the calc: values and notes from the final parameters
	// (in.Vars).
	calc func(in CheckInput) (map[string]string, []Text)
}

var hooks = map[string]hook{
	"aws.ebs.gp2-to-gp3": {defaults: gp3Defaults, calc: gp3Calc},
	"aws.ec2.rightsize": {defaults: func(in CheckInput) map[string]string {
		return recommended("target_instance_type", in)
	}},
	"aws.rds.rightsize": {
		defaults: func(in CheckInput) map[string]string { return recommended("target_instance_class", in) },
		calc: func(in CheckInput) (map[string]string, []Text) {
			flag := "--no-apply-immediately"
			if in.Vars["apply"] == "immediately" {
				flag = "--apply-immediately"
			}
			return map[string]string{"apply_flag": flag}, nil
		},
	},
}

func recommended(param string, in CheckInput) map[string]string {
	if in.Finding.RecommendedType == "" {
		return nil
	}
	return map[string]string{param: in.Finding.RecommendedType}
}

// gp3Defaults keeps the performance the volume has as gp2, which is what
// EBS itself provisions when a modification names no IOPS or throughput.
func gp3Defaults(in CheckInput) map[string]string {
	v, _ := in.Facts.Attr("volume.size_gib")
	size, err := strconv.ParseInt(v, 10, 64)
	if err != nil || size < 1 {
		return nil
	}
	iops := max(int64(gp3BaselineIOPS), min(int64(16000), 3*size))
	throughput := int64(gp3BaselineThroughput)
	if size > 170 {
		throughput = 250
	}
	return map[string]string{"target_iops": strconv.FormatInt(iops, 10), "target_throughput": strconv.FormatInt(throughput, 10)}
}

func gp3Calc(in CheckInput) (map[string]string, []Text) {
	iops, _ := strconv.ParseInt(in.Vars["target_iops"], 10, 64)
	throughput, _ := strconv.ParseInt(in.Vars["target_throughput"], 10, 64)
	extraIOPS, extraThroughput := max(0, iops-gp3BaselineIOPS), max(0, throughput-gp3BaselineThroughput)
	out := map[string]string{"extra_iops": strconv.FormatInt(extraIOPS, 10), "extra_throughput": strconv.FormatInt(extraThroughput, 10)}
	if extraIOPS == 0 && extraThroughput == 0 {
		return out, nil
	}
	return out, []Text{{
		VI: "Plan cấp hiệu năng cao hơn baseline của gp3 (3.000 IOPS, 125 MiB/s). Phần vượt được tính phí riêng, nên tiết kiệm thực tế thấp hơn ước tính nếu đề xuất giả định mức baseline.",
		EN: "The plan provisions more than the gp3 baseline (3,000 IOPS, 125 MiB/s). The excess is billed separately, so realized savings are lower than the estimate if the recommendation assumed the baseline.",
	}}
}

func i64(v int64) *int64 { return &v }

func t(vi, en string) Text { return Text{VI: vi, EN: en} }

var (
	checkExists      = CheckRef{ID: "resource_exists", Level: LevelBlock}
	checkNotExcluded = CheckRef{ID: "not_excluded", Level: LevelBlock}
	checkIaC         = CheckRef{ID: "iac_managed", Level: LevelWarn}
	checkActive      = CheckRef{ID: "finding_active", Level: LevelWarn, ManagedLevel: LevelBlock}

	idleAttestations = []Attestation{
		{ID: "not_standby", Text: t("Đây không phải máy standby, DR hoặc dự phòng.", "This is not a standby, disaster recovery or spare machine.")},
		{ID: "no_periodic_workload", Text: t("Không có workload định kỳ nằm ngoài khoảng quan sát (ví dụ chạy cuối tháng hoặc cuối quý).",
			"No periodic workload runs outside the lookback period (for example at month end or quarter end).")},
		{ID: "owner_informed", Text: t("Owner của tài nguyên đã được báo.", "The owner of the resource has been informed.")},
	}
	idleChecks = []CheckRef{
		{ID: "environment_nonprod", Level: LevelBlock},
		{ID: "utilization_idle", Level: LevelBlock},
		{ID: "evidence_fresh", Level: LevelWarn, ManagedLevel: LevelBlock},
		{ID: "lookback_days", Level: LevelWarn, Args: map[string]string{"min": "14"}},
	}
)

func relation(kind, level string, vi, en string) CheckRef {
	return CheckRef{ID: "no_relation", Level: level, Args: map[string]string{"kind": kind}, Message: t(vi, en)}
}

func attr(id, level, name, value string, vi, en string) CheckRef {
	key := "value"
	if id == "attr_in" || id == "attr_not_in" {
		key = "values"
	}
	return CheckRef{ID: id, Level: level, Args: map[string]string{"attr": name, key: value}, Message: t(vi, en)}
}

// builtin is the library, in the order of preference: for a kind of
// recommendation that several playbooks cover, the first is the default.
var builtin = []Definition{
	{
		ID: "aws.ebs.gp2-to-gp3", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEBSVolume, ActionType: ActionUpgrade}},
		Title:     t("Đổi volume EBS từ gp2 sang gp3", "Change an EBS volume from gp2 to gp3"),
		Summary: t("Sửa loại volume tại chỗ, không detach và không dừng instance. IOPS và throughput mặc định giữ ngang hiệu năng gp2 của volume.",
			"Modifies the volume type in place, without detaching it or stopping the instance. IOPS and throughput default to the performance the volume has as gp2."),
		Risk: RiskLow, Reversibility: ReverseAutomatic, RollbackImmediate: false, DryRun: DryRunNone, Downtime: DowntimeNone,
		Parameters: []Parameter{
			{Name: "target_iops", Type: paramInt, Required: true, Min: i64(gp3BaselineIOPS), Max: i64(gp3MaxIOPS), Title: t("IOPS của gp3", "gp3 IOPS")},
			{Name: "target_throughput", Type: paramInt, Required: true, Min: i64(gp3BaselineThroughput), Max: i64(gp3MaxThroughput),
				Title: t("Throughput của gp3 (MiB/s)", "gp3 throughput (MiB/s)")},
		},
		Checks: []CheckRef{
			checkExists,
			attr("attr_equals", LevelBlock, "volume.type", "gp2", "Volume không còn là gp2.", "The volume is no longer gp2."),
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "in-use,available"}},
			attr("attr_not_in", LevelBlock, "volume.modification_state", "modifying,optimizing",
				"Volume đang có một lần sửa chưa xong; EBS không nhận lần sửa tiếp theo cho tới khi nó completed.",
				"A modification of the volume is still in progress; EBS accepts the next one only after it is completed."),
			attr("attr_equals", LevelBlock, "volume.multi_attach", "false", "Volume bật Multi-Attach.", "The volume has Multi-Attach enabled."),
			{ID: "gp3_performance", Level: LevelBlock},
			checkNotExcluded, checkIaC, checkActive,
			relation(RelAttachedScalingGroup, LevelWarn,
				"Instance gắn volume thuộc Auto Scaling Group: launch template vẫn tạo gp2. Sửa launch template mới là thay đổi bền.",
				"The instance the volume is attached to belongs to an Auto Scaling group: its launch template still creates gp2. Changing the launch template is the lasting fix."),
			{ID: "attr_older_than", Level: LevelWarn, Args: map[string]string{"attr": "volume.modification_at", "hours": "24"},
				Message: t("Volume đã được sửa trong 24 giờ qua; EBS cho tối đa 4 lần sửa mỗi 24 giờ.",
					"The volume was modified in the last 24 hours; EBS allows at most 4 modifications per 24 hours.")},
		},
		RollbackChecks: []CheckRef{
			attr("attr_not_in", LevelBlock, "volume.modification_state", "modifying,optimizing",
				"Lần sửa sang gp3 chưa completed, nên chưa đổi lại được.", "The modification to gp3 is not completed yet, so it cannot be reverted now."),
		},
		Change: ChangeSpec{Before: []string{"volume.type", "volume.size_gib", "volume.iops", "volume.throughput"},
			After: map[string]string{"volume.type": "gp3", "volume.iops": "{{target_iops}}", "volume.throughput": "{{target_throughput}}"}},
		Steps: []Step{
			{Text: t("Kiểm tra volume không có lần sửa nào đang chạy.", "Check that no modification of the volume is in progress."),
				Command: "aws ec2 describe-volumes-modifications --volume-ids {{resource_name}} --region {{region}}"},
			{Text: t("Sửa volume sang gp3 với IOPS và throughput của plan.", "Modify the volume to gp3 with the IOPS and throughput of the plan."),
				Command: "aws ec2 modify-volume --volume-id {{resource_name}} --volume-type gp3 --iops {{target_iops}} --throughput {{target_throughput}} --region {{region}}"},
			{Text: t("Theo dõi tới khi lần sửa ở trạng thái optimizing hoặc completed. Không huỷ được một lần sửa đang chạy.",
				"Watch until the modification is optimizing or completed. A modification in progress cannot be cancelled."),
				Command: "aws ec2 describe-volumes-modifications --volume-ids {{resource_name}} --region {{region}}"},
			{Text: t("Nếu volume thuộc launch template hoặc IaC, đổi loại volume ở đó để các volume mới cũng là gp3.",
				"If the volume comes from a launch template or infrastructure as code, change the volume type there so that new volumes are gp3 too.")},
		},
		RollbackSteps: []Step{
			{Text: t("Chờ lần sửa sang gp3 completed (vài phút tới hơn 24 giờ với volume lớn).",
				"Wait until the modification to gp3 is completed (minutes, or more than 24 hours for large volumes)."),
				Command: "aws ec2 describe-volumes-modifications --volume-ids {{resource_name}} --region {{region}}"},
			{Text: t("Đổi lại sang gp2. Mỗi volume chỉ sửa được 4 lần trong 24 giờ.", "Change it back to gp2. A volume can be modified only 4 times in 24 hours."),
				Command: "aws ec2 modify-volume --volume-id {{resource_name}} --volume-type gp2 --region {{region}}"},
		},
		VerifySteps: []Step{
			{Text: t("Loại, IOPS và throughput của volume khớp plan.", "The type, IOPS and throughput of the volume match the plan."),
				Command: "aws ec2 describe-volumes --volume-ids {{resource_name}} --region {{region}} --query \"Volumes[0].[VolumeType,Iops,Throughput]\""},
		},
		Verification: Verification{
			Expect: []Expect{{Attrs: []string{"volume.modification_state"}, Values: []string{"optimizing", "completed"}}},
			Cost: &CostFilter{ServiceCode: "AmazonEC2", Usage: []string{"%EBS:VolumeUsage.gp2", "%EBS:VolumeUsage.gp3"},
				Incurred: []string{"%EBS:VolumeP-IOPS.gp3", "%EBS:VolumeP-Throughput.gp3"}},
		},
		Incurred: []Incurred{
			{Component: "gp3_iops_above_baseline", Quantity: "{{calc:extra_iops}}", Unit: "IOPS-month",
				Note: t("IOPS vượt 3.000 được tính phí riêng.", "IOPS above 3,000 are billed separately.")},
			{Component: "gp3_throughput_above_baseline", Quantity: "{{calc:extra_throughput}}", Unit: "MiB/s-month",
				Note: t("Throughput vượt 125 MiB/s được tính phí riêng.", "Throughput above 125 MiB/s is billed separately.")},
		},
		Automation: &Automation{Mechanism: MechanismAWSSSM,
			Apply: AutomationRef{Name: "CT-EbsGp2ToGp3", Parameters: map[string]string{"VolumeId": "{{resource_name}}",
				"TargetIops": "{{target_iops}}", "TargetThroughput": "{{target_throughput}}", "ExecutionId": "{{execution_id}}"}},
			Rollback: &AutomationRef{Name: "CT-EbsGp3ToGp2", Parameters: map[string]string{"VolumeId": "{{resource_name}}", "ExecutionId": "{{execution_id}}"}}},
		IaC: []IaCHint{
			{Tool: "terraform", Resource: "aws_ebs_volume (or root_block_device / ebs_block_device of aws_instance)",
				Properties: map[string]string{"type": "gp3", "iops": "{{target_iops}}", "throughput": "{{target_throughput}}"}},
			{Tool: "cloudformation", Resource: "AWS::EC2::Volume",
				Properties: map[string]string{"VolumeType": "gp3", "Iops": "{{target_iops}}", "Throughput": "{{target_throughput}}"}},
		},
		Notes: []Text{
			t("Khôi phục không tức thời: chỉ đổi lại được sau khi lần sửa completed và trong hạn 4 lần sửa mỗi 24 giờ.",
				"The rollback is not immediate: the volume can be changed back only after the modification is completed and within 4 modifications per 24 hours."),
			t("Volume tới 170 GiB: gp2 đạt tối đa 128 MiB/s, baseline của gp3 là 125 MiB/s.",
				"Volumes up to 170 GiB: gp2 reaches 128 MiB/s at most, and the gp3 baseline is 125 MiB/s."),
			t("EC2 không có dry-run cho thay đổi này: cờ DryRun chỉ kiểm quyền của bên gọi.",
				"EC2 has no dry run of this change: the DryRun flag only checks the caller's permissions."),
		},
	},
	{
		ID: "aws.ec2.stop-idle-nonprod", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEC2Instance, ActionType: ActionStop}},
		Title:     t("Dừng instance EC2 idle ở môi trường không phải production", "Stop an idle EC2 instance outside production"),
		Summary: t("Dừng (không terminate) một instance mà metric xác nhận là idle. Instance ngừng phục vụ cho tới khi được bật lại.",
			"Stops (does not terminate) an instance that metrics confirm is idle. The instance does not serve until it is started again."),
		Risk: RiskMedium, Reversibility: ReverseAutomatic, RollbackImmediate: true, DryRun: DryRunNone, Downtime: DowntimeOutage,
		Attestations: idleAttestations,
		Checks: slices.Concat([]CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "running"}},
			attr("attr_equals", LevelBlock, "instance.root_device_type", "ebs", "Root volume không phải EBS: instance không dừng được.",
				"The root volume is not EBS: the instance cannot be stopped."),
			attr("attr_equals", LevelBlock, "instance.instance_store_volumes", "0", "Instance có instance store volume: dữ liệu bị xoá khi dừng.",
				"The instance has instance store volumes: their data is erased when it stops."),
			relation(RelScalingGroup, LevelBlock, "Instance thuộc Auto Scaling Group, nhóm sẽ thay thế instance bị dừng.",
				"The instance belongs to an Auto Scaling group, which replaces a stopped instance."),
			relation(RelCluster, LevelBlock, "Instance là node của một cluster (EKS, EMR, ECS, Elastic Beanstalk).",
				"The instance is a node of a cluster (EKS, EMR, ECS, Elastic Beanstalk)."),
			relation(RelLoadBalancer, LevelBlock, "Instance là target của load balancer.", "The instance is a load balancer target."),
			attr("attr_equals", LevelBlock, "instance.stop_protection", "false", "Instance bật stop protection.", "The instance has stop protection enabled."),
			attr("attr_not", LevelBlock, "instance.lifecycle", "spot", "Instance là Spot.", "The instance is a Spot Instance."),
		}, idleChecks, []CheckRef{
			checkNotExcluded, checkIaC, checkActive,
			attr("attr_equals", LevelWarn, "instance.public_ip_ephemeral", "false", "Instance có IP public không phải Elastic IP: địa chỉ sẽ đổi khi bật lại.",
				"The instance has a public IP that is not an Elastic IP: the address changes when it starts again."),
		}),
		Change: ChangeSpec{Before: []string{"state", "instance.type"}, After: map[string]string{"state": "stopped"}},
		Steps: []Step{
			{Text: t("Báo owner và xác nhận không có kết nối đang dùng instance.", "Inform the owner and confirm that nothing is using the instance.")},
			{Text: t("Dừng instance.", "Stop the instance."), Command: "aws ec2 stop-instances --instance-ids {{resource_name}} --region {{region}}"},
			{Text: t("Chờ instance ở trạng thái stopped.", "Wait until the instance is stopped."),
				Command: "aws ec2 wait instance-stopped --instance-ids {{resource_name}} --region {{region}}"},
		},
		RollbackSteps: []Step{
			{Text: t("Bật lại instance. IP public (không phải Elastic IP) sẽ đổi; có thể gặp InsufficientInstanceCapacity.",
				"Start the instance again. A public IP that is not an Elastic IP changes; InsufficientInstanceCapacity is possible."),
				Command: "aws ec2 start-instances --instance-ids {{resource_name}} --region {{region}}"},
		},
		VerifySteps: []Step{
			{Text: t("Instance ở trạng thái stopped.", "The instance is stopped."),
				Command: "aws ec2 describe-instances --instance-ids {{resource_name}} --region {{region}} --query \"Reservations[0].Instances[0].State.Name\""},
		},
		Verification: Verification{Cost: &CostFilter{ServiceCode: "AmazonEC2", Usage: []string{"%BoxUsage%"}}},
		Automation: &Automation{Mechanism: MechanismAWSSSM,
			Apply:    AutomationRef{Name: "CT-Ec2StopInstance", Parameters: map[string]string{"InstanceId": "{{resource_name}}", "ExecutionId": "{{execution_id}}"}},
			Rollback: &AutomationRef{Name: "CT-Ec2StartInstance", Parameters: map[string]string{"InstanceId": "{{resource_name}}", "ExecutionId": "{{execution_id}}"}}},
		IaC: []IaCHint{{Tool: "terraform", Resource: "aws_ec2_instance_state", Properties: map[string]string{"state": "stopped"}}},
		Notes: []Text{
			t("CPU thấp trong khoảng quan sát không chứng minh instance là không cần: job định kỳ, máy standby và máy DR đều có CPU thấp. Vì vậy playbook yêu cầu các xác nhận ở trên.",
				"Low CPU in the lookback period does not prove the instance is unneeded: periodic jobs, standby and disaster recovery machines all show low CPU. That is why the playbook asks for the confirmations above."),
			t("Volume EBS và Elastic IP của instance vẫn tính phí khi instance dừng.",
				"The EBS volumes and Elastic IPs of the instance are still billed while it is stopped."),
		},
	},
	{
		ID: "aws.ebs.delete-unattached", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEBSVolume, ActionType: ActionDelete}},
		Title:     t("Xoá volume EBS không gắn", "Delete an unattached EBS volume"),
		Summary: t("Xoá một volume không gắn vào instance nào. Dữ liệu mất vĩnh viễn, trừ khi có snapshot. Chỉ bàn giao thủ công: không có automation.",
			"Deletes a volume that is attached to no instance. Its data is lost for good unless a snapshot exists. Manual hand-off only: there is no automation."),
		Risk: RiskHigh, Reversibility: ReverseIrreversible, RollbackImmediate: false, DryRun: DryRunNone, Downtime: DowntimeNone,
		Attestations: []Attestation{
			{ID: "data_not_needed", Text: t("Dữ liệu trên volume không còn cần, hoặc đã có bản sao ở nơi khác.", "The data on the volume is no longer needed, or a copy exists elsewhere.")},
			{ID: "snapshot_decided", Text: t("Đã quyết định có giữ snapshot trước khi xoá hay không.", "It has been decided whether to keep a snapshot before deleting.")},
		},
		Checks: []CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "available"},
				Message: t("Volume không ở trạng thái available: nó đang gắn vào instance hoặc đang thay đổi.", "The volume is not available: it is attached to an instance or changing.")},
			checkNotExcluded, checkIaC, checkActive,
			attr("attr_not", LevelWarn, "volume.snapshot_count", "0", "Volume không có snapshot nào: xoá là mất dữ liệu vĩnh viễn.",
				"The volume has no snapshot: deleting it loses the data for good."),
		},
		Change: ChangeSpec{Before: []string{"state", "volume.type", "volume.size_gib"}, After: map[string]string{"exists": "false"}},
		Steps: []Step{
			{Text: t("Nếu cần giữ dữ liệu, tạo snapshot và chờ nó completed. Snapshot có phí lưu trữ.",
				"If the data must be kept, create a snapshot and wait until it is completed. A snapshot has a storage cost."),
				Command: "aws ec2 create-snapshot --volume-id {{resource_name}} --region {{region}} --description \"before delete\""},
			{Text: t("Xác nhận volume vẫn ở trạng thái available.", "Confirm that the volume is still available."),
				Command: "aws ec2 describe-volumes --volume-ids {{resource_name}} --region {{region}} --query \"Volumes[0].State\""},
			{Text: t("Xoá volume. Không hoàn tác được.", "Delete the volume. This cannot be undone."),
				Command: "aws ec2 delete-volume --volume-id {{resource_name}} --region {{region}}"},
		},
		RollbackSteps: []Step{
			{Text: t("Không khôi phục được volume đã xoá. Nếu có snapshot, tạo volume mới từ snapshot; volume mới có ID khác.",
				"A deleted volume cannot be restored. If a snapshot exists, create a new volume from it; the new volume has another ID.")},
		},
		VerifySteps: []Step{
			{Text: t("Volume không còn tồn tại.", "The volume no longer exists."),
				Command: "aws ec2 describe-volumes --volume-ids {{resource_name}} --region {{region}}"},
		},
		Verification: Verification{Cost: &CostFilter{ServiceCode: "AmazonEC2", Usage: []string{"%EBS:VolumeUsage%"}, Incurred: []string{"%EBS:SnapshotUsage%"}}},
		Notes: []Text{
			t("Volume không gắn vốn đã detach: việc tiết kiệm là xoá volume. Giữ cả snapshot lẫn volume làm tăng chi phí.",
				"An unattached volume is already detached: the saving is deleting it. Keeping both a snapshot and the volume raises cost."),
			t("Playbook này không có và sẽ không có automation: sản phẩm không xoá dữ liệu của khách.",
				"This playbook has no automation and will not get one: the product does not delete customer data."),
		},
	},
	{
		ID: "aws.ebs.snapshot-volume", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEBSVolume, ActionType: ActionDelete}},
		Title:     t("Tạo snapshot của volume EBS", "Create a snapshot of an EBS volume"),
		Summary: t("Bước chuẩn bị trước khi khách tự xoá volume. Tự nó không tiết kiệm: chi phí tăng thêm phần lưu snapshot cho tới khi volume bị xoá.",
			"A preparation step before the customer deletes the volume. It saves nothing by itself: cost rises by the snapshot storage until the volume is deleted."),
		Risk: RiskLow, Reversibility: ReverseCompensating, RollbackImmediate: false, DryRun: DryRunNone, Downtime: DowntimeNone, NoSavings: true,
		Parameters: []Parameter{
			{Name: "purpose", Type: paramString, Required: true, Source: sourceInput, Pattern: `^[A-Za-z0-9 _.,:/()#-]{10,200}$`,
				Title: t("Mục đích của snapshot (10 tới 200 ký tự, không dấu)", "Purpose of the snapshot (10 to 200 characters, ASCII)")},
			{Name: "retention_note", Type: paramString, Source: sourceInput, Pattern: `^[A-Za-z0-9 _.,:/()#-]{0,200}$`, Default: "not set",
				Title: t("Ghi chú thời hạn giữ", "Retention note")},
		},
		Checks: []CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "in-use,available"}},
			checkNotExcluded,
		},
		Change: ChangeSpec{Before: []string{}, After: map[string]string{}},
		Steps: []Step{
			{Text: t("Tạo snapshot, ghi mục đích vào mô tả.", "Create the snapshot with the purpose in its description."),
				Command: "aws ec2 create-snapshot --volume-id {{resource_name}} --region {{region}} --description {{purpose}}"},
			{Text: t("Chờ snapshot completed.", "Wait until the snapshot is completed."),
				Command: "aws ec2 describe-snapshots --filters Name=volume-id,Values={{resource_name}} --owner-ids self --region {{region}}"},
		},
		RollbackSteps: []Step{
			{Text: t("Không có gì để khôi phục trên volume. Hành động bù là xoá snapshot đã tạo; việc đó do khách tự làm, sản phẩm không xoá snapshot.",
				"Nothing on the volume needs restoring. The compensating action is deleting the snapshot; the customer does that, the product never deletes a snapshot.")},
		},
		VerifySteps: []Step{
			{Text: t("Volume có snapshot tạo sau lúc bắt đầu.", "The volume has a snapshot created after the start."),
				Command: "aws ec2 describe-snapshots --filters Name=volume-id,Values={{resource_name}} --owner-ids self --region {{region}} --query \"Snapshots[].[SnapshotId,StartTime,State]\""},
		},
		Verification: Verification{NewerThanStart: []string{"volume.latest_snapshot_at"}},
		Incurred: []Incurred{{Component: "snapshot_storage", Quantity: "{{fact:volume.size_gib}}", Unit: "GiB-month (upper bound)",
			Note: t("Snapshot tính theo block đã dùng, tối đa bằng dung lượng volume.", "A snapshot is billed for the blocks in use, at most the size of the volume.")}},
		Automation: &Automation{Mechanism: MechanismAWSSSM, Apply: AutomationRef{Name: "CT-EbsCreateSnapshot",
			Parameters: map[string]string{"VolumeId": "{{resource_name}}", "Purpose": "{{purpose}}", "RetentionNote": "{{retention_note}}", "ExecutionId": "{{execution_id}}"}}},
		Notes: []Text{
			t("\"Snapshot rồi detach\" không phải cách tiết kiệm cho volume không gắn: volume đó vốn đã detach. Tiết kiệm chỉ có khi volume bị xoá.",
				"\"Snapshot, then detach\" saves nothing for an unattached volume: it is already detached. Savings come only when the volume is deleted."),
		},
	},
	{
		ID: "aws.ec2.rightsize", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeEC2Instance, ActionType: ActionRightsize}},
		Title:     t("Đổi loại instance EC2", "Change the type of an EC2 instance"),
		Summary: t("Dừng instance, đổi loại, bật lại. Cần cửa sổ thay đổi. Chỉ bàn giao thủ công.",
			"Stops the instance, changes its type and starts it again. Needs a change window. Manual hand-off only."),
		Risk: RiskMedium, Reversibility: ReverseManual, RollbackImmediate: false, DryRun: DryRunNone, Downtime: DowntimeRestart,
		Parameters: []Parameter{{Name: "target_instance_type", Type: paramString, Required: true, Pattern: `^[a-z0-9-]{1,20}\.[a-z0-9-]{1,20}$`,
			Title: t("Loại instance đích", "Target instance type")}},
		Checks: []CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "running,stopped"}},
			relation(RelScalingGroup, LevelBlock, "Instance thuộc Auto Scaling Group: phải đổi loại trong launch template.",
				"The instance belongs to an Auto Scaling group: change the type in its launch template."),
			{ID: "attr_in_attr", Level: LevelBlock, Args: map[string]string{"attr": "instance.architecture", "list_attr": "instance.target_architectures"},
				Message: t("Loại đích không hỗ trợ kiến trúc CPU của instance.", "The target type does not support the CPU architecture of the instance.")},
			{ID: "attr_in_attr", Level: LevelBlock, Args: map[string]string{"attr": "instance.virtualization", "list_attr": "instance.target_virtualization"},
				Message: t("Loại đích không hỗ trợ kiểu ảo hoá của instance.", "The target type does not support the virtualization type of the instance.")},
			attr("attr_equals", LevelBlock, "instance.root_device_type", "ebs", "Root volume không phải EBS: instance không dừng được.",
				"The root volume is not EBS: the instance cannot be stopped."),
			attr("attr_equals", LevelBlock, "instance.instance_store_volumes", "0", "Instance có instance store volume: dữ liệu bị xoá khi dừng.",
				"The instance has instance store volumes: their data is erased when it stops."),
			attr("attr_not", LevelBlock, "instance.lifecycle", "spot", "Instance là Spot.", "The instance is a Spot Instance."),
			checkNotExcluded, checkIaC, checkActive,
			relation(RelCluster, LevelWarn, "Instance là node của một cluster: đổi qua cấu hình node group.", "The instance is a node of a cluster: change it through the node group."),
			relation(RelLoadBalancer, LevelWarn, "Instance là target của load balancer: gỡ khỏi target group trước khi dừng.",
				"The instance is a load balancer target: deregister it before stopping."),
			attr("attr_equals", LevelWarn, "instance.stop_protection", "false", "Instance bật stop protection: phải tắt trước khi dừng.",
				"The instance has stop protection enabled: disable it before stopping."),
			attr("attr_equals", LevelWarn, "instance.public_ip_ephemeral", "false", "IP public không phải Elastic IP sẽ đổi khi bật lại.",
				"A public IP that is not an Elastic IP changes when the instance starts again."),
		},
		Change: ChangeSpec{Before: []string{"instance.type", "state"}, After: map[string]string{"instance.type": "{{target_instance_type}}"}},
		Steps: []Step{
			{Text: t("Thực hiện trong cửa sổ thay đổi đã được duyệt của khách.", "Do this in the customer's approved change window.")},
			{Text: t("Dừng instance và chờ stopped.", "Stop the instance and wait until it is stopped."),
				Command: "aws ec2 stop-instances --instance-ids {{resource_name}} --region {{region}}"},
			{Text: t("Đổi loại instance.", "Change the instance type."),
				Command: "aws ec2 modify-instance-attribute --instance-id {{resource_name}} --instance-type Value={{target_instance_type}} --region {{region}}"},
			{Text: t("Bật instance và kiểm tra ứng dụng.", "Start the instance and check the application."),
				Command: "aws ec2 start-instances --instance-ids {{resource_name}} --region {{region}}"},
		},
		RollbackSteps: []Step{
			{Text: t("Dừng instance, đổi lại loại cũ {{fact:instance.type}}, bật lại. Đây là thêm một lần gián đoạn.",
				"Stop the instance, change it back to {{fact:instance.type}} and start it. This is one more interruption."),
				Command: "aws ec2 modify-instance-attribute --instance-id {{resource_name}} --instance-type Value={{fact:instance.type}} --region {{region}}"},
		},
		VerifySteps: []Step{
			{Text: t("Loại instance bằng loại đích và instance đang chạy.", "The instance type is the target type and the instance is running."),
				Command: "aws ec2 describe-instances --instance-ids {{resource_name}} --region {{region}} --query \"Reservations[0].Instances[0].[InstanceType,State.Name]\""},
		},
		Verification: Verification{Expect: []Expect{{Attrs: []string{"state"}, Values: []string{"{{fact:state}}"}}},
			Cost: &CostFilter{ServiceCode: "AmazonEC2", Usage: []string{"%BoxUsage%"}}},
		IaC: []IaCHint{
			{Tool: "terraform", Resource: "aws_instance", Properties: map[string]string{"instance_type": "{{target_instance_type}}"}},
			{Tool: "cloudformation", Resource: "AWS::EC2::Instance", Properties: map[string]string{"InstanceType": "{{target_instance_type}}"}},
		},
	},
	{
		ID: "aws.rds.rightsize", Version: 1, Provider: "aws",
		AppliesTo: []Applies{{ResourceType: TypeRDSInstance, ActionType: ActionRightsize}},
		Title:     t("Đổi instance class của RDS", "Change the instance class of an RDS database"),
		Summary: t("Đổi instance class. Multi-AZ: một lần failover. Single-AZ: database ngừng vài phút. Chỉ bàn giao thủ công.",
			"Changes the instance class. Multi-AZ: one failover. Single-AZ: the database is unavailable for minutes. Manual hand-off only."),
		Risk: RiskMedium, Reversibility: ReverseManual, RollbackImmediate: false, DryRun: DryRunNone, Downtime: DowntimeOutage,
		Parameters: []Parameter{
			{Name: "target_instance_class", Type: paramString, Required: true, Pattern: `^db\.[a-z0-9-]{1,20}\.[a-z0-9-]{1,20}$`,
				Title: t("Instance class đích", "Target instance class")},
			{Name: "apply", Type: paramEnum, Required: true, Source: sourceInput, Allowed: []string{"maintenance_window", "immediately"}, Default: "maintenance_window",
				Title: t("Thời điểm áp dụng", "When to apply")},
		},
		Checks: []CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "available"}},
			attr("attr_equals", LevelBlock, "db.pending_changes", "false", "Database đang có thay đổi chờ áp dụng.", "The database has pending modifications."),
			checkNotExcluded, checkIaC, checkActive,
			attr("attr_equals", LevelWarn, "db.multi_az", "true", "Database là Single-AZ: sẽ ngừng phục vụ trong lúc đổi class.",
				"The database is Single-AZ: it is unavailable while the class changes."),
			relation(RelReplica, LevelWarn, "Database có read replica: xem xét đổi class của replica cùng lúc.",
				"The database has read replicas: consider changing their class as well."),
		},
		Change: ChangeSpec{Before: []string{"db.class", "db.multi_az"}, After: map[string]string{"db.class": "{{target_instance_class}}"}},
		Steps: []Step{
			{Text: t("Thực hiện trong cửa sổ thay đổi đã được duyệt của khách.", "Do this in the customer's approved change window.")},
			{Text: t("Đổi instance class.", "Change the instance class."),
				Command: "aws rds modify-db-instance --db-instance-identifier {{resource_name}} --db-instance-class {{target_instance_class}} {{calc:apply_flag}} --region {{region}}"},
			{Text: t("Theo dõi tới khi database available với class mới.", "Watch until the database is available with the new class."),
				Command: "aws rds describe-db-instances --db-instance-identifier {{resource_name}} --region {{region}} --query \"DBInstances[0].[DBInstanceClass,DBInstanceStatus,PendingModifiedValues]\""},
		},
		RollbackSteps: []Step{
			{Text: t("Đổi lại class cũ {{fact:db.class}}. Đây là thêm một lần gián đoạn.", "Change back to {{fact:db.class}}. This is one more interruption."),
				Command: "aws rds modify-db-instance --db-instance-identifier {{resource_name}} --db-instance-class {{fact:db.class}} --apply-immediately --region {{region}}"},
		},
		VerifySteps: []Step{
			{Text: t("Class của database bằng class đích, hoặc đang chờ tới cửa sổ bảo trì.", "The class of the database is the target class, or pending until the maintenance window."),
				Command: "aws rds describe-db-instances --db-instance-identifier {{resource_name}} --region {{region}} --query \"DBInstances[0].[DBInstanceClass,PendingModifiedValues.DBInstanceClass]\""},
		},
		Verification: Verification{Expect: []Expect{{Attrs: []string{"db.class", "db.pending_class"}, Values: []string{"{{target_instance_class}}"}}},
			Cost: &CostFilter{ServiceCode: "AmazonRDS", Usage: []string{"%InstanceUsage%", "%Multi-AZUsage%"}}},
		IaC: []IaCHint{
			{Tool: "terraform", Resource: "aws_db_instance", Properties: map[string]string{"instance_class": "{{target_instance_class}}"}},
			{Tool: "cloudformation", Resource: "AWS::RDS::DBInstance", Properties: map[string]string{"DBInstanceClass": "{{target_instance_class}}"}},
		},
	},
	{
		ID: "azure.vm.deallocate-idle-nonprod", Version: 1, Provider: "azure",
		AppliesTo: []Applies{{ResourceType: TypeAzureVM, ActionType: ActionStop}},
		Title:     t("Deallocate VM Azure idle ở môi trường không phải production", "Deallocate an idle Azure VM outside production"),
		Summary: t("Dừng và giải phóng (deallocate) một VM mà metric xác nhận là idle. Disk vẫn được giữ và tính phí.",
			"Stops and deallocates a VM that metrics confirm is idle. Its disks are kept and billed."),
		Risk: RiskMedium, Reversibility: ReverseAutomatic, RollbackImmediate: true, DryRun: DryRunNone, Downtime: DowntimeOutage,
		Attestations: idleAttestations,
		Checks: slices.Concat([]CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "running"}},
			relation(RelScalingGroup, LevelBlock, "VM thuộc Virtual Machine Scale Set.", "The VM belongs to a Virtual Machine Scale Set."),
			relation(RelCluster, LevelBlock, "VM là node của một cluster.", "The VM is a node of a cluster."),
			attr("attr_equals", LevelBlock, "vm.os_disk_ephemeral", "false", "OS disk là ephemeral: VM không deallocate được.", "The OS disk is ephemeral: the VM cannot be deallocated."),
			attr("attr_not", LevelBlock, "vm.priority", "Spot", "VM là Spot.", "The VM is a Spot VM."),
		}, idleChecks, []CheckRef{
			checkNotExcluded, checkIaC, checkActive,
			attr("attr_equals", LevelWarn, "vm.in_availability_set", "false", "VM thuộc availability set: giảm dự phòng của nhóm.",
				"The VM is in an availability set: the redundancy of the set is reduced."),
		}),
		Change: ChangeSpec{Before: []string{"state", "vm.size"}, After: map[string]string{"state": "deallocated"}},
		Steps: []Step{
			{Text: t("Báo owner và xác nhận không có kết nối đang dùng VM. Dữ liệu trên temp disk mất khi deallocate.",
				"Inform the owner and confirm that nothing is using the VM. Data on the temporary disk is lost on deallocation.")},
			{Text: t("Deallocate VM.", "Deallocate the VM."), Command: "az vm deallocate --ids {{resource_id}}"},
		},
		RollbackSteps: []Step{{Text: t("Bật lại VM. IP public động sẽ đổi.", "Start the VM again. A dynamic public IP changes."),
			Command: "az vm start --ids {{resource_id}}"}},
		VerifySteps: []Step{{Text: t("Trạng thái nguồn của VM là deallocated.", "The power state of the VM is deallocated."),
			Command: "az vm get-instance-view --ids {{resource_id}} --query \"instanceView.statuses[?starts_with(code, 'PowerState/')].code\""}},
		Automation: &Automation{Mechanism: MechanismAzureRunbook,
			Apply:    AutomationRef{Name: "CT-Vm-Deallocate", Parameters: map[string]string{"ResourceId": "{{resource_id}}", "ExecutionId": "{{execution_id}}"}},
			Rollback: &AutomationRef{Name: "CT-Vm-Start", Parameters: map[string]string{"ResourceId": "{{resource_id}}", "ExecutionId": "{{execution_id}}"}}},
		Notes: []Text{
			t("CPU thấp trong khoảng quan sát không chứng minh VM là không cần; vì vậy playbook yêu cầu các xác nhận ở trên.",
				"Low CPU in the lookback period does not prove the VM is unneeded; that is why the playbook asks for the confirmations above."),
		},
	},
	{
		ID: "gcp.compute.stop-idle-nonprod", Version: 1, Provider: "gcp",
		AppliesTo: []Applies{{ResourceType: TypeGCPInstance, ActionType: ActionStop}},
		Title:     t("Dừng instance Compute Engine idle ở môi trường không phải production", "Stop an idle Compute Engine instance outside production"),
		Summary: t("Dừng một instance mà metric xác nhận là idle. Disk và địa chỉ IP tĩnh vẫn tính phí.",
			"Stops an instance that metrics confirm is idle. Its disks and static IP addresses are still billed."),
		Risk: RiskMedium, Reversibility: ReverseAutomatic, RollbackImmediate: true, DryRun: DryRunNone, Downtime: DowntimeOutage,
		Attestations: idleAttestations,
		Checks: slices.Concat([]CheckRef{
			checkExists,
			{ID: "state_in", Level: LevelBlock, Args: map[string]string{"values": "RUNNING"}},
			relation(RelScalingGroup, LevelBlock, "Instance thuộc managed instance group.", "The instance belongs to a managed instance group."),
			relation(RelCluster, LevelBlock, "Instance là node của GKE.", "The instance is a GKE node."),
			attr("attr_equals", LevelBlock, "instance.local_ssd_count", "0", "Instance có local SSD: dữ liệu mất khi dừng.", "The instance has local SSDs: their data is lost when it stops."),
		}, idleChecks, []CheckRef{
			checkNotExcluded, checkIaC, checkActive,
			attr("attr_equals", LevelWarn, "instance.provisioning_model", "STANDARD", "Instance là Spot hoặc preemptible.", "The instance is Spot or preemptible."),
		}),
		Change: ChangeSpec{Before: []string{"state", "instance.machine_type"}, After: map[string]string{"state": "TERMINATED"}},
		Steps: []Step{
			{Text: t("Báo owner và xác nhận không có kết nối đang dùng instance.", "Inform the owner and confirm that nothing is using the instance.")},
			{Text: t("Dừng instance.", "Stop the instance."),
				Command: "gcloud compute instances stop {{resource_name}} --project {{account_id}} --zone {{fact:instance.zone}}"},
		},
		RollbackSteps: []Step{{Text: t("Bật lại instance. IP ngoài tạm thời sẽ đổi.", "Start the instance again. An ephemeral external IP changes."),
			Command: "gcloud compute instances start {{resource_name}} --project {{account_id}} --zone {{fact:instance.zone}}"}},
		VerifySteps: []Step{{Text: t("Trạng thái của instance là TERMINATED.", "The status of the instance is TERMINATED."),
			Command: "gcloud compute instances describe {{resource_name}} --project {{account_id}} --zone {{fact:instance.zone}} --format=\"value(status)\""}},
		Automation: &Automation{Mechanism: MechanismGCPWorkflow,
			Apply: AutomationRef{Name: "ct-compute-stop", Parameters: map[string]string{"project": "{{account_id}}", "zone": "{{fact:instance.zone}}",
				"instance": "{{resource_name}}", "execution_id": "{{execution_id}}"}},
			Rollback: &AutomationRef{Name: "ct-compute-start", Parameters: map[string]string{"project": "{{account_id}}", "zone": "{{fact:instance.zone}}",
				"instance": "{{resource_name}}", "execution_id": "{{execution_id}}"}}},
		IaC: []IaCHint{{Tool: "terraform", Resource: "google_compute_instance", Properties: map[string]string{"desired_status": "TERMINATED"}}},
		Notes: []Text{
			t("CPU thấp trong khoảng quan sát không chứng minh instance là không cần; vì vậy playbook yêu cầu các xác nhận ở trên.",
				"Low CPU in the lookback period does not prove the instance is unneeded; that is why the playbook asks for the confirmations above."),
		},
	},
}

// Builtin returns the built-in playbooks, in order of preference.
func Builtin() []Definition { return slices.Clone(builtin) }

// BuiltinByID returns the built-in playbook with the ID.
func BuiltinByID(id string) (Definition, bool) {
	for _, d := range builtin {
		if d.ID == id {
			return d, true
		}
	}
	return Definition{}, false
}

// Applicable returns the playbooks of defs that cover a recommendation, in
// their order: the first is the default.
func Applicable(defs []Definition, provider, resourceType, actionType string) []Definition {
	var out []Definition
	for _, d := range defs {
		if d.AppliesToFinding(provider, resourceType, actionType) {
			out = append(out, d)
		}
	}
	return out
}

// IsBuiltinID reports whether id has the form of a built-in playbook ID.
func IsBuiltinID(id string) bool { return !strings.HasPrefix(id, "custom.") }
