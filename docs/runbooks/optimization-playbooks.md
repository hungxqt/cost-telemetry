# Runbook: Optimization Playbooks

Tài liệu cho người vận hành cell và quản trị tenant. Thiết kế: [ADR-0017](../adr/0017-optimization-playbooks.md), [design.md](../optimization-playbooks/design.md). Danh mục playbook: [catalog.md](../optimization-playbooks/catalog.md). Trách nhiệm và điều khoản: [operating-model.md](../optimization-playbooks/operating-model.md).

> **Trạng thái kiểm chứng.** Tính năng đã có unit test, integration test trên PostgreSQL thật, test provider bằng client giả lập và test Terraform bằng provider giả lập. **Chưa có lần chạy nào trên AWS, Azure hay Google Cloud thật.** Trước khi bật `managed` cho một khách, chạy mục 9 trên account thử.

## 1. Ba chế độ

| Chế độ | Sản phẩm làm gì ở account khách | Cần gì |
|---|---|---|
| Read-only (mặc định) | Chỉ đọc chi phí và metric | Không gì thêm |
| Assisted | Đọc thêm trạng thái tài nguyên (`Describe*`) để dựng plan và xác minh. Người của khách tự làm thay đổi theo bản bàn giao | `remediation.mode = "assisted"`; chính sách tenant `assisted`; role đọc có `AllowResourceInspection` |
| Managed | Kích hoạt automation do khách sở hữu, sau khi người thứ hai duyệt đúng plan đó. **Đây là thay đổi hạ tầng gián tiếp, không còn là chỉ đọc** | Cell trên AWS; `remediation.mode = "managed"`; khách triển khai `deploy/customer/remediation`; chính sách tenant `managed` đã được duyệt; connection |

Chế độ hiệu lực của một tenant là mức thấp hơn giữa deployment và chính sách của tenant. Tắt ở deployment là tắt cho mọi tenant.

Vai trò (mặc định, không ai giữ hai việc đối nghịch):

| Quyền | Vai trò | Việc |
|---|---|---|
| `actions:propose` | FinOps analyst | Tạo plan, gửi duyệt |
| `actions:approve` | Approver | Duyệt action cùng plan |
| `actions:implement` | Operations | Ghi kết quả thủ công |
| `actions:execute` | Operations | Yêu cầu, huỷ, giải quyết execution managed |
| `remediation:manage` | Tenant admin | Chính sách, connection, playbook của khách, ánh xạ, tắt kill switch |
| `remediation:approve` | Approver | Duyệt phiên bản chính sách liên quan `managed` |
| `remediation:stop` | Tenant admin, Approver, Operations | Bật kill switch |

## 2. Bật Assisted

1. **Cell.** Trong tfvars của stack: `remediation = { mode = "assisted" }` (cell trên Azure hoặc Google Cloud: `remediation_mode = "assisted"`), rồi apply. API, worker và ingest nhận `CT_REMEDIATION_MODE=assisted`. Không role mới nào được tạo.
2. **Migration.** `migrate up` tới `00015`. Ba migration chỉ thêm bảng và cột; dữ liệu hiện có không đổi.
3. **Khách.** Cập nhật `telemetry-read-role.cfn.yaml` với `AllowResourceInspection=true` ở các workload account. Azure: danh tính đọc cần Reader trên subscription (`subscription-roles.bicep`). Google Cloud: `inspection_projects` trong `cost-read.tf`.
4. **Tenant.** Tenant admin đặt chính sách (màn Tối ưu, mục Khắc phục, hoặc API):

   ```bash
   curl -X PUT https://<host>/api/v1/admin/remediation/policy -H 'X-CT-Request: 1' -H 'Content-Type: application/json' \
     --cookie "$SESSION" -d '{"policy": {"mode": "assisted"}, "reason": "Bật Assisted cho đội vận hành"}'
   ```

   Chuyển giữa `read_only` và `assisted` có hiệu lực ngay và được audit.

Sau đó mỗi action trên màn Tối ưu có bảng Playbook: chọn playbook, nhập tham số, xác nhận các điều kiện, xem kết quả kiểm tra, tải bản bàn giao (Markdown, tiếng Việt hoặc tiếng Anh).

## 3. Bật Managed (AWS)

Làm theo thứ tự. Mỗi bước dừng lại được mà không ảnh hưởng bước trước.

1. **Rà soát với khách** các câu hỏi ở `operating-model.md` mục 4.4 và điều khoản ở mục 5. Ghi lại ai là người duyệt, phạm vi account, Region, môi trường.
2. **Cell.** `remediation = { mode = "managed" }`; với cell pooled hoặc cell dùng `tenant_role`, thêm `tenants = ["<tenant>"]`. Apply. Lấy output `remediation_role_arns` (khoá là tenant, hoặc `*` cho cell một role).
3. **Khách** triển khai `deploy/customer/remediation/aws/remediation.cfn.yaml` theo [README](../../deploy/customer/remediation/README.md): trước hết với mọi tham số `Version*` để trống, rà nội dung document, rồi ghim phiên bản cho từng document muốn cho phép. Cập nhật `telemetry-read-role.cfn.yaml` với `CellRemediationRoleArn`.
4. **Connection.** Tenant admin tạo connection cho từng account. ExternalId chỉ hiện một lần; gửi cho khách qua kênh an toàn:

   ```bash
   curl -X POST https://<host>/api/v1/admin/remediation/connections -H 'X-CT-Request: 1' -H 'Content-Type: application/json' --cookie "$SESSION" -d '{
     "provider": "aws", "account_id": "123456789012", "source_id": "<source-id>", "regions": ["ap-southeast-1"],
     "config": {"trigger_role_name": "ct-remediation-trigger", "document_versions": "{\"CT-EbsGp2ToGp3\":\"1\",\"CT-EbsGp3ToGp2\":\"1\"}"}}'
   ```

   `document_versions` phải trùng các tham số `Version*` khách đã đặt. Engine không bao giờ dùng `$DEFAULT` hay `$LATEST`.
5. **Tag.** Khách gắn `ct:remediation = allowed` lên từng tài nguyên được phép, và `ct:protect` lên tài nguyên không bao giờ được đụng.
6. **Chính sách.** Tenant admin gửi phiên bản `managed` (ví dụ ở `design.md` mục 7). Bắt đầu hẹp: một account, môi trường non-production, `max_risk: "low"`, có `change_windows` và `limits`. Yêu cầu trả `202`: phiên bản chờ người có `remediation:approve`, không phải người tạo, duyệt ở mục Phê duyệt.
7. **Chạy thử** một execution trên tài nguyên thử (mục 9) trước khi mở rộng phạm vi.

Azure và Google Cloud (từ cell trên AWS có federation): triển khai `deploy/customer/remediation/azure` hoặc `gcp`, tạo connection với `client_id`, `resource_group`, `automation_account` (Azure) hoặc `service_account`, `location`, tuỳ chọn `workflow_project` (Google Cloud). Danh tính kích hoạt phải khác danh tính đọc. Với Google Cloud, thêm `{"key": "ct-protect"}` vào `exclusion_tags` vì label không chứa dấu hai chấm.

## 4. Vòng đời một thay đổi

1. Analyst tạo plan cho action (`actions:propose`). Task ingest đọc tài nguyên và chạy các check; plan thành `ready` hoặc `blocked`. Plan bất biến; đổi tham số là tạo plan mới.
2. Analyst gửi duyệt. Approver (không phải người đề xuất) duyệt. Phê duyệt gắn với `plan_hash` và hết hạn sau `approval_ttl_hours` (mặc định 72 giờ). Tạo plan mới trên action đã duyệt đưa action về `proposed`.
3. **Assisted:** Operations làm thay đổi theo bản bàn giao, rồi ghi kết quả. Hệ thống tạo execution loại `manual` và đọc lại tài nguyên để xác minh.
4. **Managed:** Operations bấm "Chạy" (`actions:execute`), nhập mã change nếu chính sách yêu cầu. API kiểm chính sách (cổng 1). Task chạy bằng role remediation đọc lại tài nguyên và kiểm lần nữa (cổng 2), rồi mới bắt đầu automation. Automation của khách tự kiểm kill switch, tag và trạng thái (cổng 3).
5. Thành công: action thành `implemented`, hệ thống xác minh, ticket theo dõi D+1, D+7, D+30.
6. Rollback (playbook có automation rollback): Operations bấm "Rollback". Thành công thì action và ticket thành `rolled_back`.

Trạng thái execution: `pending → prechecking → starting → running → succeeded | failed | timed_out | cancelled | unknown`, và `blocked` khi cổng 2 từ chối. Trạng thái xác minh riêng: `pending`, `passed`, `failed`, `unavailable`.

## 5. Kill switch

Có ba mức, dùng mức gần sự cố nhất:

| Mức | Ai | Cách | Tác dụng |
|---|---|---|---|
| Khách | Người của khách | AWS: đặt parameter `/ct-remediation/automation` = `blocked`. Azure: biến `CT-AutomationState`. Google Cloud: `automation_state = "blocked"` rồi apply. Hoặc xoá trust của trigger role | Mọi automation dừng ở bước đầu, kể cả khi cell bị chiếm |
| Tenant | `remediation:stop` | Màn Tối ưu, hoặc `PUT /api/v1/admin/remediation/kill-switch` với `{"on": true, "reason": "..."}` | Từ chối mọi execution mới của tenant; execution đang `running` vẫn được theo dõi tới khi xong |
| Deployment | Vận hành cell | `remediation.mode = "off"` hoặc `"assisted"`, apply | Xoá role remediation; state machine từ chối `execute` |

Tắt kill switch của tenant cần thêm `remediation:manage`. Mỗi lần đổi ghi audit, phát `remediation.kill_switch` và alarm `remediation_kill_switch`. Kill switch không dừng automation đang chạy; muốn dừng thì huỷ execution đó.

## 6. Mã từ chối thường gặp

API trả `409 policy_denied` kèm `reason`; engine ghi cùng mã vào execution `blocked`.

| Mã | Nghĩa | Việc cần làm |
|---|---|---|
| `deployment_mode`, `tenant_mode` | Deployment hoặc chính sách của tenant chưa ở `managed` | Mục 3 |
| `no_automation` | Playbook chỉ có ở chế độ assisted | Làm theo bản bàn giao |
| `approval_missing`, `plan_changed` | Action chưa được duyệt, hoặc plan hiện tại không phải plan đã duyệt | Gửi duyệt plan hiện tại |
| `kill_switch` | Kill switch của tenant đang bật | Xác nhận lý do rồi tắt |
| `no_rule` | Không luật nào khớp account, Region, môi trường, loại tài nguyên, playbook, rủi ro | Sửa chính sách (cần duyệt) |
| `excluded_tag` | Tài nguyên có tag loại trừ | Không chạy; đây là ý muốn của khách |
| `iac_managed` | Tài nguyên do IaC quản lý và chính sách đặt `block` | Sửa trong IaC theo mục "Thay đổi trong IaC" của bản bàn giao |
| `outside_window`, `frozen` | Ngoài cửa sổ thay đổi hoặc trong giai đoạn đóng băng | Chờ |
| `limit_concurrent`, `limit_daily`, `limit_account_daily` | Chạm giới hạn | Chờ hoặc sửa giới hạn (cần duyệt) |
| `approval_expired` | Phê duyệt quá hạn | Tạo plan mới và duyệt lại |
| `resource_drift` | Tài nguyên khác lúc duyệt | Tạo plan mới và duyệt lại |
| `playbook_changed` | Playbook đã đổi mã băm sau khi duyệt | Tạo plan mới và duyệt lại |
| `check_failed`, `stale_evidence` | Một check mức chặn không đạt ở lần kiểm lại, hoặc bằng chứng sử dụng quá cũ | Xem chi tiết check trong execution; chạy lại pipeline để có bằng chứng mới |
| `no_connection`, `connection_disabled`, `region_not_allowed` | Account chưa có connection đang bật, hoặc Region không nằm trong connection | Mục 3 bước 4 |
| `change_ref_required` | Chính sách yêu cầu mã change | Nhập mã change khi yêu cầu chạy |
| `resource_busy` | Tài nguyên đang có một execution chưa kết thúc | Chờ execution đó, hoặc giải quyết nếu nó ở `unknown` |
| `nothing_to_undo` | Yêu cầu rollback khi chưa có lần apply thành công | Không cần làm gì |

## 7. Execution thất bại, quá hạn hoặc không xác định

- **`failed`** (alarm `remediation_failed`): xem `status_reason` của execution và log task ingest theo `execution_id`. Provider từ chối lời gọi (sai phiên bản document, thiếu tag, kill switch của khách, thiếu quyền) thì không có gì thay đổi. Automation thất bại giữa chừng thì đọc đầu ra của automation trong account khách. **Không có thử lại tự động**: sau khi xử lý nguyên nhân, tạo yêu cầu execution mới.
- **`timed_out`**: automation chạy quá `execution_timeout_minutes`; engine đã gửi lệnh dừng. Kiểm tra trạng thái tài nguyên trước khi làm gì tiếp. Với `aws.ebs.gp2-to-gp3`, một lần sửa volume không huỷ được và có thể vẫn hoàn tất.
- **`unknown`** (alarm `remediation_unknown`, mức `critical`): làm theo `security-incidents.md` mục 7. Chỉ người giải quyết được trạng thái này:

  ```bash
  curl -X POST https://<host>/api/v1/optimization/executions/<id>/resolution -H 'X-CT-Request: 1' -H 'Content-Type: application/json' \
    --cookie "$SESSION" -d '{"status": "succeeded", "note": "Automation exec-0123 đã Success; volume là gp3 (đã kiểm trên console)"}'
  ```

- **Xác minh `failed`**: thay đổi được báo thành công nhưng tài nguyên không ở trạng thái mong đợi. Hệ thống không tự rollback. Kiểm tra tài nguyên, rồi quyết định rollback.
- **Xác minh `unavailable`**: không đọc được tài nguyên sau 3 lần (mỗi 30 phút). Thường do role đọc thiếu `AllowResourceInspection` hoặc chưa tin role remediation.
- **Task ingest chết giữa chừng**: sweep của worker (5 phút một lần) nhận lại execution có heartbeat cũ hơn 10 phút. Trước khi bắt đầu lại, engine tra automation theo tag của execution, nên không có automation thứ hai.
- **Task không bao giờ chạy** (`not_started`): execution ở `pending` quá 1 giờ thành `failed`; chưa có gì gửi tới provider. Thường do tenant chưa có trong `remediation.tenants` của cell (state machine không truyền được role remediation), hoặc ECS không khởi động được task. Xem execution Step Functions `pb-execute-<job_id>`.
- **Engine im lặng sau khi đã bắt đầu** (`engine_unreachable`): quá 6 giờ không có heartbeat thì execution thành `unknown`. Xử lý như `unknown` ở trên.

## 8. Theo dõi

- **Alarm:** `remediation_unknown`, `remediation_failed`, `remediation_kill_switch` (module `cell`, SNS của cell).
- **Thông báo:** kênh của tenant đăng ký được `optimization.execution_finished`, `optimization.execution_verified`, `remediation.kill_switch`. Mọi sự kiện, gồm `optimization.plan_ready` và `optimization.execution_requested`, ra EventBridge bus của cell.
- **Audit:** mọi bước ghi vào chuỗi audit của tenant (`plans.*`, `actions.approved` kèm `plan_hash`, `executions.*`, `remediation.*`, `playbooks.*`). Phía khách: CloudTrail `StartAutomationExecution` với principal là role remediation, và tag `ct-execution-<id>` trên automation có giá trị là `plan_hash`.
- **Log:** mọi dòng của engine có `tenant_id`, `execution_id`, `plan_id`, `action_id`.
- **State machine:** execution Step Functions tên `pb-<op>-<job_id>`; kết thúc `PlaybookRefused` nghĩa là cell không ở chế độ cần cho thao tác đó.

## 9. Chạy thử trên account thử (bắt buộc trước khi bật cho khách)

Chưa bước nào dưới đây được chạy trên cloud thật. Ghi kết quả vào ticket triển khai.

1. Tạo một volume gp2 nhỏ và một instance non-production trong account thử; gắn `ct:remediation = allowed` và tag môi trường.
2. Triển khai template phía khách; ghim phiên bản `1` cho `CT-EbsGp2ToGp3` và `CT-EbsGp3ToGp2`.
3. Kiểm quyền bằng tay với role remediation: `StartAutomationExecution` với phiên bản đã ghim thành công; với `$LATEST`, phiên bản khác hoặc document khác bị `AccessDenied`. Role ingest assume trigger role bị từ chối.
4. Chạy trọn luồng mục 4 cho `aws.ebs.gp2-to-gp3`; xác nhận tag trên automation, trạng thái `succeeded`, xác minh `passed`.
5. Đặt parameter kill switch của khách thành `blocked`, yêu cầu execution mới: automation `Failed` ở bước đầu, execution `failed`, không có thay đổi.
6. Gắn `ct:protect` lên volume: cổng 1 từ chối `excluded_tag`. Bỏ tag chấp thuận: document thất bại ở bước kiểm tag.
7. Rollback sau khi lần sửa `completed`; xác nhận ticket `rolled_back`.
8. Dừng task ingest giữa lúc `running` (`aws ecs stop-task`): sweep nhận lại, không có automation thứ hai.
9. Lặp lại bước 4 và 5 cho `aws.ec2.stop-idle-nonprod` và `aws.ebs.snapshot-volume`, và cho Azure, Google Cloud nếu dùng.

Những điểm chưa kiểm được ngoài cloud thật: hành vi IAM của `ssm:StartAutomationExecution` với ba loại resource và điều kiện `ssm:DocumentVersion`; quyền `ssm:AddTagsToResource` khi bắt đầu kèm tag; điều kiện `aws:ResourceTag` trên `StopAutomationExecution`; kiểu tham số `Integer` của document khi nhận chuỗi; cú pháp runbook và workflow.

## 10. Tắt tính năng

1. Bật kill switch của tenant; chờ các execution đang chạy kết thúc hoặc huỷ chúng.
2. Tenant admin đưa chính sách về `read_only` (cần duyệt nếu đang `managed`).
3. Cell: `remediation = { mode = "off" }`, apply. Các route trả `404 not_configured`, role remediation bị xoá.
4. Khách xoá stack `remediation` (trigger role, role thực thi, document) và đặt lại `AllowResourceInspection=false`, `CellRemediationRoleArn` rỗng.

Dữ liệu plan, execution và audit được giữ; không cần `down` migration để tắt tính năng. `migrate down-to 12` xoá các bảng plan, execution, chính sách, connection và playbook của khách cùng dữ liệu trong đó (chuỗi audit vẫn còn): chỉ dùng khi quay phiên bản ứng dụng và chấp nhận mất lịch sử này, sau khi đã sao lưu.
