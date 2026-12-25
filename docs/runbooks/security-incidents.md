# Playbook sự cố bảo mật

Mỗi playbook: dấu hiệu, việc làm ngay, điều tra, khôi phục. Mọi thao tác của người vận hành phải ghi ticket; thao tác qua lệnh `migrate` được audit với actor `operator`.

## Alarm của cell

| Alarm | Nguồn | Playbook |
|---|---|---|
| `login_failure` | Log API, ≥ 20 lỗi đăng nhập / 5 phút | §1 |
| `permission_denied` | Log API, ≥ 50 lần từ chối quyền / 5 phút | §1 |
| `audit_chain_broken` | Kiểm chuỗi audit thất bại | §3 |
| `job_dead` | Job hết số lần thử | Xem log của worker; không phải sự cố bảo mật trừ khi là `audit.export` |
| `waf_blocked` | WAF chặn ≥ 500 request / 5 phút | §1 |
| `reconciliation_out_of_tolerance` | Mart lệch Cost Explorer > 0,5% | Không phải sự cố bảo mật; kiểm export và ánh xạ FOCUS |

## 1. Đăng nhập bất thường hoặc dò quyền

- **Dấu hiệu:** alarm `login_failure`, `permission_denied` hoặc `waf_blocked`.
- **Làm ngay:**
  1. Xem log WAF (`aws-waf-logs-<cell>`) để biết IP nguồn và đường dẫn.
  2. Nếu tập trung vào một người dùng, khoá người đó (màn Quản trị hoặc API `lock`); mọi phiên của họ kết thúc ngay.
  3. Nếu là tấn công từ ngoài: hạ `waf_rate_limit_per_5min` hoặc thêm rule chặn IP.
- **Điều tra:** nhật ký audit (`auth.login` với outcome `failure` và `denied`), log API theo `request_id`.

## 2. Nghi rò dữ liệu giữa tenant

- **Làm ngay:**
  1. Chặn truy cập vào cell: thu hẹp `allowed_ingress_cidrs` hoặc đặt desired count của API về 0.
  2. Giữ nguyên log và snapshot DB; không sửa dữ liệu.
- **Điều tra:**
  - `migrate verify` (mọi bảng có `tenant_id` phải bật và ép RLS).
  - Tìm truy vấn không đi qua `db.InTenant` trong thay đổi gần nhất.
  - CloudTrail data events của bucket lake theo prefix `tenants/<id>/`.
- **Khôi phục:** sửa lỗi, thêm test cách ly cho đường dẫn bị lỗi, thông báo khách theo hợp đồng.

## 3. Chuỗi audit bị phá

- **Dấu hiệu:** `audit_chain_broken`, hoặc `GET /api/v1/admin/audit/verify` trả `valid: false` với `broken_at`.
- **Ý nghĩa:** có người sửa hoặc xoá sự kiện, bỏ qua trigger chỉ-ghi-thêm. Chỉ superuser DB (master RDS) làm được.
- **Làm ngay:**
  1. Xoay mật khẩu master RDS (Secrets Manager, rotate ngay).
  2. So các sự kiện từ `broken_at` với bản xuất JSON Lines trong bucket Object Lock: bản xuất không sửa được trong thời hạn giữ, nên là bản đúng.
- **Điều tra:** CloudTrail cho `GetSecretValue` của secret master; log PostgreSQL (`postgresql` log export của RDS) quanh thời điểm sự kiện `broken_at`.

## 4. Lộ ExternalId hoặc role của khách

- **Làm ngay:**
  1. Tạo nguồn mới với ExternalId mới (`ingest source add`), khách cập nhật trust policy của role.
  2. Tắt nguồn cũ.
- **Lý do mức độ thấp:** role của khách chỉ trust role ingest của đúng cell; ExternalId một mình không đủ để assume.

## 5. Lộ secret

- **Client secret OIDC:** khách tạo secret mới ở IdP; cập nhật secret trong Secrets Manager; không cần restart (API đọc secret ở mỗi lần đăng nhập).
- **Mật khẩu master RDS:** rotate trong Secrets Manager; chạy lại task `bootstrap` nếu cần.
- Ứng dụng không có mật khẩu DB khác (IAM database authentication).

## 6. Khoá KMS bị vô hiệu hoá hoặc lên lịch xoá

- **Dấu hiệu:** lỗi `KMS.DisabledException` ở RDS, S3, Logs.
- **Làm ngay:** `aws kms enable-key` hoặc `aws kms cancel-key-deletion` (thời gian chờ xoá: `kms_deletion_window_days`). Tìm người thực hiện qua CloudTrail.
