# Mô hình chi phí của một cell

Mục đích: liệt kê những gì một cell tạo ra trên AWS và cách tính chi phí của nó (NFR-COST, review chi phí ở Giai đoạn 7). Chưa có giá: giá lấy từ AWS Pricing Calculator hoặc Price List API (`aws pricing get-products`) cho Region của cell, rồi đối chiếu với hoá đơn sau tháng chạy đầu tiên. Danh mục dưới đây theo giá trị mặc định của `infra/modules/cell`.

## 1. Tài nguyên cố định theo giờ

| Thành phần | `dev` / `stg` | `prod` | Đơn vị tính giá |
|---|---|---|---|
| ECS Fargate `api` (0,5 vCPU, 1 GiB) | 2 task | 2 task (tối thiểu) | vCPU-giờ, GB-giờ |
| ECS Fargate `worker` (`task_sizes.worker`) | 1 task | 1 task | vCPU-giờ, GB-giờ |
| ECS Fargate `agent` (khi bật AI) | 1 task | 1 task | vCPU-giờ, GB-giờ |
| RDS PostgreSQL `db.t4g.medium`, gp3 | Single-AZ | Multi-AZ | instance-giờ, GB-tháng lưu trữ, backup vượt dung lượng DB |
| Application Load Balancer | 1 | 1 | giờ, LCU-giờ |
| NAT gateway (`egress = nat`) | 1 | 1 mỗi AZ (2–3) | giờ, GB xử lý |
| Interface VPC endpoint (`egress = none`) | 7–10 endpoint × số AZ | như trên | endpoint-giờ mỗi AZ, GB xử lý |
| AWS WAF | 1 web ACL, 5 rule | như trên | web ACL-tháng, rule-tháng, triệu request |
| KMS customer managed key | 1 | 1 | key-tháng, request |
| Secrets Manager | master DB (do RDS quản lý), break-glass; client secret OIDC nếu lưu bằng `aws-sm:` | như trên | secret-tháng, request |

Với `egress = none` (Customer-Hosted, mạng hạn chế), endpoint cơ bản là `ecr.api`, `ecr.dkr`, `logs`, `sts`, `secretsmanager`, `kms`, `states`. Thêm `events` khi có event bus, `email` khi gửi bằng SES, `bedrock-runtime` khi bật AI. Mỗi endpoint tính phí ở từng AZ, nên chi phí endpoint thường lớn hơn một NAT gateway ở cell nhỏ.

## 2. Tài nguyên theo dung lượng và lượt dùng

| Thành phần | Yếu tố quyết định | Đơn vị tính giá |
|---|---|---|
| ECS Fargate `ingest` (arm64, 50 GiB ephemeral) | Số lượt × thời gian một lượt (100 account × 13 tháng ≈ 2 phút ở local) | vCPU-giây, GB-giây, ephemeral storage |
| Step Functions | Số lượt pipeline × số bước | state transition |
| S3 lake (bronze, gold) | Dung lượng CUR của khách (D5) × số version giữ | GB-tháng, request PUT/GET |
| S3 audit (Object Lock) | Số sự kiện audit; giữ ≥ 5 năm (NFR-AUD) | GB-tháng |
| S3 log ALB, WAF, CloudWatch Logs | Lượng request; `log_retention_days` (365) | GB nạp, GB-tháng |
| CloudWatch alarm | 13 alarm của cell | alarm-tháng |
| EventBridge, Scheduler, SNS | Số sự kiện, số lịch, số thông báo | triệu sự kiện, lượt gọi |
| SES (khi bật) | Số e-mail | 1.000 e-mail |
| Bedrock (khi bật AI) | Token vào và ra mỗi câu hỏi × số câu | triệu token (giá theo model và Region) |
| Gọi API của khách (Cost Explorer, Cost Optimization Hub, CloudWatch) | Tính vào account của khách: Cost Explorer tính theo request; `GetMetricData` tính theo số metric | request, metric |

## 3. Cách đo khi đã chạy

1. Bật cost allocation tag `Project`, `Cell`, `Environment` trong Billing của account (các tag có trong `default_tags` của stack).
2. Sau một tháng, nhóm Cost Explorer theo `Cell` và dịch vụ; so với bảng trên.
3. Với Dedicated và Customer-Hosted Cell, chi phí của cell là chi phí phục vụ tenant đó. Với Pooled Cell sau này, chia theo số dòng mart hoặc số request của từng tenant.
4. Ghi kết quả vào bảng dưới.

| Tháng | Cell | Môi trường | Tổng | Ba dịch vụ lớn nhất | Ghi chú |
|---|---|---|---|---|---|
| — | — | — | — | — | Chưa có cell chạy trên AWS |
