# Báo cáo Giai đoạn 3: ngân sách, anomaly, thông báo

Ngày: 2026-12-25. Phạm vi theo `docs/roadmap.md`, Giai đoạn 3. Có thêm hai việc còn lại của Giai đoạn 2: đăng nhập break-glass và job dọn phiên hết hạn.

## 1. Tóm tắt

Phần code của Giai đoạn 3 đã xong và được kiểm ở local và CI. Hai tiêu chí hoàn thành:

| Tiêu chí | Trạng thái |
|---|---|
| Anomaly mới tới kênh của tenant ≤ 1 giờ | Đường đi đã có và có test: bước `analyze` ghi anomaly và sự kiện trong một transaction; job dispatch được xếp ngay khi có sự kiện (quét lại mỗi phút); một lần gửi thử lại tối đa 8 lần trong khoảng 42 phút. **Chưa đo trên AWS**: thời gian từ lúc AWS giao dữ liệu tới bước `analyze` phụ thuộc lịch pipeline của tenant |
| Import ngân sách có version và duyệt | Đạt: mỗi file là một version bất biến; người import gửi duyệt; chỉ `approver` khác người import mới kích hoạt được; version cũ chuyển `superseded`. Có integration test |

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00004`: `outbox_events`, `notification_channels`, `notification_deliveries`, `budget_versions`, `budget_lines`, `budget_alerts`, `anomaly_rules`, `anomalies`, `breakglass_credentials`; mọi bảng có RLS ép buộc. Thêm loại duyệt `budget_version` và bước pipeline `analyze` | `internal/db/migrations` |
| Outbox | Sự kiện ghi cùng transaction với thay đổi; job dispatch khoá theo lô, route tới kênh, phát lên EventBridge (tuỳ chọn) | `internal/events` |
| Thông báo | Kênh e-mail (SES hoặc SMTP relay), webhook ký HMAC-SHA256, Teams (Adaptive Card); lọc theo loại sự kiện và mức độ; tiếng Việt và tiếng Anh; danh sách host webhook do vận hành cho phép; lịch sử gửi; gửi thử | `internal/notify` |
| Ngân sách | Template Excel (sheet hướng dẫn hai ngôn ngữ); kiểm từng dòng và trả lỗi theo dòng, cột; version, gửi duyệt, duyệt hoặc từ chối; so với thực tế theo tháng, % đã dùng, dự báo tuyến tính; cảnh báo theo ngưỡng (mặc định 80 % và 100 %) | `internal/budget` |
| Anomaly | Quy tắc theo tenant (toàn tenant, dịch vụ, account, hoặc chiều bất kỳ): ngày vượt trung bình 14 ngày trước cả theo % và theo số tiền; mức `critical` theo số tiền; nguyên nhân chính theo dịch vụ hoặc usage type. Đọc AWS Cost Anomaly Detection qua role của khách. Triage: ghi nhận, đã xử lý, bỏ qua, mở lại | `internal/anomaly` |
| Semantic layer | `SeriesSQL`: chuỗi theo ngày hoặc tháng, không gộp nhóm, cho phân tích | `internal/semantic` |
| Pipeline | Bước `analyze` sau `reconcile` (Step Functions và `ingest analyze`); lượt lỗi phát `ingest.run_failed` | `internal/pipeline`, `infra/modules/cell/pipeline.tf` |
| Break-glass | Mật khẩu Argon2id + TOTP, có hạn ≤ 24 giờ, khoá sau 5 lần sai, phiên ≤ 1 giờ; `migrate breakglass-issue/-revoke`; credential ghi vào Secrets Manager ngoài local | `internal/identity/breakglass.go`, `cmd/migrate` |
| Dọn dữ liệu | Job `maintenance.cleanup` mỗi giờ: phiên, login request, yêu cầu duyệt quá hạn, credential break-glass hết hạn, outbox quá 90 ngày | `cmd/worker` |
| API | 17 route mới: ngân sách (6), anomaly (4), kênh thông báo (6), break-glass (1); 6 permission mới | `internal/httpapi/phase3.go`, OpenAPI 0.4.0 |
| SPA | Màn Ngân sách, màn Bất thường, kênh thông báo trong màn Quản trị, form đăng nhập khẩn cấp `#/breakglass` | `web/src/pages` |
| Terraform | EventBridge bus mã hoá bằng KMS của cell; secret break-glass; quyền SES, EventBridge, SMTP secret cho worker; endpoint `events` và `email` khi không có NAT; egress SMTP; 2 alarm mới; `ce:GetAnomalies` trong role của khách | `infra/modules/cell/notifications.tf`, `deploy/customer` |
| Runbook | Thông báo và EventBridge; break-glass | `docs/runbooks` |

## 3. Kiểm thử

| Kiểm thử | Nội dung |
|---|---|
| Integration ngân sách | Import; file sai trả lỗi theo dòng; người khác không gửi duyệt được; người import không tự duyệt; `tenant_admin` không duyệt được ngân sách; duyệt kích hoạt version; ngưỡng 50 % và 100 % phát đúng 2 sự kiện, lần chạy sau không phát lại; % và dự báo đúng; version 2 thay version 1 |
| Integration anomaly | Mart 21 ngày có một ngày tăng đột biến: 3 quy tắc mặc định tìm đúng 3 anomaly `critical` với số dự kiến, thực tế, mức tăng chính xác và nguyên nhân theo usage type; ngày cuối (chưa đủ dữ liệu) không bị xét; chạy lại không tạo anomaly hay sự kiện mới; import Cost Anomaly Detection đổi double sang decimal đúng; triage và thay quy tắc |
| Integration thông báo | Hai tenant; route theo loại và mức độ (3 lần gửi); dispatch lại không gửi trùng; EventBridge nhận đúng lô; 503 được thử lại, lần sau thành công; chữ ký webhook kiểm được; e-mail tiếng Việt tới 2 người nhận; tenant khác không nhận sự kiện; gửi thử chỉ tới một kênh; lần thử cuối thất bại thành `failed` |
| Integration break-glass | Cấp có hạn; đăng nhập đúng; mã TOTP dùng lại bị từ chối; 5 lần sai khoá credential kể cả khi nhập đúng; audit đủ các lần; thu hồi kết thúc phiên |
| Unit | Thuật toán anomaly (ngưỡng biên, ngày thiếu tính là 0, nguyên nhân); parse Excel (số serial ngày của Excel, ngưỡng, trùng dòng, thiếu cột, file không phải xlsx); TOTP theo vector của RFC 6238; Argon2id; host được phép; render tiếng Việt; escape HTML; MIME; chữ ký và retry webhook; cấu hình; route API (quyền, CSRF, 422 có danh sách lỗi, 401 đồng nhất cho break-glass) |
| Web | Import có lỗi hiện bảng dòng lỗi và gửi `FormData`; triage anomaly; đăng nhập break-glass gửi header CSRF |
| Terraform | Bus và secret dùng KMS của cell; worker được `PutEvents`, không được gửi e-mail khi tắt; SES qua endpoint khi không có NAT; thiếu SES identity bị từ chối; state machine có `analyze` sau `reconcile`; 7 alarm từ log |

Kết quả chạy cụ thể ở mục 6.

## 4. Quyết định đã áp dụng

| Quyết định | Lý do |
|---|---|
| Notifier chạy trong worker (job `notify.deliver`), không dùng Lambda | Một runtime; retry và lịch sử gửi dùng lại hàng đợi job; local giống production. EventBridge bus vẫn là điểm tích hợp. Ghi ở ADR-0003 |
| Host webhook do vận hành cho phép theo cell | Kênh webhook có thể gửi số liệu chi phí ra ngoài; vận hành kiểm soát đích, không có request tới địa chỉ nội bộ |
| E-mail qua SES API (role của task) hoặc SMTP relay | SES API không cần credential dài hạn; relay cho Customer-Hosted Cell có hạ tầng mail riêng |
| File ngân sách gửi thẳng tới API, không lưu file gốc | File nhỏ (< 960 KiB, ≤ 5000 dòng), đọc có giới hạn giải nén; chỉ lưu SHA-256 và các dòng đã kiểm. Đường upload qua S3 + GuardDuty để dành cho file lớn |
| Chỉ `approver` duyệt ngân sách | Tách nhiệm vụ: analyst import, Finance duyệt, `tenant_admin` không duyệt |
| Anomaly theo quy tắc chỉ xét charge category `Usage`, bỏ ngày mới nhất | Phí mua RI/SP và thuế làm tăng giả; ngày mới nhất thường chưa đủ dữ liệu |
| Credential break-glass ghi vào Secrets Manager | Không bao giờ xuất hiện trong log của task |

## 5. Còn tồn tại

| Vấn đề | Hướng xử lý |
|---|---|
| Chưa đo thời gian "anomaly tới kênh" trên AWS | Đo ở `stg` khi có account |
| Cost Explorer (đối soát và Cost Anomaly Detection) chỉ có endpoint ở `us-east-1`; cell không có NAT ở Region khác không gọi được | Hiện là cảnh báo của lượt chạy, quy tắc anomaly vẫn chạy. Xem xét interface endpoint `ce` liên Region khi khách cần |
| Webhook trong cell không có NAT cần đường ra | Proxy qua `HTTPS_PROXY` hoặc endpoint của khách; ghi trong runbook |
| Chưa có giao diện sửa quy tắc anomaly (API `PUT /api/v1/anomalies/rules` đã có) | Thêm khi khách cần |
| Anomaly theo tài nguyên: mart theo ngày không có resource ID | Phân tích ở mức gold (DuckDB) ở Giai đoạn 4 cùng phân loại tài nguyên |
| Ngân sách chỉ một tiền tệ cho mỗi version, chưa quy đổi | Khi có bảng tỷ giá theo tenant (F04) |
| Dự báo ngân sách tuyến tính theo ngày đã có dữ liệu | Dùng forecast của Cost Explorer khi cần độ chính xác cao hơn |
| Prototype thư viện PDF (rủi ro ở roadmap) chưa làm | Làm ở Giai đoạn 6 cùng báo cáo (D12) |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit của giai đoạn này.

| Kiểm tra | Kết quả |
|---|---|
| `go vet` (thường và tag `integration`) | Không lỗi |
| Unit test Go | 22 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | `budget`, `anomaly`, `notify`, `identity`, `db`, `oidcauth`, `jobs`, `audit`, `pipeline` đạt |
| Test DuckDB và pipeline (target `test` của `ingest.Dockerfile`, Linux) | Đạt |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO |
| Web | lint, typecheck, 13 test, build đạt |
| Terraform | Module `cell` 11/11, `customer-read-role` 3/3, `github-oidc` 3/3, `state-backend` 1/1; mọi stack `validate` đạt |
| Trivy `fs` và `config` (HIGH, CRITICAL) | 0 lỗ hổng, 0 secret, 0 cấu hình sai |
| actionlint, denylist, `sqlc diff` | Đạt |
| Chạy thử trên Compose | Migration `00004` áp dụng (schema version 4); `ingest run` chạy bước `analyze` (dữ liệu mẫu tăng đều nên không có anomaly); template Excel tải về đúng kiểu; `breakglass-issue` ở local in credential; mật khẩu sai trả 401, mật khẩu + TOTP đúng trả 204 và phiên có 11 permission của `tenant_admin`; tạo kênh e-mail; kênh webhook bị từ chối vì cell chưa cho phép host nào (400); gửi thử tới kênh e-mail trong một lần, nội dung tiếng Việt; audit ghi đủ; `breakglass-revoke` kết thúc phiên (401) |
