# Managed remediation: template phía khách

Thư mục này chỉ cần khi khách chọn chế độ **Managed** của Optimization Playbooks ([ADR-0017](../../../docs/adr/0017-optimization-playbooks.md)). Nó là phần duy nhất trong `deploy/customer` cho phép cell kích hoạt một thay đổi. Mọi thứ ở đây do khách sở hữu, khách rà soát và khách gỡ được bất cứ lúc nào.

> **Chưa kiểm trên cloud thật.** Template đã qua test cấu trúc (`internal/archtest/templates_test.go`) và test Terraform bằng provider giả lập. Chưa có lần triển khai nào vào AWS, Azure hay Google Cloud thật. Triển khai lần đầu vào account thử và làm theo `docs/runbooks/optimization-playbooks.md` mục 9. Trong máy phát triển không có `cfn-lint`, Bicep hay `az`; hãy chạy `cfn-lint` và `az bicep build` trước khi dùng.

## Mô hình uỷ quyền

```text
cell (AWS)                         account của khách
---------------------------        ------------------------------------------------
role remediation của tenant  --->  trigger role / danh tính kích hoạt
(không phải role đọc)              chỉ bắt đầu, đọc, dừng automation đã ghim
                                          |
                                          v
                                   automation của khách (document, runbook, workflow)
                                   chạy bằng role thực thi của khách
                                          |
                                          v
                                   tài nguyên có tag ct:remediation = allowed
```

- Cell không bao giờ nhận role thay đổi được tài nguyên. Trigger role không có action nào thay đổi tài nguyên.
- Role thực thi chỉ tin dịch vụ automation của chính account khách.
- Automation tự kiểm trước khi đổi: kill switch của khách, tag chấp thuận, trạng thái tài nguyên. Tài nguyên có tag `ct:protect` không bao giờ bị đổi.
- Không automation nào xoá volume, snapshot, instance hay dữ liệu; không automation nào mua cam kết.

Việc khách cần quyết định trước: ai rà document và ghim phiên bản; tài nguyên nào được gắn tag chấp thuận; có bật bước duyệt trong account (`ApproverArns`) hay không; ai được đổi kill switch.

## AWS: `aws/remediation.cfn.yaml`

Tạo trigger role `ct-remediation-trigger`, role thực thi `ct-remediation-execution`, năm document Systems Manager Automation và parameter kill switch.

| Document | Playbook | Việc làm |
|---|---|---|
| `CT-EbsGp2ToGp3` | `aws.ebs.gp2-to-gp3` | `ModifyVolume` sang gp3 với IOPS và throughput đã duyệt |
| `CT-EbsGp3ToGp2` | rollback của playbook trên | `ModifyVolume` về gp2 |
| `CT-Ec2StopInstance` | `aws.ec2.stop-idle-nonprod` | Dừng instance (không terminate, không force) |
| `CT-Ec2StartInstance` | rollback của playbook trên | Bật lại instance |
| `CT-EbsCreateSnapshot` | `aws.ebs.snapshot-volume` | Tạo một snapshot có tag `ct:created-by`, `ct:execution-id`, `ct:retention-note` |

Triển khai:

1. Lấy `CellRemediationRoleArn` (output `remediation_role_arns` của cell, đúng tenant của mình) và `ExternalId` của connection từ người vận hành. ExternalId này khác ExternalId của nguồn dữ liệu.
2. Tạo stack ở Region chính với `DeployRoles=true`, `Regions=<các Region được phép>`, **để trống mọi tham số `Version*`**. Ở các Region khác trong `Regions`, tạo stack với `DeployRoles=false` (IAM là toàn cục; document và parameter theo Region).

   ```bash
   aws cloudformation deploy --stack-name ct-remediation --template-file aws/remediation.cfn.yaml \
     --capabilities CAPABILITY_NAMED_IAM --parameter-overrides \
     CellRemediationRoleArn=arn:aws:iam::<cell account>:role/<cell>-r-<tenant> ExternalId=<external id> Regions=ap-southeast-1
   ```

3. Rà nội dung từng document trong console Systems Manager. Document mới tạo có phiên bản `1`.
4. Cập nhật stack, đặt `Version<Document>=1` cho từng document muốn cho phép. Document để trống thì cell không bắt đầu được. Báo các số phiên bản này cho quản trị tenant để đặt vào `document_versions` của connection.
5. Cập nhật `../telemetry-read-role.cfn.yaml` ở workload account: `AllowResourceInspection=true` và `CellRemediationRoleArn` như bước 1.
6. Gắn tag `ct:remediation = allowed` lên từng volume và instance được phép; gắn `ct:protect` (giá trị bất kỳ) lên tài nguyên phải được bảo vệ.

Khi sửa một document, CloudFormation tạo phiên bản mới. Phiên bản cũ vẫn là phiên bản cell được chạy cho tới khi khách đổi tham số `Version*` và connection. Engine không bao giờ dùng `$DEFAULT` hay `$LATEST`.

Tham số đáng chú ý:

| Tham số | Ý nghĩa |
|---|---|
| `AutomationState` | Kill switch của khách: `blocked` làm mọi document dừng ở bước đầu. Đổi nhanh nhất bằng `aws ssm put-parameter --name /ct-remediation/automation --value blocked --overwrite` |
| `ApproverArns` | Khi có, ba document thay đổi chờ một người trong danh sách duyệt bằng `aws:approve` (Systems Manager chờ mặc định 7 ngày). Document rollback không chờ |
| `VolumeKmsKeyArns` | Khoá KMS của volume mã hoá. Cần để bật lại instance (`CT-Ec2StartInstance`); thiếu thì instance không khởi động được |

Giới hạn cần biết: gp2 sang gp3 không huỷ được khi đã bắt đầu, và chỉ đổi lại được sau khi lần sửa `completed` (tối đa 4 lần sửa mỗi 24 giờ). Dừng instance làm mất dữ liệu instance store và đổi địa chỉ IPv4 công khai tự động. Snapshot có phí lưu trữ cho tới khi khách tự xoá; `CT-EbsCreateSnapshot` kết thúc khi snapshot đã tồn tại, có thể còn `pending`.

## Azure: `azure/`

- `remediation.bicep` (resource group): Automation Account riêng có managed identity, biến `CT-AutomationState` (kill switch), hai runbook `CT-Vm-Deallocate` và `CT-Vm-Start`, danh tính kích hoạt `ct-remediation-trigger` với federated credential tin subject là role remediation, và vai trò Automation Job Operator trên đúng account đó.
- `vm-power-role.bicep` (subscription): vai trò tuỳ biến chỉ đọc, deallocate và start VM, gán cho managed identity của Automation Account.
- `runbooks/*.ps1`: nội dung hai runbook.

```bash
az deployment group create -g <rg> -f azure/remediation.bicep -p issuer=<issuer> subject=<role remediation ARN> audience=<audience của nguồn>
az deployment sub create -l <region> -f azure/vm-power-role.bicep -p principalId=<runbookPrincipalId>
az automation runbook replace-content -g <rg> --automation-account-name ct-remediation --name CT-Vm-Deallocate --content @azure/runbooks/CT-Vm-Deallocate.ps1
az automation runbook publish -g <rg> --automation-account-name ct-remediation --name CT-Vm-Deallocate
# lặp lại hai lệnh cuối cho CT-Vm-Start
```

Triển khai lại `../azure/cost-read.bicep` với `remediationSubject=<role remediation ARN>` để engine đọc được trạng thái VM ngay trước và sau khi kích hoạt. Connection cần `client_id`, `resource_group`, `automation_account` (output của `remediation.bicep`). Giữ Automation Account này riêng cho tính năng: danh tính kích hoạt bắt đầu được mọi runbook trong account. Tag trên VM: `ct:remediation = allowed`, `ct:protect`.

## Google Cloud: `gcp/`

`remediation.tf` tạo hai workflow `ct-compute-stop` và `ct-compute-start`, trigger account `ct-remediation-trigger` (chỉ subject của role remediation được dùng, vai trò `roles/workflows.invoker`), và account của workflow với vai trò tuỳ biến `compute.instances.get|start|stop` ở các `target_projects`.

```bash
cd gcp && terraform init && terraform apply -var-file=remediation.tfvars
```

Áp dụng lại `../gcp/cost-read.tf` với cùng `remediation_subject` (pool provider chấp nhận thêm role remediation) và `inspection_projects`. Connection cần `service_account`, `location`, và `workflow_project` khi workflow không nằm trong project chứa instance.

- Workflows không có IAM theo từng workflow: trigger account bắt đầu được mọi workflow trong project. Đặt workflow trong project riêng.
- Label không chứa dấu hai chấm: dùng `ct-remediation = allowed` và `ct-protect`, và thêm `{"key": "ct-protect"}` vào `exclusion_tags` của chính sách tenant.
- Kill switch: `automation_state = "blocked"` rồi `terraform apply`, hoặc gỡ `roles/workflows.invoker` của trigger account.

## Gỡ bỏ

Xoá stack hoặc `terraform destroy`. Trigger role mất thì cell không còn đường nào kích hoạt; tài nguyên đã đổi giữ nguyên trạng thái. Snapshot do `CT-EbsCreateSnapshot` tạo không bị xoá theo; tìm chúng bằng tag `ct:created-by = cost-telemetry`.
