# Runbook: ticket vận hành

Phạm vi: ticket, SLA, checklist, theo dõi kết quả và rollback (Giai đoạn 6, F12, ADR-0013). Màn Ticket của SPA, hoặc API `/api/v1/tickets*`.

## 1. Vai trò

| Việc | Ai làm | Quyền |
|---|---|---|
| Tạo, giao, huỷ, đóng ticket | FinOps analyst, operations | `tickets:manage` |
| Bình luận, đổi trạng thái, đánh dấu checklist trên ticket được giao | Người được giao, kể cả owner ứng dụng | `tickets:respond` |
| Ghi rollback | Operations | `tickets:manage` + `actions:implement` |
| Đặt SLA | Quản trị tenant | `tickets:configure` |

## 2. Vòng đời

`open` → `in_progress` → `resolved` → `closed`. Từ `open` hoặc `in_progress` có thể chuyển `cancelled`; từ `resolved` có thể mở lại (`in_progress`).

- Ticket chỉ đóng được khi mọi mục checklist đã xong. Checklist mặc định theo loại ticket (hành động tối ưu, anomaly, chung); người tạo có thể thay bằng danh sách riêng (tối đa 20 mục).
- Ticket của một hành động tối ưu chỉ chuyển `resolved` sau khi hành động đã được ghi "Implemented" ở màn Tối ưu, kèm mã change ticket của khách.
- Bình luận đầu tiên của người khác người tạo được tính là phản hồi.

Gắn với quy trình của khách: hành động đã duyệt vẫn được bàn giao bằng CSV (màn Tối ưu). Ticket theo dõi việc triển khai và kết quả phía sản phẩm. Ticket không thay thế change ticket của khách.

## 3. SLA

Mặc định, tính theo giờ lịch (24/7), từ lúc tạo ticket:

| Mức | Phản hồi | Xử lý |
|---|---|---|
| P1 | 1 giờ | 8 giờ |
| P2 | 4 giờ | 24 giờ |
| P3 | 8 giờ | 72 giờ |
| P4 | 24 giờ | 168 giờ |

Đổi bằng `PUT /api/v1/admin/tickets/sla` với `{"targets": {"p1": {"response_hours": 1, "resolve_hours": 8}, ...}}`, đủ cả bốn mức. Mục tiêu mới chỉ áp dụng cho ticket tạo sau đó.

Worker kiểm SLA 5 phút một lần. Mỗi mục tiêu bị trễ được đánh dấu một lần và phát `ticket.sla_breached`: P1 ở mức `critical`, mức khác `warning`. Đăng ký loại sự kiện này cho kênh trực của đội vận hành.

## 4. Theo dõi kết quả (D+1, D+7, D+30)

Khi ticket của hành động chuyển `resolved`, hệ thống lên lịch ba lần kiểm. Mỗi lần kiểm ghi vào ticket:
- trạng thái của finding: Cost Optimization Hub còn đề xuất hay không;
- chi phí thực trung bình mỗi ngày của account và dịch vụ của tài nguyên, 14 ngày trước thay đổi so với từ ngày sau thay đổi tới lúc kiểm;
- tiết kiệm dự kiến mỗi ngày (tiết kiệm tháng ÷ 30) và tỷ lệ thực đạt.

Ở D+30, tỷ lệ dưới 50% phát `ticket.savings_check`. Lưu ý: số đo ở mức account và dịch vụ, nên workload khác của cùng dịch vụ cũng làm số thay đổi. Xem lại tài nguyên trước khi kết luận.

Khi hành động có plan của một playbook (ADR-0017), checklist của ticket lấy từ các bước của plan, và phép đo hẹp hơn: thêm Region và các `usage_type` mà playbook khai báo (ví dụ chỉ `EBS:VolumeUsage` của Region đó). Lần kiểm cũng ghi riêng chi phí phát sinh mỗi ngày của thay đổi (ví dụ lưu trữ snapshot), không trừ vào tiết kiệm. Số đo vẫn không tách được theo từng tài nguyên.

Mở lại ticket (`in_progress`) huỷ các lần kiểm còn lại; chuyển `resolved` lần nữa sẽ lên lịch lại từ đầu.

## 5. Rollback

Khi thay đổi đã bị đảo lại phía khách, bấm "Ghi nhận rollback" và nhập lý do. Hệ thống:
1. ghi hành động là `rolled_back`, và finding mở lại (`accepted`);
2. huỷ các lần kiểm còn lại;
3. chuyển ticket sang `rolled_back` và ghi audit `tickets.rolled_back`.

Nếu bước 1 xong nhưng bước 3 lỗi, bấm lại: lần sau sẽ bỏ qua bước 1 vì hành động đã ở trạng thái `rolled_back`.

Ở chế độ `managed`, rollback bằng automation là một execution loại `rollback` trên màn Tối ưu. Khi execution đó thành công, hệ thống tự làm cả ba bước trên; không cần bấm "Ghi nhận rollback". Rollback thất bại không đổi trạng thái của hành động hay ticket. Xem `docs/runbooks/optimization-playbooks.md`.
