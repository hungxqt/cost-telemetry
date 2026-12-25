# Runbook: đăng nhập khẩn cấp (break-glass)

Dùng khi IdP của khách không hoạt động hoặc cấu hình SSO hỏng, và cần một người vào ứng dụng ngay (ADR-0008, F18). Mỗi bước đều để lại audit và kích alarm `breakglass_used`.

## 1. Điều kiện

- Có yêu cầu bằng văn bản (ticket sự cố) từ người có thẩm quyền của khách. Ghi số ticket.
- Người nhận credential là người được nêu trong ticket.
- Thời hạn ngắn nhất đủ dùng; tối đa 24 giờ, mặc định 4 giờ.

## 2. Cấp credential

Chạy task `migrate` một lần (cùng task definition với `migrate up`, đổi command):

```text
migrate breakglass-issue -tenant <tenant-id> -email <breakglass-address> -roles tenant_admin -hours 4 \
  -secret-arn <arn-of-<path>/breakglass>
```

- Lệnh tạo (hoặc dùng lại) người dùng có e-mail đó, cấp vai trò không qua duyệt, sinh mật khẩu ngẫu nhiên và secret TOTP.
- Ngoài `local`, credential chỉ được ghi vào secret `<path>/breakglass` (Terraform output của secret, KMS của cell). Lệnh từ chối chạy nếu thiếu `-secret-arn`, để credential không bao giờ vào log.
- Người được giao đọc secret bằng IAM của chính mình (CloudTrail ghi lại), thêm `totp_uri` vào ứng dụng TOTP, rồi xoá bản sao tạm.

Nên dùng một địa chỉ riêng cho break-glass, không dùng tài khoản SSO thật của ai, để thu hồi không ảnh hưởng người khác.

## 3. Đăng nhập

Mở `https://<cell-host-name>/#/breakglass`, nhập e-mail, mật khẩu và mã TOTP 6 số.

- Mọi lỗi đều trả cùng một thông báo. 5 lần sai khoá credential 15 phút.
- Phiên kéo dài tối đa 1 giờ (hoặc tới khi credential hết hạn, nếu sớm hơn). Mã TOTP đã dùng không dùng lại được.

## 4. Kết thúc

```text
migrate breakglass-revoke -tenant <tenant-id> -email <breakglass-address>
```

- Lệnh xoá credential và kết thúc mọi phiên của người dùng đó.
- Thu hồi vai trò đã cấp trên màn Quản trị (thu hồi `tenant_admin` cần người thứ hai duyệt), hoặc khoá người dùng.
- Ghi số ticket, thời gian dùng và các thao tác vào báo cáo sự cố. Xem lại audit với tiền tố `auth.breakglass` và các sự kiện của người dùng đó.
- Đặt lại giá trị secret `<path>/breakglass` thành rỗng.

## 5. Khi alarm `breakglass_used` báo mà không có ticket

Xử lý như sự cố bảo mật (`docs/runbooks/security-incidents.md`): chạy `breakglass-revoke` ngay, khoá người dùng, xem CloudTrail của secret và audit của tenant.
