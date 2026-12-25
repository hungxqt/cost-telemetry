# ADR-0008: Baseline bảo mật

- Trạng thái: Đề xuất
- Ngày: 2026-12-24

## Bối cảnh

- Sản phẩm đọc dữ liệu billing và inventory của khách tuân thủ, trong đó có ngân hàng, và lưu các quyết định duyệt làm bằng chứng kiểm toán.
- Baseline áp dụng cho mọi cell ở `stg` và `prod`. Ở `dev`, ngoại lệ phải được khai báo bằng biến IaC và có kiểm tra.
- Dedicated Cell và Customer-Hosted Cell có thể nằm trong mạng hạn chế Internet.

## Quyết định

### Biên và danh tính

- HTTPS bắt buộc (ACM), TLS 1.2 trở lên, HSTS. WAF với AWS managed rules, rate-based rule và log.
- SSO theo tenant (OIDC hoặc SAML). Mật khẩu cục bộ chỉ cho tài khoản break-glass có MFA; mỗi lần dùng đều ghi audit.
- Phiên: token ngẫu nhiên, DB chỉ lưu hash; cookie HttpOnly, Secure, SameSite=Lax; có hết hạn tuyệt đối và hết hạn khi không hoạt động.
- RBAC kiểm tại một middleware, **mặc định từ chối**. Route không khai báo quyền thì handler không được dựng. Test bắt route và hợp đồng OpenAPI phải khớp nhau, kể cả quyền (`x-ct-permission`). Thao tác duyệt dùng maker-checker.

### Dữ liệu

- KMS CMK riêng cho mỗi cell, dùng cho S3, RDS, Secrets Manager, CloudWatch Logs, SNS, ECR.
- TLS tới DB (`rds.force_ssl`). Bucket policy từ chối kết nối không TLS và chặn public access.
- Secret nằm trong Secrets Manager và có xoay vòng. ECS đưa secret vào biến môi trường riêng (ví dụ `CT_DATABASE_PASSWORD`), không đưa vào URL.
- **Audit:** bảng chỉ ghi thêm (trigger chặn UPDATE và DELETE), hash chain theo tenant. Xuất hằng ngày sang bucket S3 Object Lock: `COMPLIANCE` ở `stg`/`prod`, `GOVERNANCE` ở `dev`. Thời hạn giữ chờ khách xác nhận (NFR-AUD).
- **Backup:** RDS PITR ≥ 14 ngày, deletion protection, final snapshot. AWS Backup copy sang account backup, có Vault Lock. Diễn tập restore mỗi quý.
- **Số tài chính:** không dùng số thực nhị phân (ADR-0011).

### Runtime và mạng

- Binary Go build với `CGO_ENABLED=0`, chạy trên `distroless/static` non-root. Ngoại lệ duy nhất là `cmd/ingest` nếu dùng DuckDB: `distroless/cc`.
- Root filesystem chỉ đọc. Image được ký và scan. Không dùng ECS Exec ở `stg` và `prod`.
- Task ứng dụng dùng role DB `ct_app_rw` (chỉ DML). Role owner chỉ dành cho job migrate.
- Subnet private. VPC endpoint cho mọi dịch vụ AWS dùng tới, nên không cần NAT Gateway cho chức năng chính. Security group tham chiếu lẫn nhau, egress giới hạn theo endpoint.
- Không có đường vào DB từ máy người. Truy vấn khi điều tra sự cố dùng IAM DB auth qua Session Manager và được ghi log.
- Runtime không gửi telemetry ra ngoài AWS account của cell.

### Account khách

- Role chỉ đọc. Trust policy có `sts:ExternalId` riêng cho mỗi nguồn (ít nhất 32 ký tự ngẫu nhiên) và `aws:PrincipalArn` của role ingest của cell. Session tối đa 1 giờ.
- Template cho khách nằm trong repo, có test kiểm danh sách action không chứa action ghi.

### Phát hiện và ứng phó

- CloudTrail (gồm data events của bucket lake), GuardDuty (S3, Malware Protection cho uploads, ECS runtime), Security Hub, IAM Access Analyzer.
- Alarm khi: lỗi đăng nhập bất thường, 403 tăng đột biến, dùng break-glass, thay đổi IAM, KMS hoặc bucket policy.
- Playbook cho: lộ ExternalId, nghi rò dữ liệu giữa tenant, khoá KMS bị vô hiệu hoá, secret bị lộ.

### Chuỗi cung ứng

- Action CI pin theo commit SHA. `GITHUB_TOKEN` chỉ có quyền tối thiểu. AWS dùng OIDC, tách role plan và deploy (ADR-0010).
- Cổng chặn trong CI:
  - lint và `govulncheck`;
  - `npm audit`;
  - Trivy cho lỗ hổng, secret và misconfig;
  - `terraform test`;
  - kiểm denylist.
- Dependabot cập nhật Go, npm, GitHub Actions, Terraform và Docker hằng tuần.

## Đã có ở Giai đoạn 0

| Kiểm soát | Vị trí |
|---|---|
| RBAC mặc định từ chối, route phải khai báo quyền | `internal/httpapi` |
| Header bảo mật, giới hạn kích thước body, request ID, recover panic, timeout HTTP | `internal/httpapi`, `internal/platform/httpserver` |
| RLS, role DML/DDL, kiểm RLS sau migrate | `internal/db` |
| Chính sách data residency của AI | `internal/assistant/policy.go` |
| Chặn số thực nhị phân và import sai module | `internal/archtest` |
| KMS, S3 (BPA, SSE-KMS, TLS-only, Object Lock), ECR immutable, log mã hoá | `infra/modules/cell` |
| OIDC, tách role plan/deploy, chặn đọc dữ liệu ở role plan | `infra/modules/github-oidc` |
| Image distroless non-root | `build/docker/backend.Dockerfile` |

## Hệ quả

- Chi phí cố định của mỗi cell tăng (WAF, KMS, endpoint, Multi-AZ). Phần này phải được tính vào mô hình giá.
- Ngoại lệ ở `dev` phải khai báo tường minh. IaC test fail nếu `stg` hoặc `prod` có ngoại lệ.

## Bổ sung ở Giai đoạn 1

- **Không có mật khẩu ứng dụng cho DB:** `ct_owner` và `ct_app` dùng IAM database authentication (`CT_*_DATABASE_IAM_AUTH=true`, token mới cho mỗi kết nối). Mật khẩu master do RDS quản lý trong Secrets Manager và chỉ task `bootstrap` đọc được.
- **TLS tới DB:** `rds.force_ssl=1` và `sslmode=require`. Kiểm chứng chỉ (`verify-full` với CA bundle của RDS trong image) để sang Giai đoạn 2.
- **ECS:** ECS Exec tắt; root filesystem chỉ đọc; image ghim theo digest (biến Terraform có validation); mỗi service có task role riêng và quyền tối thiểu.
- **Quyền của task ingest:** đọc/ghi `tenants/*` trong lake bucket, assume **chỉ** các role khách có prefix `ct-cost-read*`; role khách chỉ trust đúng role ingest của cell kèm ExternalId; bucket của export phải thuộc account của role khách (`ExpectedBucketOwner`).
- **Mạng:** subnet DB không có route ra ngoài; ALB internal mặc định, chỉ HTTPS (TLS 1.3 policy); VPC Flow Logs vào log group mã hoá KMS; `egress = "none"` không có Internet gateway cho task, chỉ VPC endpoint.
- **API:** chế độ `CT_AUTH_MODE=local` (một principal cố định để phát triển) bị cấu hình từ chối ngoài `CT_ENVIRONMENT=local`. Mặc định `none` từ chối mọi route không public.
- **Còn thiếu (Giai đoạn 2):** WAF, access log của ALB, CloudFront cho SPA, SSO, kiểm chứng chỉ DB.
