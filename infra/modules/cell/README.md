# Module `cell`

Một cell là một bộ hạ tầng đầy đủ của Cost Telemetry. Module này dùng chung cho cả ba mô hình triển khai: Dedicated Cell, Pooled Cell và Customer-Hosted Cell (ADR-0001). Khác biệt giữa các mô hình nằm ở biến đầu vào, không nằm ở mã nguồn.

## Tài nguyên nền

| Thành phần | Baseline bảo mật |
|---|---|
| KMS CMK | Xoay vòng khoá tự động. CloudWatch Logs chỉ dùng được khoá cho log group của chính cell |
| Bucket `lake` | Chặn public access, `BucketOwnerEnforced`, versioning, SSE-KMS với bucket key, từ chối kết nối không TLS, lifecycle cho multipart dở và bản cũ |
| Bucket `audit` | Như bucket `lake`, cộng Object Lock: `GOVERNANCE` ở `dev`, `COMPLIANCE` ở `stg` và `prod` |
| ECR `backend` | Tag immutable, scan khi push, mã hoá bằng KMS CMK, lifecycle giữ N image gần nhất |
| CloudWatch Logs `app` | Mã hoá bằng KMS CMK, thời gian giữ cấu hình được |

Ở `stg` và `prod`, validation chặn `allow_destroy = true` và `audit_retention_days < 365`.

## Runtime

- Mạng (`network.tf`): dùng VPC có sẵn hoặc tạo mới; VPC endpoint cho S3, STS, ECR, CloudWatch Logs, Secrets Manager, Step Functions, Bedrock Runtime. Thiết kế này không cần NAT Gateway.
- RDS PostgreSQL Multi-AZ (`database.tf`): PITR ≥ 14 ngày, deletion protection, secret và xoay vòng.
- ECS cluster, task definition cho `api`, `worker`, `agent`, `ingest`, `migrate` (`compute.tf`); ALB HTTPS (`alb.tf`).
- Step Functions và EventBridge Scheduler cho pipeline (`pipeline.tf`).
- WAF regional trước ALB và access log của ALB (`edge.tf`).
- Alarm, SNS mã hoá KMS và dashboard của cell (`monitoring.tf`).
- EventBridge bus và e-mail qua SES (`notifications.tf`), bật theo biến.
- Trợ lý AI với Bedrock và guardrail (`ai.tf`), mặc định tắt.
- Federation cho nguồn Azure và Google Cloud (`federation.tf`), mặc định tắt: role ingest riêng cho từng tenant (`tenant_role`), quyền `sts:GetWebIdentityToken` chỉ cho audience `ct-src-*`, RS256, tối đa 300 giây; Step Functions truyền role của tenant cho mọi bước và có nhánh `CheckSource` khi `mode = "check"`.
- Optimization Playbooks (`remediation.tf`, ADR-0017), mặc định tắt. `assisted`: task ingest đọc thêm trạng thái tài nguyên qua role đọc của khách; không role nào của cell khởi chạy được gì ở tài khoản khách. `managed`: thêm role remediation (`<cell>-remediate`, hoặc `<cell>-r-<tenant>` cho từng tenant ở cell `pooled` hay cell dùng `tenant_role`), role duy nhất được assume trigger role `ct-remediation-trigger*` của khách. Step Functions có nhánh `Playbook` khi `mode = "playbook"`; chỉ thao tác `execute` chạy bằng role remediation. Mọi role task khác bị Deny `sts:AssumeRole` trên trigger role.

## Biến chính

| Biến | Ý nghĩa |
|---|---|
| `cell_id` | Định danh của cell, bắt buộc, không có giá trị mặc định |
| `environment` | `dev`, `stg` hoặc `prod` |
| `deployment_model` | `dedicated` (mặc định), `pooled`, `customer_hosted` |
| `audit_retention_days` | Thời gian khoá bản lưu audit, mặc định 1825 ngày. Cần khách hàng xác nhận |
| `allow_destroy` | Chỉ được bật ở `dev` |
| `federation` | `enabled`, `issuer` (issuer URL của outbound identity federation của tài khoản cell), `isolation` (`tenant_role` hoặc `shared`; cell `pooled` ngoài `dev` phải dùng `tenant_role`), `tenants` (mọi tenant của cell khi `tenant_role`). Xem `docs/runbooks/multicloud-sources.md` |
| `remediation` | `mode` (`off` mặc định, `assisted`, `managed`) và `tenants` (tenant đã opt-in Managed, khi cell có role theo tenant). Output `remediation_role_arns` là ARN khách đặt vào trust policy của trigger role. Xem `docs/runbooks/optimization-playbooks.md` |

Module không chứa account ID, Region hay tên miền. Root stack (`infra/stacks/cell`) truyền các giá trị này qua provider và biến.

## Kiểm thử

```sh
terraform init -backend=false
terraform test
```

Test dùng `mock_provider`, không cần AWS credentials và không tạo tài nguyên.
