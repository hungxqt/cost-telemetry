# Mô hình chi phí của một cell

Mục đích: liệt kê những gì một cell tạo ra trên AWS và cách tính chi phí của nó (NFR-COST, review chi phí ở Giai đoạn 7). Giá lấy từ AWS Pricing Calculator hoặc Price List API (`aws pricing get-products`) cho Region của cell, rồi đối chiếu với hoá đơn hằng tháng. Danh mục dưới đây theo giá trị mặc định của `infra/modules/cell`.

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

## 4. Cell trên Azure (ADR-0015)

Theo giá trị mặc định của `infra/modules/cell-azure`. Đơn giá lấy từ [Azure Retail Prices API](https://prices.azure.com/api/retail/prices) (USD, `southeastasia`, giá pay-as-you-go, ngày 2026-12-29). Ước tính tháng 730 giờ, tính bằng script, chưa gồm thuế.

| Thành phần | Đơn giá | `dev` (mẫu tfvars) | `prod` (mẫu tfvars) |
|---|---|---|---|
| PostgreSQL Flexible Server, compute | B2s 0,104 USD/giờ; D2ds v5 (2 vCore) 0,244 USD/giờ | B2s: 75,92 | D2ds v5 kèm standby zone-redundant: 356,24 |
| PostgreSQL, lưu trữ 64 GiB | 0,138 USD/GB-tháng | 8,83 | 17,66 (cả standby) |
| Container Apps `api` (0,5 vCPU, 1 GiB) | 0,000034 USD/vCPU-giây, 0,000004 USD/GiB-giây khi active | 1 replica: 55,19 | 2 replica: 110,38 |
| Container Apps `worker` (0,25 vCPU, 0,5 GiB) | như trên | 27,59 | 27,59 |
| Free grant mỗi subscription | 180.000 vCPU-giây, 360.000 GiB-giây | −7,56 | −7,56 |
| Job `drain` mỗi giờ (4 vCPU, 8 GiB, khoảng 60 giây mỗi lần) | như trên | 7,26 | 7,26 |
| Private endpoint (Blob, Key Vault) | 0,01 USD/giờ mỗi endpoint | 14,60 | 14,60 |
| Log Analytics | 5 GB/tháng miễn phí, sau đó 2,99 USD/GB | khoảng 5 GB: 0 | khoảng 15 GB: 29,90 |
| **Tổng cố định** | | **khoảng 182 USD/tháng** | **khoảng 556 USD/tháng** |

Các con số trên là giới hạn trên của phần Container Apps: replica không xử lý request được tính theo đơn giá idle (0,000004 USD/vCPU-giây), thấp hơn đơn giá active ở bảng. Environment chỉ dùng workload profile Consumption nên không có phí management 0,1 USD/giờ; phí này chỉ áp dụng cho Dedicated plan, private endpoint của environment và planned maintenance.

Theo lượt dùng:

| Thành phần | Đơn giá | Ghi chú |
|---|---|---|
| Job `ingest` (4 vCPU, 8 GiB) | khoảng 0,60 USD mỗi giờ chạy | Mỗi lượt pipeline hoặc kiểm tra kết nối là một execution |
| Blob Storage Hot LRS (lake, audit) | 0,02 USD/GB-tháng ở 50 TB đầu; ZRS ở `stg`/`prod` đắt hơn | Thêm phí giao dịch đọc ghi |
| Key Vault | 0,03 USD mỗi 10.000 thao tác | Secret OIDC và SMTP được cache 15 phút |
| Backup PostgreSQL vượt dung lượng DB | 0,095 USD/GB-tháng (LRS) | `prod` bật geo-redundant backup |
| Requests của Container Apps | 2 triệu request/tháng miễn phí, sau đó 0,40 USD mỗi triệu | Không áp dụng cho job |

Gắn tag `Project`, `Cell`, `Environment` (có sẵn trong module) vào cost analysis của subscription để đo theo cách ở mục 3.
