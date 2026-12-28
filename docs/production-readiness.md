# Kiểm chứng yêu cầu phi chức năng

Cập nhật: 2026-12-26. Tiêu chí của Giai đoạn 7: đạt mọi NFR ở `docs/requirements.md` §4 và không còn finding pentest mức High. Bảng dưới ghi cách kiểm từng NFR và bằng chứng tự động có trong repo. Các mục có dấu (*) là mục tiêu do khách xác nhận (`docs/open-decisions.md` §4).

| NFR | Cách kiểm | Bằng chứng trong repo |
|---|---|---|
| NFR-AVL (*) | Alarm `/readyz` và tỷ lệ 5xx; 2 task API ở 2 AZ; RDS Multi-AZ ở `prod` | Test Terraform `prod_runtime_is_highly_available`; alarm trong module `cell` |
| NFR-REC (*) | Point-in-time restore theo `docs/runbooks/restore.md`; `migrate verify-integrity` sau khi khôi phục | Diễn tập dump/restore và kiểm toàn vẹn (`docs/phase-7-report.md` §3) |
| NFR-FRS | Thời gian một lượt ingest; anomaly ở bước `analyze` cùng lượt | 100 account × 13 tháng: 98 giây (`docs/phase-7-report.md`) |
| NFR-PERF | `tools/loadtest` (`docs/runbooks/load-test.md`); một lượt ingest 100 account ≤ 30 phút; trợ lý p95 ≤ 30 s | p95 16 ms ở 100 request/giây (`docs/phase-7-report.md` §2) |
| NFR-ISO | Test RLS, `migrate verify`, test quyền theo route | `TestRowLevelSecurityIsolatesTenants`, `TestVerifyTenantIsolationDetectsUnprotectedTable`, test quyền của mọi nhóm route, test cache theo tenant |
| NFR-SEC | Baseline ADR-0008; Trivy, govulncheck, gosec; TLS 1.3 ở ALB; KMS CMK theo cell | Job `security scan` của CI; test Terraform (TLS, mã hoá, không ECS Exec); phạm vi pentest ở `docs/pentest-scope.md` |
| NFR-RES (*) | Chính sách Region của AI; VPC endpoint; không cross-Region khi chưa có phê duyệt | Test chính sách AI và Terraform của AI |
| NFR-AUD (*) | Hash chain, export Object Lock mỗi giờ; giữ online ≥ 1 năm, WORM ≥ 5 năm | Test audit; `migrate verify-integrity` |
| NFR-OBS | Log JSON có `request_id`, `run_id`; OpenTelemetry; alarm và dashboard | Alarm và dashboard trong module `cell`; log có cấu trúc |
| NFR-COST | Tag `Project`, `Cell`, `Environment` (`default_tags` của stack); chi phí của Dedicated và Customer-Hosted Cell là chi phí của tenant | `docs/cost-model.md` |
| NFR-I18N | Giao diện, báo cáo, thông báo tiếng Việt và tiếng Anh | Test web; PDF tiếng Việt |
| NFR-DEP | Một module `cell` cho mọi mô hình | Test Terraform cho Dedicated và Customer-Hosted |
| NFR-NET | `egress = none`: chỉ VPC endpoint | Test `restricted_network_uses_endpoints` |
| NFR-AI | AI tắt mặc định; chức năng khác không phụ thuộc | Test API và web khi AI tắt |
| NFR-NUM | `money.Decimal`, `NUMERIC`; test kiến trúc cấm số thực | `internal/archtest` |

## Cần chốt với khách

1. **Tải mục tiêu của NFR-PERF:** số người dùng đồng thời và số request mỗi giây ở giờ cao điểm. Đề xuất: 20 request đọc/giây cho mỗi cell (khoảng 100–200 người dùng đang mở màn hình).
2. **Đơn vị pentest** và thời gian; phạm vi đề xuất ở `docs/pentest-scope.md`.
3. Các mục (*) như đã liệt kê ở `docs/open-decisions.md` §4.