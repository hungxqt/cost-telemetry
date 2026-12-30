# Kế hoạch triển khai Optimization Playbooks

Thiết kế: [design.md](design.md). Quyết định: [ADR-0017](../adr/0017-optimization-playbooks.md).

## 1. Thứ tự và phụ thuộc

```mermaid
flowchart LR
  A["P0.1 Mô hình: internal/playbook<br/>định nghĩa, facts, check, plan_hash, chính sách"] --> B["P0.2 Migration 00013<br/>plan, execution"]
  B --> C["P0.3 Dịch vụ plan + cổng phê duyệt"]
  C --> D["P0.4 Engine inspect, verify<br/>+ inspector AWS"]
  D --> E["P0.5 API, bàn giao, ticket, follow-up"]
  E --> F["P0.6 Giao diện + template đọc"]
  F --> G["P1.1 Migration 00014<br/>chính sách, connection"]
  G --> H["P1.2 Chính sách, kill switch, maker-checker"]
  H --> I["P1.3 Engine execute + executor SSM"]
  I --> J["P1.4 IaC cell + template phía khách"]
  J --> K["P1.5 Giao diện managed"]
  K --> L["P2.1 Migration 00015<br/>playbook của khách, ánh xạ"]
  L --> M["P2.2 Azure, Google Cloud:<br/>inspector, executor, template"]
  M --> N["P2.3 Gợi ý IaC"]
```

P1 không bắt đầu trước khi P0 đạt tiêu chí nghiệm thu, vì cổng 2 của execution dùng lại toàn bộ đường inspect và plan của P0. P2 không đổi schema của P0 và P1.

## 2. P0: Assisted Remediation

| Hạng mục | Nội dung |
|---|---|
| Mô hình | `internal/playbook`: `Definition`, thư viện AWS (sáu playbook của [catalog.md](catalog.md)), `Facts`, check, suy ra tham số, `change`, `plan_hash`, dựng bản bàn giao |
| Database | `00013_playbook_plans.sql`; truy vấn sqlc |
| Dịch vụ | `internal/remediation`: tạo plan, đọc plan, cổng gửi duyệt và quyết định duyệt, execution `manual`, xác minh |
| Engine | `ingest playbook -op inspect|verify`; inspector AWS cho `EbsVolume`, `Ec2Instance`, `RdsDbInstance` |
| Tích hợp | `optimize.Service` (ba điểm gọi), `ticket` (checklist theo playbook, timeline, follow-up theo bộ lọc chi phí) |
| API | Các route plan, bàn giao, thư viện, trạng thái |
| Điều phối | `StartPlaybook` cho Step Functions, hàng đợi Azure và Google Cloud, và chạy tại chỗ ở local |
| IaC | Nhánh `Playbook` của state machine (role ingest); `CT_REMEDIATION_MODE`; tham số `AllowResourceInspection` của template telemetry |
| Giao diện | Bảng plan trong màn Tối ưu; tải bản bàn giao |

**Tiêu chí nghiệm thu P0**

1. Với `CT_REMEDIATION_MODE=off`, toàn bộ test hiện có đạt không sửa đổi, và không bảng mới nào có dòng.
2. Action có finding `EbsVolume` + `Upgrade` tạo được plan; plan tới `ready` với tham số suy ra đúng theo kích thước volume; plan `blocked` khi volume không phải `gp2`.
3. Gửi duyệt bị từ chối khi plan không `ready`. Quyết định duyệt bị từ chối khi plan đã đổi.
4. Tạo plan mới cho action đã duyệt đưa action về `proposed`.
5. Bản bàn giao tải được, có đủ: tài nguyên, thay đổi trước và sau, điều kiện, bước, rollback, xác minh, chi phí phát sinh, `plan_hash`.
6. Ghi `implemented` tạo execution `manual`; xác minh ra `passed` khi trạng thái khớp, `failed` khi lệch.
7. Ticket của action có plan nhận checklist của playbook; follow-up dùng bộ lọc `usage_type`.
8. Không route, job hay lệnh nào của P0 dùng quyền ghi vào account khách. Test template xác nhận role đọc chỉ có action đọc.

## 3. P1: Managed Remediation

| Hạng mục | Nội dung |
|---|---|
| Database | `00014_managed_remediation.sql` |
| Chính sách | Mô hình, kiểm tra hợp lệ, `Evaluate`, phiên bản, maker-checker loại `execution_policy`, kill switch |
| Connection | Tạo, ExternalId, bật tắt, phiên bản document |
| Engine | `Advance`: cổng 2, `Lookup`, `Start`, theo dõi, huỷ, timeout, `unknown`, xác minh, đồng bộ action |
| Executor | `internal/provider/aws`: Systems Manager Automation |
| Worker | `playbook.execute`, `playbook.sweep` |
| IaC cell | `remediation.tf`: role remediation (và theo tenant), `TaskRoleArn` cho `op = execute`, alarm |
| Template khách | `deploy/customer/remediation/aws/remediation.cfn.yaml`: trigger role, role thực thi, năm document, kill switch |
| API, giao diện | Execution, chính sách, kill switch, connection |

**Tiêu chí nghiệm thu P1**

1. Không có execution managed nào được tạo khi: deployment không `managed`; tenant không `managed`; kill switch bật; không có luật khớp; ngoài cửa sổ; trong giai đoạn đóng băng; vượt giới hạn; phê duyệt hết hạn; plan khác mã băm đã duyệt; tài nguyên có tag loại trừ.
2. Cổng 2 chặn mọi trường hợp của tiêu chí 1 xảy ra **sau** khi execution được tạo, và chặn khi tài nguyên đã đổi.
3. Hai lần `Advance` đồng thời bắt đầu đúng một automation. Task chết sau khi ghi `starting` không tạo automation thứ hai.
4. Lỗi không rõ kết quả dẫn tới `unknown` sau số lần thử đã định, có alarm, và chỉ `actions:execute` giải quyết được.
5. Execution thành công ghi action `implemented`, finding `actioned`, timeline ticket, audit và sự kiện trong một transaction.
6. Rollback managed đưa action về `rolled_back` và huỷ follow-up.
7. Thay đổi chính sách liên quan `managed` chỉ hiệu lực sau khi người thứ hai duyệt.
8. Test IaC: role `worker`, `ingest` không có quyền assume `ct-remediation-trigger*`; không có role remediation khi tính năng tắt.
9. Test template: trigger role không có action thay đổi tài nguyên; role thực thi chỉ có đúng danh sách action cho phép, mỗi action ghi có điều kiện tag.

## 4. P2: Extensibility và đa cloud

| Hạng mục | Nội dung |
|---|---|
| Database | `00015_custom_playbooks.sql` |
| Playbook của khách | Kiểm tra khai báo, đăng ký phiên bản, ngừng dùng, ánh xạ theo loại đề xuất, mặc định tham số |
| Azure | Inspector VM (ARM); executor Azure Automation; `deploy/customer/remediation/azure` |
| Google Cloud | Inspector instance (Compute); executor Workflows; `deploy/customer/remediation/gcp` |
| Gợi ý IaC | Mục "Thay đổi trong IaC" trong bản bàn giao và trong sự kiện `optimization.plan_ready` |

**Tiêu chí nghiệm thu P2**

1. Khai báo playbook sai (ID không có tiền tố `custom.`, check không tồn tại, placeholder chưa khai báo, tham số thiếu mẫu) bị từ chối với thông báo chỉ đúng trường.
2. Nội dung một phiên bản đã đăng ký không sửa được.
3. Playbook của khách không chạy managed khi chính sách không nêu đúng `id@phiên bản`.
4. Ánh xạ của tenant được ưu tiên hơn thư viện khi chọn playbook mặc định.
5. Executor Azure và Google Cloud qua cùng bộ contract test với executor AWS: idempotent khi gọi lại, tìm lại được execution, ánh xạ trạng thái đúng.
6. Plan cho tài nguyên có gợi ý IaC xuất đúng tên thuộc tính Terraform và CloudFormation.

## 5. Chiến lược kiểm thử

| Loại | Phạm vi | Công cụ |
|---|---|---|
| Unit | `internal/playbook`: suy ra tham số, check, `plan_hash` ổn định, chính sách (bảng tình huống), cửa sổ thay đổi qua nửa đêm và múi giờ, state machine, dựng bản bàn giao, kiểm khai báo playbook của khách, mã băm vàng | `go test` |
| Unit | Engine với inspector và executor giả: mọi nhánh của `Advance`, cuộc đua, timeout, huỷ, `unknown`, reconcile | `go test` |
| Contract | Executor AWS (client SSM giả theo interface của SDK), Azure và Google Cloud (`httptest` theo tài liệu REST): cùng một bộ tình huống | `go test` |
| Integration | PostgreSQL thật: migration lên, xuống, lên lại; RLS; ràng buộc; toàn bộ luồng P0 và P1 qua dịch vụ; cách ly tenant; khoá tài nguyên; hết hạn phê duyệt; maker-checker của chính sách | `-tags integration`, Testcontainers |
| HTTP | Mọi route: quyền trước input, mã lỗi, `not_configured` khi tắt; hợp đồng OpenAPI | `internal/httpapi` |
| Bảo mật | Mục 8 của [threat-model.md](threat-model.md) | Như trên, cộng test template và IaC |
| Hồi quy | Toàn bộ test hiện có chạy với tính năng tắt và bật | CI |
| Giao diện | Bảng plan, trạng thái theo chế độ, dải kill switch, lý do từ chối | Vitest |
| IaC | `terraform test` với provider giả cho module cell; kiểm cấu trúc template CloudFormation bằng Go; `terraform validate` cho template Google Cloud | `terraform`, `go test` |
| End-to-end cục bộ | `docker compose`: tạo plan trên nguồn `file://` với inspector dữ liệu mẫu, gửi duyệt, duyệt, bàn giao, ghi kết quả, xác minh | Thủ công theo runbook |

Không kiểm được ở môi trường phát triển: lần chạy thật trên AWS, Azure và Google Cloud. Chúng là điều kiện chuyển ADR-0017 sang "Chấp nhận".

## 6. Migration và tương thích ngược

- Ba migration đều chỉ thêm. Thứ tự deploy giữ nguyên: migrate trước, rồi rolling update.
- Binary phiên bản trước chạy được với schema mới: nó không biết cột và bảng mới; `actions` vẫn nhận các `UPDATE` cũ.
- Binary mới với `CT_REMEDIATION_MODE=off` không ghi bảng mới và không đăng ký job mới.
- Ràng buộc `approval_requests_kind_check` và `ticket_events_kind_check` được thay bằng bản rộng hơn; `Down` xoá dòng thuộc loại mới trước khi trả lại bản cũ.
- Rollback ứng dụng: quay về digest trước. Plan và execution đã tạo nằm yên; action đã về `proposed` do tạo plan mới vẫn hợp lệ với binary cũ.
- Rollback schema chỉ dùng ở `dev` (`migrate down-to`), như quy định hiện có.

## 7. Rollout

| Bước | Cấu hình | Điều kiện sang bước sau |
|---|---|---|
| 1. Phát hành với tính năng tắt | `CT_REMEDIATION_MODE=off` ở mọi cell | Một chu kỳ phát hành không lỗi hồi quy |
| 2. Assisted ở `dev` và `stg` | `assisted`; khách thử bật `AllowResourceInspection` | Tiêu chí nghiệm thu P0 trên account thật |
| 3. Assisted cho khách pilot | Chính sách tenant `assisted` | Một tháng: xác minh sau thay đổi khớp thực tế |
| 4. Managed ở `dev` với account thử | `managed`; template phía khách trong account thử; bật `aws:approve` | Tiêu chí nghiệm thu P1 trên account thật; diễn tập kill switch và `unknown` |
| 5. Managed cho khách pilot | Chỉ `aws.ebs.gp2-to-gp3`, môi trường không phải production | Pháp chế duyệt điều khoản; khách ký phạm vi |
| 6. Mở rộng | Thêm playbook và account theo chính sách của khách | Theo từng khách |

Tắt khẩn cấp ở mỗi tầng: kill switch tenant (vài giây); `CT_REMEDIATION_MODE=assisted` và deploy lại (vài phút); khách đặt kill switch hoặc xoá stack (không phụ thuộc nhà cung cấp).

## 8. Kết quả tự review thiết kế

Thiết kế được rà soát theo sáu góc nhìn trước khi viết mã. Các điểm đã sửa:

| Góc nhìn | Phát hiện | Xử lý |
|---|---|---|
| Solution Architect | Sweep tự đưa action về `proposed` khi phê duyệt hết hạn tạo thêm một nguồn thay đổi trạng thái action, và làm kẹt các action khách đã thực hiện tay nhưng chưa ghi nhận | Bỏ. Hạn hiệu lực chỉ chặn execution managed; ghi nhận thủ công không bị chặn |
| Solution Architect | Bảng `executions` lưu tiến độ thăm dò bằng hai cột có nghĩa gần nhau | Giữ `heartbeat_at` (phát hiện task chết) và `next_check_at` (lịch gọi lại); `checks` đếm số lần để tính lùi dần |
| Security Architect | Kill switch của tenant nằm trong database của cell nên không đứng vững khi cell bị chiếm | Ghi rõ nó là kiểm soát L1; kill switch phía khách là kiểm soát L3 và được nêu trong runbook là đường dừng khẩn cấp chính |
| Security Architect | Dùng lại ExternalId của nguồn dữ liệu cho trigger role làm một bí mật phục vụ hai quyền khác mức | Connection có ExternalId riêng |
| Security Architect | Rollback managed không qua duyệt có thể bị dùng để dao động trạng thái | Rollback vẫn qua chính sách, cửa sổ, khoá tài nguyên, và chỉ chạy khi trạng thái hiện tại đúng `change.after`; document rollback kiểm trạng thái |
| Backend Engineer | Engine giữ task chờ `aws:approve` tới 7 ngày là lãng phí | Mỗi lần chạy task theo dõi tối đa 10 phút, rồi sweep gọi lại theo lịch lùi dần tới 30 phút |
| Backend Engineer | `optimize` phụ thuộc trực tiếp `remediation` tạo vòng import với `ticket` | `optimize` và `ticket` nhận interface; `remediation` phụ thuộc `playbook`, không phụ thuộc `ticket` |
| Backend Engineer | Xác minh lưu thành trạng thái của execution làm state machine phình | `verification` là trường riêng, chỉ có nghĩa sau `succeeded` |
| Cloud Engineer | Giả định cũ "chờ 6 giờ giữa hai lần sửa volume" không còn đúng | Theo tài liệu hiện tại: lần trước phải `completed`, tối đa 4 lần mỗi 24 giờ |
| Cloud Engineer | IAM không ghim được phiên bản nếu chỉ dùng ARN `document/` | Dùng ARN `automation-definition/<tên>:<phiên bản>` và truyền `DocumentVersion` |
| Cloud Engineer | Quét mọi target group của Region có thể mất hàng trăm lời gọi | Giới hạn 100 nhóm; vượt thì check "không xác định" và chặn ở chế độ managed |
| FinOps Engineer | Cộng tiết kiệm ước tính của provider với cấu hình khác của plan cho con số sai | Ba con số tách riêng; plan ghi chú khi tham số khác cấu hình provider đề xuất |
| FinOps Engineer | Playbook snapshot hiển thị tiết kiệm của finding dù tự nó không tiết kiệm | Plan của playbook này ghi tiết kiệm bằng 0 và chi phí phát sinh |
| SRE | Execution `unknown` không có người chịu trách nhiệm | Alarm riêng, sự kiện `critical`, mục runbook, và chỉ giải quyết được bằng quyền `actions:execute` kèm ghi chú |
| SRE | Plan kẹt ở `inspecting` khi task không khởi động được | Sweep chuyển `failed` sau 30 phút |
| SRE | Xác minh `pending` mãi khi job mất | Sweep xếp lại tối đa 3 lần rồi ghi `unavailable` |

Các phần đã loại vì chưa cần:

- Bảng riêng cho kết quả từng check: lưu JSON trong plan là đủ, vì plan bất biến.
- Hàng đợi ưu tiên cho execution: giới hạn đồng thời của chính sách là đủ.
- Ngôn ngữ biểu thức cho playbook của khách: check tích hợp sẵn theo ID đáp ứng nhu cầu và không mở bề mặt tấn công.
- Tự động rollback khi xác minh thất bại: rủi ro dao động; để người quyết định.
- Dùng `StartExecutionPreview` của Systems Manager: chỉ đếm bước theo loại, không mô phỏng thay đổi.

## 9. Trạng thái hiện thực

Cả ba giai đoạn đã có mã nguồn và kiểm thử local. Chưa có lần chạy nào trên cloud thật, và chưa có gì được deploy.

| Giai đoạn | Đã có | Kiểm bằng |
|---|---|---|
| P0 Assisted | `internal/playbook`, migration `00013`, plan và phê duyệt gắn mã băm, inspector AWS, bản bàn giao, xác minh, checklist và phép đo của ticket, API, giao diện | Unit test; integration test trên PostgreSQL (`TestAssistedPlansBindApprovalsAndVerifyManualChanges`); client giả lập của EC2, Auto Scaling, ELB, RDS |
| P1 Managed trên AWS | Migration `00014`, chính sách và maker-checker, kill switch, connection, engine và sweep, executor Systems Manager Automation, role remediation và nhánh `Playbook` trong module `cell`, template CloudFormation phía khách | Integration test (`TestManagedExecutionsGatesAndRecovery`); client SSM giả lập; `terraform test` với provider giả lập; test cấu trúc của template |
| P2 | Migration `00015`, playbook của khách và ánh xạ, inspector và executor Azure, Google Cloud, template Bicep và Terraform phía khách, gợi ý IaC trong bản bàn giao | Unit test với máy chủ HTTP giả lập; `terraform test` cho template Google Cloud; test cấu trúc cho runbook và workflow |

Khác với kế hoạch ban đầu:

- `managed` chỉ có ở cell trên AWS. Cell trên Azure và Google Cloud dừng ở `assisted` (ADR-0017 mục 5).
- Mục cấu hình khắc phục nằm ở màn Tối ưu, không ở màn Quản trị.
- Chi tiết hiện thực khác thiết kế ban đầu được liệt kê ở `design.md` mục 17.

Việc còn lại trước khi cung cấp `managed` cho khách: chạy `docs/runbooks/optimization-playbooks.md` mục 9 trên account thử của từng cloud, chạy `cfn-lint` và `az bicep build` cho template phía khách, pentest theo `docs/pentest-scope.md`, và hoàn tất `operating-model.md` mục 6.
