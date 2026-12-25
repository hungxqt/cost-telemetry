# Runbook: kênh thông báo và EventBridge

Phạm vi: cấu hình gửi thông báo của một cell (Giai đoạn 3, F16) và xử lý khi thông báo không tới.

## 1. Cách hoạt động

1. Một thay đổi nghiệp vụ (anomaly mới, vượt ngưỡng ngân sách, yêu cầu duyệt…) ghi sự kiện vào `ct.outbox_events` trong cùng transaction.
2. Worker chạy job `events.dispatch`. Với mỗi kênh của tenant khớp loại sự kiện và mức độ, job tạo một dòng `ct.notification_deliveries` và một job `notify.deliver`.
3. `notify.deliver` gửi e-mail, webhook hoặc Teams. Lỗi tạm thời được thử lại tối đa 8 lần trong khoảng 42 phút. Lần cuối thất bại thì delivery thành `failed` và alarm `notification_failed` báo.
4. Nếu `event_bus_enabled = true`, mọi sự kiện cũng được phát lên bus `<cell>-events` (source `cost-telemetry`, detail-type là loại sự kiện).

Loại sự kiện: `anomaly.detected`, `budget.threshold_crossed`, `budget.version_approved`, `approval.requested`, `approval.decided`, `ingest.run_failed`, `notification.test`.

## 2. Cấu hình của vận hành (Terraform, biến `notifications` của stack)

| Mục đích | Thiết lập |
|---|---|
| E-mail qua SES | `email_transport = "ses"`, `email_from`, `ses_identity_arn` (domain hoặc địa chỉ đã verify trong SES, cùng Region). SES phải ra khỏi sandbox nếu gửi cho địa chỉ chưa verify. Không có NAT: module tạo endpoint `email` |
| E-mail qua relay của khách | `email_transport = "smtp"`, `smtp_address = "<relay-host>:587"`, `smtp_cidrs = ["<relay-cidr>"]`; nếu relay cần đăng nhập: `smtp_username` và `smtp_password_secret_arn` (secret dạng chuỗi). Relay phải có STARTTLS, hoặc TLS trực tiếp ở cổng 465 |
| Webhook, Teams | `webhook_hosts = ["<host>", "*.<suffix>"]`. Không có host nào thì quản trị tenant chỉ tạo được kênh e-mail. Cell không có NAT cần một đường ra cho các host này (proxy qua `HTTPS_PROXY`, hoặc endpoint riêng của khách) |
| Tắt bus | `event_bus_enabled = false` |

Webhook của Microsoft Teams: tạo workflow "When a Teams webhook request is received" trong kênh Teams, rồi thêm host của URL workflow vào `webhook_hosts`.

## 3. Cấu hình của quản trị tenant (màn Quản trị → Kênh thông báo)

- Kênh `email`: danh sách tối đa 20 địa chỉ. Một ITSM nhận ticket qua e-mail cũng dùng loại này.
- Kênh `webhook`: URL https. Khoá ký chỉ hiện một lần khi tạo. Phía nhận kiểm:
  - `X-CT-Signature = "sha256=" + hex(HMAC-SHA256(khoá, X-CT-Timestamp + "." + body))`;
  - `X-CT-Timestamp` không cũ hơn 5 phút;
  - lọc trùng theo `X-CT-Event-Id`, vì một sự kiện có thể tới hơn một lần.
- Kênh `teams`: URL workflow; nhận Adaptive Card.
- Mỗi kênh chọn loại sự kiện (trống là tất cả), mức độ tối thiểu và ngôn ngữ (vi, en). Nút "Gửi thử" phát một `notification.test` chỉ cho kênh đó.

## 4. Thông báo không tới

1. Màn Quản trị → "Lần gửi gần đây": xem `status`, `attempts`, `last_error`.
2. `pending` với nhiều lần thử: đích trả 5xx, 429 hoặc không kết nối được. Kiểm đường mạng (security group, proxy) và trạng thái của đích.
3. `failed` ngay lần đầu: lỗi cố định, ví dụ 4xx, host không còn trong `webhook_hosts`, hoặc kênh đã tắt. Sửa kênh rồi gửi thử.
4. Không có dòng delivery nào: sự kiện chưa được dispatch, hoặc không kênh nào khớp. Kiểm log worker (`events dispatched`) và bộ lọc loại sự kiện, mức độ của kênh.
5. E-mail SES: kiểm `MessageRejected` trong `last_error` (identity chưa verify, sandbox) và số liệu gửi của SES.

## 5. Tích hợp qua EventBridge

Rule trên bus `<cell>-events` có thể chuyển sự kiện tới API destination, SQS hoặc bus của account khác. Ví dụ pattern:

```json
{ "source": ["cost-telemetry"], "detail-type": ["anomaly.detected"], "detail": { "severity": ["critical"] } }
```

`detail` là phong bì sự kiện (`id`, `type`, `tenant_id`, `severity`, `occurred_at`, `data`), giống body của webhook.
