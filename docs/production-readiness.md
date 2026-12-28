# Sẵn sàng production: trạng thái theo NFR

Cập nhật: 2026-12-26 (chuẩn bị Giai đoạn 7, chưa có môi trường AWS). Tiêu chí của Giai đoạn 7: đạt mọi NFR ở `docs/requirements.md` §4 và không còn finding pentest mức High.

Trạng thái:
- **Đạt (local/CI):** có kiểm tự động hoặc số đo, nhưng chưa trên AWS.
- **Chờ AWS:** cần cell `stg` để đo hoặc diễn tập.
- **Chờ khách:** cần khách xác nhận mục tiêu.

| NFR | Cách kiểm | Bằng chứng hiện có | Trạng thái | Còn thiếu |
|---|---|---|---|---|
| NFR-AVL (*) | Alarm `/readyz` và tỷ lệ 5xx; 2 task API ở 2 AZ; RDS Multi-AZ ở `prod` | Test Terraform (`prod_runtime_is_highly_available`), alarm trong module `cell` | Chờ AWS, chờ khách | Đo một tháng ở `stg`; khách chốt 99,5% hay 99,9% và khung bảo trì |
| NFR-REC (*) | Diễn tập PITR (`docs/runbooks/restore.md`); `migrate verify-integrity` sau khi khôi phục | Khôi phục local bằng `pg_dump`/`pg_restore` và kiểm toàn vẹn (`docs/phase-7-report.md`) | Chờ AWS | Diễn tập PITR thật, đo RPO/RTO |
| NFR-FRS | Thời gian một lượt ingest; anomaly ở bước `analyze` cùng lượt | 100 account × 13 tháng: 98 giây ở local | Đạt (local) | Đo với export thật và S3 |
| NFR-PERF | `tools/loadtest`; một lượt ingest 100 account ≤ 30 phút; trợ lý p95 ≤ 30 s | Kết quả load test local (`docs/phase-7-report.md`) | Đạt một phần (local) | Chốt tốc độ mục tiêu (số người dùng đồng thời); đo trên RDS; đo trợ lý với model thật |
| NFR-ISO | Test RLS, `migrate verify`, test quyền theo route | `TestRowLevelSecurityIsolatesTenants`, `TestVerifyTenantIsolationDetectsUnprotectedTable`, test quyền của mọi nhóm route; test cache theo tenant | Đạt (CI) | Pentest kiểm IDOR giữa tenant |
| NFR-SEC | Baseline ADR-0008; Trivy, govulncheck, gosec; TLS 1.3 ở ALB; KMS CMK theo cell | CI `security scan`, test Terraform (TLS, mã hoá, không ECS Exec) | Đạt (CI) | Pentest; kiểm xoay vòng secret ở `stg` |
| NFR-RES (*) | Chính sách Region của AI; VPC endpoint; không cross-Region | Test chính sách và Terraform của AI | Đạt (CI), chờ khách | Khách xác nhận Region và mọi ngoại lệ |
| NFR-AUD (*) | Hash chain, export Object Lock mỗi giờ; giữ online ≥ 1 năm, WORM ≥ 5 năm | Test audit; `verify-integrity` | Đạt (CI), chờ khách | Khách chốt thời hạn; thời hạn giữ báo cáo và journal |
| NFR-OBS | Log JSON có `request_id`, `run_id`; OpenTelemetry; alarm | Alarm của cell; log có cấu trúc | Đạt một phần | Dashboard và SLO trên CloudWatch ở `stg`; span cho trợ lý |
| NFR-COST | Tag `Project`, `Cell`, `Environment` (`default_tags` của stack); với Dedicated và Customer-Hosted Cell, chi phí của cell là chi phí của tenant; mô hình chi phí theo cell | `docs/cost-model.md` (danh mục tài nguyên, chưa có giá) | Chờ AWS | Bật cost allocation tag; điền giá; so với hoá đơn sau một tháng |
| NFR-I18N | Giao diện, báo cáo, thông báo tiếng Việt và tiếng Anh | Test web; PDF tiếng Việt kiểm bằng mắt | Đạt | — |
| NFR-DEP | Một module `cell` cho mọi mô hình | Test Terraform cho Dedicated và Customer-Hosted | Đạt (CI) | Diễn tập cài Customer-Hosted |
| NFR-NET | `egress = none`: chỉ VPC endpoint | Test `restricted_network_uses_endpoints` | Đạt (CI) | Diễn tập trong account bị khoá Internet |
| NFR-AI | AI tắt mặc định; chức năng khác không phụ thuộc | Test API và web khi AI tắt | Đạt | — |
| NFR-NUM | `money.Decimal`, `NUMERIC`; test kiến trúc cấm số thực | `internal/archtest` | Đạt | — |

## Câu hỏi cần chốt cho Giai đoạn 7

1. **Tải mục tiêu của NFR-PERF:** số người dùng đồng thời và số request mỗi giây ở giờ cao điểm. Đề xuất: 20 request đọc/giây cho mỗi cell (khoảng 100–200 người dùng đang mở màn hình).
2. **Đơn vị pentest** và thời gian; phạm vi đề xuất ở `docs/pentest-scope.md`.
3. Các mục (*) của §4 như đã liệt kê ở `docs/open-decisions.md` §4.
