# Danh mục playbook

Thiết kế: [design.md](design.md). Thư viện tích hợp sẵn nằm ở `internal/playbook/library.go`; mỗi mục dưới đây là một định nghĩa có phiên bản và mã băm.

## 1. Đánh giá rủi ro trước khi chọn danh mục

Mức rủi ro của một hành động không lấy từ cờ của provider (`rollbackPossible`, `restartNeeded`) mà được đánh giá lại theo bốn câu hỏi:

1. Thay đổi có làm gián đoạn dịch vụ không?
2. Có mất dữ liệu không?
3. Khôi phục có về đúng trạng thái cũ không, và mất bao lâu?
4. Hệ thống tự kiểm được bao nhiêu phần điều kiện an toàn, bao nhiêu phần phải do người xác nhận?

| Hành động | Gián đoạn | Mất dữ liệu | Khôi phục | Kết luận |
|---|---|---|---|---|
| Đổi EBS `gp2` sang `gp3` | Không | Không | Đổi lại được, nhưng chỉ sau khi lần sửa trước `completed` (vài phút tới hơn 24 giờ) và trong hạn 4 lần mỗi 24 giờ; không huỷ được giữa chừng | Managed, rủi ro thấp. Rollback **không tức thời**. Phải kiểm IOPS và throughput |
| Dừng EC2 idle, môi trường không phải production | Có, với chính instance đó | Có nếu dùng instance store | Bật lại được ngay; IP public đổi; có thể thiếu capacity | Managed, rủi ro trung bình. Chỉ khi có tag môi trường, không thuộc ASG, cluster, load balancer, và có xác nhận của người đề xuất |
| Tạo snapshot EBS | Không | Không | Không cần; snapshot là tài nguyên mới, có phí | Managed, rủi ro thấp. Chỉ khi có mục đích ghi rõ. Tự nó **không tiết kiệm**, còn làm tăng chi phí |
| Xoá volume không gắn | Không | **Có, vĩnh viễn** | Không, trừ khi có snapshot | Chỉ assisted. Không bao giờ automation |
| Rightsizing EC2 | Có (dừng, đổi loại, bật) | Có nếu dùng instance store | Đổi lại loại cũ, thêm một lần dừng | Chỉ assisted, cần cửa sổ thay đổi |
| Rightsizing RDS | Có (failover hoặc ngừng vài phút) | Không | Đổi lại class cũ, thêm một lần gián đoạn | Chỉ assisted, cần cửa sổ thay đổi |
| Mua Savings Plans, Reserved Instances | Không | Không | **Không huỷ được** | Không có playbook |
| Xoá snapshot, dữ liệu | Không | **Có** | Không | Không có playbook |
| Migrate sang Graviton | Có | Không | Phức tạp (build lại) | Không có playbook; cần dự án riêng |

Các điểm đã xem xét lại so với đề xuất ban đầu:

- **Instance có CPU thấp không mặc định là an toàn để dừng.** Mười bốn ngày metric không thấy job chạy cuối tháng, máy standby hay máy DR. Playbook yêu cầu người đề xuất xác nhận ba điều, và owner đã chấp nhận finding từ trước.
- **`gp2` sang `gp3` không phải rollback tức thời.** Playbook ghi `rollback_immediate = false` và automation rollback kiểm lần sửa trước đã `completed`.
- **"Snapshot rồi detach volume không gắn" là sai:** volume không gắn vốn đã detach. Việc tiết kiệm là **xoá** volume, và đó là hành động không đảo ngược nên chỉ assisted. Snapshot là một bước chuẩn bị tuỳ chọn, có playbook riêng, và plan ghi rõ nó làm tăng chi phí cho tới khi volume bị xoá.

## 2. AWS

### 2.1 `aws.ebs.gp2-to-gp3` (managed)

| | |
|---|---|
| Áp dụng | `EbsVolume`, hành động `Upgrade` |
| Rủi ro | Thấp |
| Gián đoạn | Không |
| Khôi phục | `automatic`, không tức thời: `CT-EbsGp3ToGp2` chỉ chạy khi lần sửa trước `completed` |
| Dry-run | Không có. `DryRun` của EC2 chỉ kiểm quyền của bên gọi, không mô phỏng thay đổi |
| Tham số | `target_iops`, `target_throughput` (MiB/s) |

**Tham số mặc định giữ nguyên hiệu năng `gp2`**, đúng như EBS tự làm khi không chỉ định:

- `target_iops` = lớn hơn giữa 3.000 và baseline `gp2` (3 IOPS mỗi GiB, tối đa 16.000).
- `target_throughput` = 125 MiB/s với volume tới 170 GiB, 250 MiB/s với volume lớn hơn.

Người đề xuất sửa được trong giới hạn của `gp3`: IOPS từ 3.000 tới 80.000 và không quá 500 mỗi GiB; throughput từ 125 tới 2.000 MiB/s và không quá 0,25 MiB/s mỗi IOPS.

| Điều kiện | Mức |
|---|---|
| Volume tồn tại, loại `gp2` | Chặn |
| Trạng thái `in-use` hoặc `available` | Chặn |
| Không có lần sửa đang `modifying` hoặc `optimizing` | Chặn |
| Multi-Attach tắt | Chặn |
| Không có tag loại trừ | Chặn |
| Do IaC quản lý (tag `aws:cloudformation:stack-id`, hoặc tag khách khai báo) | Theo chính sách: chặn hoặc cảnh báo |
| Instance gắn volume thuộc Auto Scaling Group | Cảnh báo: launch template vẫn tạo `gp2`; sửa launch template mới là thay đổi bền |
| Lần sửa gần nhất trong 24 giờ qua | Cảnh báo: hạn 4 lần mỗi 24 giờ |
| Volume ≤ 170 GiB | Ghi chú: `gp2` đạt tối đa 128 MiB/s, `gp3` baseline là 125 MiB/s |

| | |
|---|---|
| Quyền đọc | `ec2:DescribeVolumes`, `ec2:DescribeVolumesModifications`, `ec2:DescribeInstances`, `autoscaling:DescribeAutoScalingInstances` |
| Quyền của role thực thi | `ec2:ModifyVolume` (có điều kiện tag), các `Describe*` trên |
| Chi phí phát sinh | IOPS vượt 3.000 và throughput vượt 125 MiB/s tính phí riêng. Giữ ngang `gp2` cho volume lớn làm tiết kiệm thấp hơn ước tính của Compute Optimizer |
| Xác minh ngay | `volume.type = gp3`, IOPS và throughput bằng tham số, lần sửa ở `optimizing` hoặc `completed` |
| Xác minh tiết kiệm | Chi phí `EBS:VolumeUsage.gp2` giảm, `EBS:VolumeUsage.gp3` tăng; phát sinh ở `EBS:VolumeP-IOPS.gp3` và `EBS:VolumeP-Throughput.gp3` |
| Gợi ý IaC | Terraform `type`, `iops`, `throughput`; CloudFormation `VolumeType`, `Iops`, `Throughput` |

### 2.2 `aws.ec2.stop-idle-nonprod` (managed)

| | |
|---|---|
| Áp dụng | `Ec2Instance`, hành động `Stop` |
| Rủi ro | Trung bình |
| Gián đoạn | Instance ngừng phục vụ |
| Khôi phục | `automatic`, tức thời: `CT-Ec2StartInstance`. IP public đổi; có thể gặp `InsufficientInstanceCapacity` |
| Dry-run | Không có |
| Tham số | Không |

| Điều kiện | Mức |
|---|---|
| Instance tồn tại, đang `running` | Chặn |
| Root volume là EBS | Chặn |
| Không có instance store volume | Chặn: dữ liệu bị xoá khi dừng |
| Không thuộc Auto Scaling Group | Chặn: ASG sẽ thay thế instance |
| Không thuộc cluster (tag EKS, EMR, Elastic Beanstalk, Kubernetes) | Chặn |
| Không là target của load balancer | Chặn. "Không xác định" nếu Region có hơn 100 target group |
| Stop protection tắt | Chặn |
| Không phải Spot | Chặn |
| Tag môi trường thuộc danh sách không phải production của chính sách | Chặn |
| Finding được phân loại `idle` và bằng chứng `confirmed` | Chặn |
| Bằng chứng không cũ hơn hạn của chính sách | Chặn ở cổng 2, cảnh báo khi lập plan |
| Khoảng quan sát của bằng chứng ít nhất 14 ngày | Cảnh báo |
| Có IP public không phải Elastic IP | Cảnh báo: địa chỉ sẽ đổi khi bật lại |
| Tag loại trừ, IaC | Như 2.1 |

Người đề xuất phải xác nhận:

1. Không phải máy standby, DR hoặc dự phòng.
2. Không có workload định kỳ nằm ngoài khoảng quan sát (ví dụ chạy cuối tháng hoặc cuối quý).
3. Owner của tài nguyên đã được báo.

| | |
|---|---|
| Quyền đọc | `ec2:DescribeInstances`, `ec2:DescribeInstanceAttribute`, `ec2:DescribeInstanceTypes`, `autoscaling:DescribeAutoScalingInstances`, `elasticloadbalancing:DescribeTargetGroups`, `elasticloadbalancing:DescribeTargetHealth` |
| Quyền của role thực thi | `ec2:StopInstances`, `ec2:StartInstances` (có điều kiện tag) |
| Chi phí phát sinh | Không. Volume EBS và Elastic IP của instance vẫn tính phí khi instance dừng |
| Xác minh ngay | `instance.state = stopped` |
| Xác minh tiết kiệm | Chi phí `BoxUsage` của account và Region giảm |

### 2.3 `aws.ebs.snapshot-volume` (managed)

| | |
|---|---|
| Áp dụng | `EbsVolume`, hành động `Delete` (bước chuẩn bị, không phải mặc định) |
| Rủi ro | Thấp |
| Khôi phục | `compensating`: snapshot tồn tại cho tới khi khách xoá. Sản phẩm không xoá snapshot |
| Tham số | `purpose` (bắt buộc, 10 tới 200 ký tự), `retention_note` |

- Điều kiện chặn: volume tồn tại; trạng thái `in-use` hoặc `available`; không có tag loại trừ.
- Plan ghi rõ: playbook này **không tiết kiệm**. Chi phí tăng thêm phần lưu snapshot (tối đa bằng dung lượng volume, tính theo block đã dùng) cho tới khi volume bị xoá.
- Quyền của role thực thi: `ec2:CreateSnapshot`, `ec2:CreateTags` chỉ trong lúc tạo snapshot.
- Xác minh ngay: volume có snapshot tạo sau lúc bắt đầu.

### 2.4 `aws.ebs.delete-unattached` (chỉ assisted)

| | |
|---|---|
| Áp dụng | `EbsVolume`, hành động `Delete` (mặc định) |
| Rủi ro | Cao |
| Khôi phục | `irreversible`. Có snapshot thì tạo lại được volume mới từ snapshot |

- Điều kiện chặn: volume tồn tại và ở trạng thái `available` (không gắn); không có tag loại trừ.
- Cảnh báo: volume không có snapshot nào.
- Xác nhận bắt buộc: dữ liệu không còn cần; đã quyết định có giữ snapshot hay không.
- Xác minh ngay: volume không còn tồn tại.
- Không có automation, và sẽ không có.

### 2.5 `aws.ec2.rightsize` (chỉ assisted)

| | |
|---|---|
| Áp dụng | `Ec2Instance`, hành động `Rightsize` |
| Rủi ro | Trung bình |
| Gián đoạn | Dừng, đổi loại, bật |
| Khôi phục | `manual`: đổi lại loại cũ, thêm một lần dừng |
| Tham số | `target_instance_type` (mặc định từ đề xuất) |

- Điều kiện chặn: instance tồn tại; không thuộc ASG (phải sửa launch template); loại đích cùng kiến trúc CPU và kiểu ảo hoá; không có instance store; không phải Spot.
- Cảnh báo: thuộc cluster; stop protection bật; IP public sẽ đổi.
- Yêu cầu cửa sổ thay đổi trong bản bàn giao.
- Xác minh ngay: `instance.type` bằng loại đích và instance `running`.

### 2.6 `aws.rds.rightsize` (chỉ assisted)

| | |
|---|---|
| Áp dụng | `RdsDbInstance`, hành động `Rightsize` |
| Rủi ro | Trung bình |
| Gián đoạn | Multi-AZ: một lần failover. Single-AZ: ngừng vài phút |
| Khôi phục | `manual` |
| Tham số | `target_instance_class`, `apply` (`maintenance_window` mặc định, hoặc `immediately`) |

- Điều kiện chặn: instance tồn tại, trạng thái `available`; không có thay đổi đang chờ.
- Cảnh báo: Single-AZ; có read replica (cần đổi cùng).
- Xác minh ngay: `db.class` bằng class đích. Với `maintenance_window`, xác minh trả "chưa áp dụng" cho tới cửa sổ bảo trì.

## 3. Azure (P2)

### 3.1 `azure.vm.deallocate-idle-nonprod` (managed)

| | |
|---|---|
| Áp dụng | `Microsoft.Compute/virtualMachines`, hành động `Stop` |
| Cơ chế | Azure Automation runbook `CT-Vm-Deallocate`; rollback `CT-Vm-Start` |
| Rủi ro | Trung bình |
| Khôi phục | `automatic`, tức thời |

- Điều kiện chặn: VM tồn tại và đang chạy; không thuộc Virtual Machine Scale Set; OS disk không phải ephemeral; tag môi trường không phải production; finding `idle` và `confirmed`; không có tag loại trừ.
- Cảnh báo: thuộc availability set; dữ liệu trên temp disk mất khi deallocate.
- Xác nhận như 2.2.
- Quyền đọc: Reader trên subscription (đã cần cho Advisor và Azure Monitor).
- Quyền của danh tính thực thi: `Microsoft.Compute/virtualMachines/deallocate/action`, `start/action`, `read`.

## 4. Google Cloud (P2)

### 4.1 `gcp.compute.stop-idle-nonprod` (managed)

| | |
|---|---|
| Áp dụng | `compute.googleapis.com/Instance`, hành động `Stop` |
| Cơ chế | Workflow `ct-compute-stop`; rollback `ct-compute-start` |
| Rủi ro | Trung bình |
| Khôi phục | `automatic`, tức thời |

- Điều kiện chặn: instance tồn tại và `RUNNING`; không thuộc managed instance group; không phải node GKE; không có local SSD; label môi trường không phải production; finding `idle` và `confirmed`; không có label loại trừ.
- Cảnh báo: instance Spot hoặc preemptible.
- Quyền đọc: `compute.instances.get` (thêm `roles/compute.viewer` cho danh tính đọc).
- Quyền của service account của workflow: `compute.instances.stop`, `compute.instances.start`, `compute.instances.get`.

## 5. Playbook của khách (P2)

Khách đăng ký playbook `custom.<tên>` bằng cùng cấu trúc khai báo, với các giới hạn:

- chỉ dùng các check tích hợp sẵn theo ID; không có code hay biểu thức;
- placeholder chỉ là tham số đã khai báo và trường của tài nguyên đích;
- automation trỏ tới document, runbook hoặc workflow trong account của chính khách;
- muốn chạy managed, luật của chính sách phải nêu đúng `id@phiên bản`, và phiên bản chính sách đó cần người thứ hai duyệt.

Check dùng được: `resource_exists`, `state_in`, `attr_equals`, `attr_in`, `attr_not_in`, `attr_not`, `attr_in_attr`, `attr_older_than`, `no_relation` (tham số `kind`: nhóm scaling, cluster, load balancer, ...), `not_excluded`, `iac_managed`, `environment_nonprod`, `utilization_idle`, `evidence_fresh`, `lookback_days` (tham số `min`), `finding_active`. Danh sách do API trả về (`custom_checks` của `GET /api/v1/optimization/playbooks`). `gp3_performance` và placeholder `calc:` chỉ có trong thư viện.

Mỗi check có mức `block` hoặc `warn`, và có thể khai `managed_level` nghiêm hơn cho lúc chạy managed. Playbook có rollback khai `rollback_checks` riêng. Trong tham số automation, `{{execution_id}}` do engine điền; mọi automation trong thư viện đều nhận nó.

## 6. Không có playbook

| Loại đề xuất | Lý do |
|---|---|
| `PurchaseSavingsPlans`, `PurchaseReservedInstances`, cam kết của Azure và Google Cloud | Cam kết tài chính không huỷ được; quyết định thuộc Finance |
| `MigrateToGraviton` | Cần build lại và kiểm thử ứng dụng |
| `ScaleIn`, `Ec2AutoScalingGroup`, `EcsService`, `LambdaFunction` | Thay đổi cấu hình của workload; nên làm qua IaC của khách |
| Xoá snapshot, bucket, database | Mất dữ liệu |
| Đổi sang `gp3a` | Mô hình tính phí khác; chưa có đủ dữ liệu để kiểm điều kiện |

Finding thuộc các loại này vẫn đi qua luồng action, phê duyệt và bàn giao CSV hiện có, không có plan.
