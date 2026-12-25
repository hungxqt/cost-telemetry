# Báo cáo Giai đoạn 2: bảo mật, danh tính, đóng gói cell

Ngày: 2026-12-25. Phạm vi theo `docs/roadmap.md`, Giai đoạn 2. Quyết định D8: OIDC trực tiếp.

## 1. Tóm tắt

Phần code của Giai đoạn 2 đã xong và được kiểm ở local và CI. Ba tiêu chí hoàn thành cần AWS, nên **chưa đo**:

| Tiêu chí | Trạng thái |
|---|---|
| Baseline ADR-0008 đạt ở `stg` | Kiểm soát trong code và Terraform đã có (mục 2), kiểm bằng test và mock. Cần dựng `stg` |
| Restore đạt RTO/RPO | Runbook `docs/runbooks/restore.md`. Chưa diễn tập |
| Cài thử trong một account bị khoá Internet | Runbook `docs/runbooks/customer-hosted-install.md`; profile `egress = "none"` có test Terraform. Chưa diễn tập |

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00003`: `tenant_sso`, `users`, `user_roles`, `sessions`, `login_requests`, `approval_requests`, `audit_events` (trigger chuỗi hash và chỉ-ghi-thêm), `audit_exports`; mọi bảng có RLS ép buộc | `internal/db/migrations` |
| SSO OIDC | Authorization code + PKCE + nonce; state một lần; kiểm ID token; liên kết người dùng theo `(issuer, sub)` hoặc e-mail đã xác minh; giới hạn domain; vai trò từ claim của IdP (tuỳ chọn) | `internal/oidcauth`, `internal/identity` |
| Phiên | Cookie HttpOnly/Secure/SameSite=Lax, token chỉ lưu hash, hết hạn khi không hoạt động và tuyệt đối, chống CSRF bằng header | `internal/identity`, `internal/httpapi/auth.go` |
| RBAC | 6 vai trò, 10 permission; API chỉ kiểm permission | `internal/rbac` |
| Maker-checker | Cấp/thu hồi `tenant_admin` và `approver` cần người thứ hai; không tự duyệt (code và `CHECK` trong DB); không tự đổi quyền; luôn còn một quản trị | `internal/identity/users.go` |
| Audit | Hash chain theo tenant; kiểm lại bằng Go; xuất JSON Lines mỗi giờ sang bucket Object Lock; API xem và kiểm chuỗi | `internal/audit`, `cmd/worker` |
| API | `auth/login`, `auth/callback`, `auth/logout`, `admin/users` (+ roles, lock, unlock), `approvals` (+ decision), `admin/audit` (+ verify) | `internal/httpapi/admin.go`, OpenAPI 0.3.0 |
| Lệnh vận hành | `migrate configure-sso`, `migrate bootstrap-admin` | `cmd/migrate` |
| SPA | Đăng nhập/đăng xuất; màn Quản trị (người dùng, yêu cầu duyệt, nhật ký audit, kiểm chuỗi); API phục vụ SPA với CSP riêng | `web/src`, `internal/httpapi/spa.go`, `web/embed.go` |
| TLS tới DB | Bundle CA của RDS nhúng trong binary, kiểm chứng chỉ và tên máy | `internal/db/rdsca` |
| Edge | WAF regional (managed rules, giới hạn theo IP, log che cookie và authorization); access log của ALB | `infra/modules/cell/edge.tf` |
| Giám sát | 5 alarm từ log (đăng nhập lỗi, từ chối quyền, job chết, chuỗi audit hỏng, lệch đối soát) và 6 alarm từ metric; SNS mã hoá; dashboard | `infra/modules/cell/monitoring.tf` |
| Đóng gói | Image backend có SPA; Customer-Hosted không cần CloudFront; hướng dẫn sao chép image theo digest | `build/docker/backend.Dockerfile`, `docs/runbooks` |
| Runbook | SSO, diễn tập restore, cài Customer-Hosted, playbook sự cố | `docs/runbooks` |

## 3. Kiểm thử

| Kiểm thử | Nội dung |
|---|---|
| Integration OIDC (IdP giả ký RS256, kiểm PKCE) | Liên kết người dùng có sẵn; phiên không dùng được ở tenant khác; state dùng lại, nonce giả, người lạ, domain lạ đều bị từ chối; maker-checker (không tự duyệt, approver không có `users:manage` không duyệt được đổi vai trò, không duyệt hai lần); khoá người dùng làm phiên mất hiệu lực và chặn đăng nhập; vai trò từ claim tạo người dùng và đổi theo nhóm |
| Integration audit | Chuỗi riêng mỗi tenant; app và owner không sửa được sự kiện; bản xuất tự kiểm được không cần DB; xuất tăng dần; superuser tắt trigger để sửa một sự kiện thì bị phát hiện đúng vị trí |
| Unit API | Cookie: thiếu, giả, thiếu quyền; CSRF; tạo người dùng; cấp vai trò đặc quyền trả 202; tự đổi quyền; khoá quản trị cuối; tự duyệt; ký tự đại diện trong bộ lọc audit; đăng xuất xoá cookie; redirect đăng nhập và cookie an toàn; SPA (cache, route của client, file thiếu, không phục vụ dưới `/api/`) |
| Web | Nút đăng nhập; màn Quản trị gửi header CSRF; kiểm chuỗi |
| Terraform | WAF gắn với ALB và che header nhạy cảm; access log bật; API dùng OIDC ở đúng domain; task kiểm chứng chỉ DB; đủ alarm |

Kết quả chạy cụ thể ở mục 6.

## 4. Quyết định đã áp dụng

| Quyết định | Ghi chú |
|---|---|
| D8: OIDC trực tiếp | SAML để sau; Cognito chỉ khi cần tài khoản cục bộ có MFA |
| API phục vụ SPA, chưa dùng CloudFront | ADR-0007, điều chỉnh Giai đoạn 2 |
| Cấu hình SSO chỉ qua lệnh vận hành | Đổi IdP có thể mở cửa cho người ngoài, nên không đưa vào API |
| Vai trò từ claim của IdP thay maker-checker cho các vai trò đó | Chỉ khi khách bật `-roles-claim`; ghi rõ trong runbook SSO |
| Xuất audit mỗi giờ, không tự ghi sự kiện "đã xuất" | Ghi trong `audit_exports`; tránh mỗi lần xuất để lại một sự kiện mới |

## 5. Còn tồn tại

| Vấn đề | Hướng xử lý |
|---|---|
| Chưa chạy trên AWS: WAF, alarm, IAM, IAM DB auth, TLS verify-full với RDS thật | Dựng `stg` khi có account |
| Chế độ `local` không có người dùng thật, nên không thao tác quản trị được ở local | Kiểm bằng integration test; hoặc chạy API với `CT_AUTH_MODE=oidc` và một IdP thử |
| SAML | Khi khách yêu cầu |
| Đăng nhập break-glass bằng mật khẩu + MFA (ADR-0008) | Chưa làm; vận hành dùng lệnh `migrate` có audit |
| CloudTrail data events, GuardDuty, Security Hub, AWS Backup sang account backup | Thuộc landing zone của account, không thuộc module cell |
| Xoá phiên và login request hết hạn | Login request được dọn khi tạo request mới; bảng phiên cần job dọn định kỳ (Giai đoạn 3) |
| Bundle CA của RDS cần cập nhật khi AWS đổi CA | Test ghim SHA-256; ghi nguồn trong `internal/db/rdsca` |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit của giai đoạn này.

| Kiểm tra | Kết quả |
|---|---|
| `go vet` (thường và tag `integration`) | Không lỗi |
| Unit test Go | 18 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | `db`, `db/rdsca`, `jobs`, `audit`, `oidcauth` đạt. `pipeline` bỏ qua trên Windows vì cần CGO, chạy ở CI và trong target `test` của `ingest.Dockerfile` |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO |
| Web | lint, typecheck, 10 test, build đạt |
| Terraform | Module `cell` 9/9, `customer-read-role` 3/3, `github-oidc` 3/3, `state-backend` 1/1; mọi stack `validate` đạt |
| Trivy `fs` và `config` (HIGH, CRITICAL) | 0 lỗ hổng, 0 secret, 0 cấu hình sai |
| actionlint, denylist, `sqlc diff` | Đạt |
| Image backend có SPA | Build đạt. `GET /` trả 200 với CSP của SPA và `no-cache`; file trong `/assets/` có `immutable`; `/explorer` trả `index.html`; `/api/v1/nope` trả 404; tạo người dùng ở chế độ `local` trả 403 `user_required` |
| Migration trên Compose | `00003_identity_audit.sql` áp dụng trên dữ liệu mẫu 13 tháng, schema version 3 |
