# Runbook: bật đăng nhập một lần (OIDC) cho một tenant

Áp dụng cho Dedicated Cell và Customer-Hosted Cell. Quyết định D8: kết nối thẳng tới IdP của khách bằng OIDC (authorization code + PKCE + nonce). SAML chưa hỗ trợ.

## 1. Khách đăng ký ứng dụng ở IdP

| Thiết lập | Giá trị |
|---|---|
| Loại | Web application, OpenID Connect |
| Redirect URI | `https://<domain_name>/api/v1/auth/callback` (đúng biến `domain_name` của cell) |
| Scope | `openid email profile` |
| Grant | Authorization code (có PKCE) |
| Client secret | Có hoặc không (public client chỉ dùng PKCE) |
| Claim nhóm (tuỳ chọn) | Một claim chứa nhóm hoặc vai trò, ví dụ `groups` |

Khách gửi lại: **issuer URL**, **client ID**, và client secret qua kênh an toàn.

## 2. Lưu client secret

Lưu trong Secrets Manager của cell, tên bắt đầu bằng `/<prefix>/<cell>/<env>/oidc/` (task API chỉ đọc được các secret này):

```bash
aws secretsmanager create-secret --name /ct/<cell>/<env>/oidc/<tenant> \
  --kms-key-id alias/ct-<cell>-<env> --secret-string '<client-secret>'
```

Ở local, dùng biến môi trường: `env:CT_OIDC_SECRET_<TENANT>`.

## 3. Cấu hình tenant và quản trị đầu tiên

Chạy task `migrate` với lệnh ghi đè (hoặc `docker compose run --rm migrate …` ở local):

```bash
migrate configure-sso -tenant <tenant> -issuer https://<idp>/ -client-id <client-id> \
  -client-secret-ref aws-sm:<secret-arn> -domains example.com
migrate bootstrap-admin -tenant <tenant> -email admin@example.com -name "Admin"
```

- `-domains`: chỉ e-mail thuộc các domain này được liên kết. Để trống là không giới hạn.
- Người dùng được tạo trước (bằng `bootstrap-admin` hoặc màn Quản trị) được liên kết với `sub` của IdP ở lần đăng nhập đầu, theo e-mail đã xác minh.
- **Vai trò từ IdP (tuỳ chọn):** `-roles-claim groups -role-map cost-admins=tenant_admin,cost-analysts=finops_analyst`. Khi bật, vai trò được thay theo claim ở mỗi lần đăng nhập và người dùng chưa có được tạo tự động. Thành viên nhóm ở IdP khi đó thay cho maker-checker của ứng dụng đối với các vai trò đó; khách phải tự kiểm soát việc thêm người vào nhóm.

Mọi lệnh trên đều ghi audit với actor `operator`.

## 4. Kiểm tra

1. Mở `https://<domain_name>/`, bấm **Đăng nhập**.
2. Sau khi đăng nhập ở IdP, trang Tổng quan hiển thị e-mail và tenant.
3. Màn **Quản trị → Nhật ký audit** có sự kiện `auth.login` (thành công). Lần đăng nhập lỗi có `auth.login` với outcome `failure` hoặc `denied`, và alarm `login_failure` khi nhiều lỗi trong 5 phút.

## 5. Phiên

- Cookie `ct_session`: HttpOnly, Secure, SameSite=Lax. DB chỉ lưu SHA-256 của token.
- Hết hạn khi không hoạt động 30 phút (`CT_SESSION_IDLE_TIMEOUT`) và tuyệt đối sau 12 giờ (`CT_SESSION_MAX_AGE`).
- Khoá người dùng hoặc thu hồi vai trò sẽ kết thúc mọi phiên của người đó.
- Mọi request ghi bằng cookie phải có header `X-CT-Request: 1` (chống CSRF); SPA tự gửi.
