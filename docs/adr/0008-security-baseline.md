# ADR-0008: Baseline bảo mật

- Trạng thái: Chấp nhận (2026-12-28). Mục "Account khách" được [ADR-0017](0017-optimization-playbooks.md) thay thế một phần cho deployment bật chế độ `managed`.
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

> **Thay thế một phần bởi ADR-0017.** Hai dòng trên vẫn đúng nguyên văn cho role đọc và cho mọi deployment ở chế độ `off` hoặc `assisted` (`assisted` chỉ thêm quyền `Describe*`). Khi deployment bật `managed` và khách opt-in, khách tạo thêm một **trigger role** tin role remediation của cell. Role đó không thay đổi được tài nguyên; nó chỉ bắt đầu được các phiên bản automation mà khách đã ghim, và automation chạy bằng role của khách. Cell vẫn không giữ role nào có quyền ghi vào tài nguyên của khách, nhưng sản phẩm khi đó **không còn là chỉ đọc**: nó thay đổi hạ tầng gián tiếp. Câu "quyền vào account khách chỉ đọc" phải được hiểu theo phạm vi này trong hợp đồng và tài liệu bán hàng. Test `internal/archtest/templates_test.go` kiểm danh sách action của cả ba role.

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
- **Làm tiếp ở Giai đoạn 2:** WAF, access log của ALB, SSO, kiểm chứng chỉ DB. SPA do API phục vụ, không dùng CloudFront (ADR-0007).

## Bổ sung ở Giai đoạn 2

- **SSO (D8: OIDC trực tiếp):** authorization code + PKCE (S256) + nonce; state lưu dạng hash, dùng một lần, hết hạn sau 10 phút; ID token kiểm bằng issuer và client ID của tenant. Người dùng được liên kết theo `(issuer, sub)`, hoặc theo e-mail đã xác minh cho người được tạo trước; có thể giới hạn domain e-mail. Cấu hình SSO chỉ đổi được bằng lệnh vận hành (`migrate configure-sso`), có audit. SAML chưa có.
- **Phiên:** token 256 bit; DB chỉ lưu SHA-256; hết hạn khi không hoạt động (30 phút) và tuyệt đối (12 giờ); khoá người dùng hoặc thu hồi vai trò kết thúc mọi phiên của họ.
- **RBAC:** 6 vai trò theo `docs/requirements.md` §2, ma trận ở `internal/rbac`. API chỉ kiểm permission; route không khai báo permission thì không được dựng.
- **Maker-checker:** cấp hoặc thu hồi `tenant_admin` và `approver` thành yêu cầu duyệt; người tạo không thể duyệt (kiểm ở code và bằng `CHECK` trong DB); người duyệt yêu cầu vai trò phải có `users:manage`. Không ai tự đổi quyền của chính mình; tenant luôn còn ít nhất một `tenant_admin` hoạt động. Quản trị đầu tiên tạo bằng `migrate bootstrap-admin` (audit actor `operator`).
- **Audit (F19):** `ct.audit_events` chỉ ghi thêm (quyền chỉ `INSERT`/`SELECT` cho ứng dụng; trigger chặn `UPDATE`, `DELETE`, `TRUNCATE` cho mọi role). Trigger gán số thứ tự và `hash = sha256(prev_hash ‖ canonical)` theo tenant. `GET /api/v1/admin/audit/verify` tính lại toàn chuỗi bằng Go. Worker xuất phần mới mỗi giờ sang bucket Object Lock dạng JSON Lines kiểm được mà không cần DB; quyền của worker trên bucket chỉ là `PutObject`.
- **TLS tới DB:** `CT_*_DATABASE_TLS_CA=rds` kiểm chứng chỉ bằng bundle RDS nhúng trong binary và kiểm tên máy (verify-full).
- **WAF regional** trước ALB: AWS managed rules (IP reputation, common, known bad inputs, SQLi), giới hạn theo IP, log có che `cookie` và `authorization`. **ALB access log** vào bucket riêng (SSE-S3, vì ALB không hỗ trợ KMS).
- **Alarm:** đăng nhập lỗi, từ chối quyền, job chết, chuỗi audit hỏng, lệch đối soát, 5xx, task không khoẻ, CPU và dung lượng DB, pipeline lỗi, WAF chặn nhiều; gửi qua SNS mã hoá KMS. Dashboard theo cell.
- **Ngoài module cell:** CloudTrail data events, GuardDuty, Security Hub và AWS Backup copy sang account backup thuộc hạ tầng account (landing zone), không nằm trong module `cell`.

## Bổ sung ở Giai đoạn 3

- **Break-glass (F18):** lệnh `migrate breakglass-issue` cấp cho một người dùng mật khẩu ngẫu nhiên (Argon2id, 19 MiB, 2 lượt) và secret TOTP (RFC 6238, SHA-1, 6 số, cửa sổ ±1 bước, không dùng lại mã), có hạn tối đa 24 giờ. Ngoài `local`, thông tin được ghi vào secret `<path>/breakglass` trong Secrets Manager, không in ra log; role của `migrate` chỉ có `PutSecretValue` trên secret đó. Đăng nhập qua `POST /api/v1/auth/breakglass` (cần header CSRF); mọi lỗi đều trả 401 giống nhau; 5 lần sai khoá credential 15 phút; phiên break-glass tối đa 1 giờ. Mỗi lần cấp, dùng hoặc thu hồi đều ghi audit và log `alarm=breakglass_used`, có alarm riêng. Runbook: `docs/runbooks/breakglass.md`.
- **Maker-checker cho ngân sách:** loại yêu cầu `budget_version`. Chỉ người import được gửi duyệt; người duyệt cần `budgets:approve` (chỉ vai trò `approver`) và không được là người import. `tenant_admin` không duyệt ngân sách.
- **Kênh thông báo:** URL webhook và Teams phải khớp danh sách host do vận hành cho phép (`CT_NOTIFY_WEBHOOK_HOSTS`), kiểm khi tạo kênh và lại khi gửi; client không theo redirect. Cell không có host nào được phép thì chỉ gửi e-mail. Webhook ký HMAC-SHA256 trên `<timestamp>.<body>`; khoá ký chỉ hiện một lần. URL webhook bị che khi trả về API.
- **Import ngân sách:** file `.xlsx` < 960 KiB gửi thẳng tới API, đọc bằng `excelize` với giới hạn giải nén (32 MiB, XML 16 MiB), tối đa 5000 dòng. File gốc không được lưu (chỉ SHA-256 và các dòng đã kiểm), nên chưa cần đường upload qua S3 và GuardDuty Malware Protection của ADR-0003 §6.6.
- **Alarm mới:** `notification_failed`, `breakglass_used`.

## Bổ sung bởi ADR-0017

- **Role remediation:** role riêng của task kích hoạt automation (`<cell>-remediate`, hoặc `<cell>-r-<tenant>`), chỉ tạo khi `remediation.mode = "managed"`. Mọi role task khác bị `Deny sts:AssumeRole` trên `ct-remediation-trigger*`.
- **Quyền mới:** `actions:execute`, `remediation:manage`, `remediation:approve`, `remediation:stop`; chính sách `managed` qua maker-checker loại `execution_policy`.
- **Alarm mới:** `remediation_unknown`, `remediation_failed`, `remediation_kill_switch`.
- **Playbook sự cố mới:** kết quả execution không xác định, nghi lạm dụng trigger role (`docs/runbooks/security-incidents.md` mục 7 và 8).