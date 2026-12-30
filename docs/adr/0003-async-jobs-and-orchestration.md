# ADR-0003: Job bất đồng bộ trên PostgreSQL; điều phối pipeline bằng Step Functions

- Trạng thái: Chấp nhận (2026-12-25)
- Ngày: 2026-12-24

## Bối cảnh

- Nhiều việc kéo dài từ vài giây tới vài phút: gọi Bedrock, phân tích finding, export, kiểm file import.
- Chạy những việc này trong process API sẽ chiếm tài nguyên phục vụ request, mất việc khi deploy và khó retry.
- Pipeline ingest theo tenant có nhiều bước. Các bước cần retry, timeout và lịch sử chạy, và chạy bằng container có kích thước khác nhau.
- Mô hình ưu tiên là Dedicated Cell và Customer-Hosted Cell, có thể đặt trong môi trường hạn chế Internet. Môi trường local phải chạy được mà không cần AWS.

Hàng đợi job nằm trong PostgreSQL, vì:

- Ít hơn một dịch vụ phải cấp quyền, mã hoá và mở VPC endpoint trong mỗi cell.
- Job được ghi trong cùng transaction với thay đổi nghiệp vụ, nên không mất job và không phát job cho thay đổi đã rollback.
- Local và integration test dùng đúng cơ chế production.
- Lưu lượng dự kiến của một cell (hàng nghìn job mỗi ngày) nằm xa giới hạn của cách làm này.

## Quyết định

1. **Hàng đợi job trên PostgreSQL**, do Go quản lý:
   - Bảng `ct.jobs` có `tenant_id` và RLS, `kind`, `payload jsonb`, `status`, `attempts`, `max_attempts`, `run_after`, `lease_until`, `last_error`.
   - Worker nhận job bằng `SELECT … FOR UPDATE SKIP LOCKED` kèm lease. Job quá lease được nhận lại.
   - Retry có backoff; quá `max_attempts` thì chuyển sang trạng thái `dead` và phát alarm.
   - Worker giới hạn số job chạy đồng thời theo cấu hình, truyền `context` có timeout cho từng job và dừng nhận job mới khi nhận SIGTERM.
   - Mọi handler phải idempotent, vì một job có thể chạy lại.
2. **Sự kiện nghiệp vụ** đi qua bảng outbox trong cùng transaction, rồi được phát lên EventBridge (at-least-once). Consumer xử lý idempotent theo `event_id`.
3. **Pipeline theo tenant** dùng một state machine Step Functions (Standard). State machine chạy các bước ingest → transform → dựng mart → phân tích → phát sự kiện, mỗi bước là một ECS task (`cmd/ingest` với subcommand tương ứng). Mỗi bước có retry và timeout; nhánh lỗi gửi SNS.
4. **Logic nằm trong Go**, không nằm trong state machine. State machine chỉ giữ thứ tự bước, retry, timeout và song song. Mỗi bước cũng chạy được bằng dòng lệnh, nên local dùng Docker Compose mà không cần Step Functions.
5. **Kích hoạt:** EventBridge Scheduler theo lịch của tenant, và sự kiện S3 khi file upload được chấp nhận.
6. **Không chạy chồng:** mỗi tenant chỉ có một lượt ghi tại một thời điểm, nhờ khoá có lease trong PostgreSQL.

## Hệ quả

- Không cần SQS và VPC endpoint của SQS trong cell.
- DB chịu thêm tải polling. Khoảng poll và kích thước batch phải có cấu hình. Khi tải tăng có thể dùng `LISTEN/NOTIFY` để giảm poll.
- Xem lại quyết định này và chuyển sang SQS khi gặp một trong hai điều kiện:
  - Số job vượt khoảng 50 job/giây kéo dài.
  - Polling chiếm hơn 10% CPU của DB.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Background task trong process API | Chiếm tài nguyên API, mất việc khi deploy, không retry |
| SQS + DLQ | Thêm một dịch vụ và một endpoint cho mỗi cell; enqueue không cùng transaction với nghiệp vụ. Giữ làm phương án khi lưu lượng lớn |
| Điều phối bằng code tự viết, không dùng Step Functions | Phải tự lo retry, timeout và lịch sử chạy của từng bước ECS |

## Ghi chú triển khai (Giai đoạn 1)

- `internal/jobs`: `Enqueue` chạy trong transaction nghiệp vụ của caller; `Runner` nhận job **theo từng tenant** trong `db.InTenant`, vì RLS không cho đọc job khi chưa có tenant. Một cell có ít tenant nên chi phí là một câu claim mỗi tenant mỗi lần poll. Pooled Cell với nhiều tenant cần xem lại (ví dụ một bảng chỉ mục không chứa payload).
- Lease được gia hạn mỗi một phần ba thời hạn; job hết lease được nhận lại; lần thử cuối hết lease thì chuyển `dead`. Retry backoff 10 s, 20 s, 40 s… tối đa 1 giờ. `jobs.Permanent` đánh dấu lỗi không nên thử lại.
- `dedupe_key` giữ tối đa một job đang chờ cho mỗi (kind, key); yêu cầu "lấy dữ liệu mới" dùng key `pipeline`.
- Job duy nhất của Giai đoạn 1 là `ingest.start`: worker gọi `StartExecution` của state machine; local thì `ingest work` chạy cả pipeline trong một process.
- Khoá "không chạy chồng" là lease tên `pipeline` trong `ct.tenant_leases`, giữ bởi run ID.
- State machine (`infra/modules/cell/pipeline.tf`): Collect → Transform → Mart → Reconcile, mỗi bước là một ECS task `ingest <bước>`; mọi lỗi đi vào `MarkFailed` (`ingest fail`) để đánh dấu run thất bại và trả lease.
- Outbox và EventBridge chưa làm; thuộc Giai đoạn 3 (thông báo).

## Ghi chú triển khai (Giai đoạn 3)

- **Outbox:** `internal/events.Emit` ghi `ct.outbox_events` trong transaction nghiệp vụ và xếp job `events.dispatch` (dedupe `dispatch`) trong cùng transaction. Worker còn xếp job này mỗi phút cho mỗi tenant, để bắt sự kiện phát ra khi một job dispatch đang chạy.
- **Dispatch:** mỗi lô tối đa 100 sự kiện, khoá bằng `FOR UPDATE SKIP LOCKED`. Với mỗi sự kiện, router của `internal/notify` tạo một delivery và một job `notify.deliver` cho mỗi kênh khớp loại sự kiện và mức độ. Nếu bật, lô được phát lên EventBridge bus của cell trước khi đánh dấu `dispatched_at`. Phát lại khi lỗi là at-least-once; bên nhận lọc trùng theo `id`.
- **Notifier chạy trong worker, không dùng Lambda.** Giai đoạn 3 dùng job `notify.deliver` trong `cmd/worker`, vì:
  - một runtime và một image cho mọi việc nền; không cần đóng gói và cấp mạng cho Lambda trong VPC;
  - retry, backoff và trạng thái `dead` dùng lại hàng đợi job; lịch sử gửi nằm trong `ct.notification_deliveries`, quản trị tenant xem được;
  - local và test chạy đúng đường production.
  EventBridge bus vẫn có, làm điểm tích hợp cho rule của khách (ITSM, account khác).
- **Retry của một lần gửi:** 8 lần, backoff 10 s → 1280 s, tổng khoảng 42 phút, nằm trong mục tiêu anomaly ≤ 1 giờ (NFR-FRS). Lần cuối thất bại thì delivery thành `failed` và log `alarm=notification_failed`.
- **Pipeline:** thêm bước `analyze` sau `reconcile` (Step Functions và `ingest analyze`). Bước này chạy anomaly rule, đọc AWS Cost Anomaly Detection và kiểm ngưỡng ngân sách; sự kiện được phát trong transaction ghi kết quả. Lượt chạy thất bại phát `ingest.run_failed`.
- **Job định kỳ mới:** `maintenance.cleanup` mỗi giờ: xoá phiên và login request hết hạn, chuyển yêu cầu duyệt quá hạn sang `expired`, xoá credential break-glass đã hết hạn, xoá sự kiện outbox đã phát quá 90 ngày.

## Bổ sung bởi ADR-0017

- Job mới trên cùng hàng đợi: `playbook.inspect`, `playbook.verify`, `playbook.execute`, `playbook.sweep`. Worker không vào account khách; nó khởi động state machine với `mode = "playbook"` (`op`, `id`), theo tiền lệ của `mode = "check"`.
- State machine thêm nhánh `Playbook`: `inspect` và `verify` chạy bằng role ingest, `execute` chạy bằng role remediation. Khi tính năng tắt, nhánh này kết thúc ở `PlaybookRefused` trước khi chạy task nào.
- Vòng lặp kiểm tra, khởi động, theo dõi và xác minh nằm trong Go (`internal/remediation.Engine`), không nằm trong định nghĩa state machine. Không thêm workflow engine hay service chạy thường trực.
