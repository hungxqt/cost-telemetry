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

## 5. Cell trên Google Cloud (ADR-0016)

Theo giá trị mặc định của `infra/modules/cell-gcp` và hai mẫu tfvars. Đơn giá lấy từ trang giá của [Cloud Run](https://cloud.google.com/run/pricing), [Cloud SQL](https://cloud.google.com/sql/pricing), [Cloud Load Balancing](https://cloud.google.com/vpc/network-pricing), [Cloud Armor](https://cloud.google.com/armor/pricing), [Cloud Scheduler](https://cloud.google.com/scheduler/pricing), [Secret Manager](https://cloud.google.com/secret-manager/pricing) và [Cloud Observability](https://cloud.google.com/stackdriver/pricing) (USD, ngày 2026-12-29). Các trang này hiển thị giá `us-central1` (Tier 1), nên bảng dưới tính theo `us-central1`. `asia-southeast1` trong mẫu tfvars thuộc Tier 2 của Cloud Run và có bảng giá Cloud SQL riêng; chọn region đó trên trang giá hoặc Pricing Calculator trước khi báo giá cho khách. Ước tính tháng 730 giờ, tính bằng script, chưa gồm thuế.

| Thành phần | Đơn giá (`us-central1`) | `dev` (mẫu tfvars) | `prod` (mẫu tfvars) |
|---|---|---|---|
| Cloud SQL Enterprise, compute | 0,0413 USD/vCPU-giờ, 0,007 USD/GiB-giờ; HA gấp đôi | `db-custom-1-3840`, zonal: 49,31 | `db-custom-2-7680`, HA: 197,25 |
| Cloud SQL, SSD | 0,000232877 USD/GiB-giờ (HA 0,000465753) | 20 GiB: 3,40 | 50 GiB HA: 17,00 |
| Cloud Run service `api` (1 vCPU, 1 GiB) | Idle của min instance: 0,0000025 USD/vCPU-giây và /GiB-giây | `api_min_instances = 0`: 0 khi không có request | 1 min instance idle: 13,14 |
| Cloud Run worker pool `worker` (1 vCPU, 0,5 GiB) | 0,000011244 USD/vCPU-giây, 0,000001235 USD/GiB-giây | 31,17 | 31,17 |
| Free tier worker pool mỗi billing account | 384.204 vCPU-giây, 728.744 GiB-giây | −5,22 | −5,22 |
| Job `drain` mỗi giờ (8 vCPU, 32 GiB, tối thiểu 1 phút mỗi lần) | 0,000018 USD/vCPU-giây, 0,000002 USD/GiB-giây | 9,11 | 9,11 |
| Free tier job mỗi billing account | 240.000 vCPU-giây, 450.000 GiB-giây | −5,22 | −5,22 |
| Global forwarding rule | 0,025 USD/giờ cho 5 rule đầu | 18,25 | 18,25 |
| Cloud Armor Standard | 5 USD/policy-tháng, 1 USD/rule-tháng | 7 rule (có allow-list): 12,00 | 6 rule: 11,00 |
| Cloud Scheduler | 0,10 USD/job-tháng, 3 job đầu miễn phí mỗi billing account | 2 job: 0 | 2 job: 0 |
| Secret Manager | 6 version đầu miễn phí, sau đó 0,06 USD/version-tháng | 0 | 0 |
| **Tổng cố định** | | **khoảng 113 USD/tháng** | **khoảng 286 USD/tháng** |

- Địa chỉ IP tĩnh gắn vào forwarding rule không tính phí. Với `edge = external_lb`, bỏ dòng forwarding rule và Cloud Armor; load balancer của khách tính theo bảng giá của nó.
- `api` dùng billing theo request: khi xử lý request, đơn giá là 0,000024 USD/vCPU-giây và 0,0000025 USD/GiB-giây. Một instance bận suốt tháng tốn 69,64 USD; đó là giới hạn trên của một instance.
- Job `drain` dùng cấu hình của `ingest`, nên mỗi lần chạy tính tối thiểu 1 phút ở 8 vCPU, 32 GiB dù hàng đợi trống. Giãn `drain_schedule` để giảm phần này.
- Free tier của Cloud Run tính chung cho mọi project của billing account. Nếu billing account đã dùng hết, bỏ hai dòng free tier.
- Cloud Monitoring bắt đầu tính phí alerting không sớm hơn 01/09/2027: 0,35 USD mỗi metric reference mỗi tháng, cộng 0,50 USD mỗi triệu điểm trả về. Cell có 5 alert policy, mỗi policy một metric reference: 1,75 USD/tháng cộng phần điểm trả về.

Theo lượt dùng:

| Thành phần | Đơn giá (`us-central1`) | Ghi chú |
|---|---|---|
| Job `ingest` (8 vCPU, 32 GiB) | khoảng 0,75 USD mỗi giờ chạy | Volume `/work` trong RAM nằm trong 32 GiB, không tính thêm |
| Cloud Storage Standard (lake, audit) | 0,000027397 USD/GiB-giờ, khoảng 0,02 USD/GiB-tháng | Thêm phí thao tác; object trong bucket audit không xoá được trước hạn retention |
| Backup Cloud SQL | 0,000109589 USD/GiB-giờ, khoảng 0,08 USD/GiB-tháng | 14 bản hằng ngày và log cho point-in-time recovery |
| Load balancer xử lý dữ liệu | 0,008 USD/GiB vào và ra | Cộng phí truyền dữ liệu ra internet |
| Cloud Armor | 0,75 USD mỗi triệu request | Tính trên request tới policy của backend service |
| Cloud Logging | 50 GiB đầu mỗi project miễn phí, sau đó 0,50 USD/GiB | VPC Flow Logs của subnet là vended log, 0,25 USD/GiB |
| Secret Manager | 10.000 lần đọc đầu miễn phí, sau đó 0,03 USD mỗi 10.000 lần | Mỗi lần cấp break-glass thêm một version; huỷ version cũ để không bị tính phí |

Gắn label `project`, `cell`, `environment` (có sẵn trong module) vào báo cáo Cloud Billing để đo theo cách ở mục 3.