# ADR-0013: Báo cáo, khoá kỳ chargeback và ticket

- Trạng thái: Chấp nhận (D12, 2026-12-26; Giai đoạn 6)
- Ngày: 2026-12-26

## Bối cảnh

- F13 yêu cầu đối soát hoá đơn, khoá kỳ, adjustment và restatement có version, và xuất journal. Tiêu chí của Giai đoạn 6: khoá kỳ và restatement tái tạo đúng số của mọi version.
- F15 yêu cầu báo cáo định kỳ, export Excel và PDF, và gói bằng chứng.
- F12 yêu cầu vòng đời ticket, SLA theo mức, checklist trước khi đóng, theo dõi kết quả sau D+1/D+7/D+30, và rollback.
- Backend chỉ dùng Go (ADR-0009). Báo cáo và journal có tiếng Việt.

## Quyết định

### PDF (D12)

1. PDF được sinh bằng `github.com/johnfercher/maroto/v2` (MIT), thuần Go, trong worker.
2. Font Noto Sans Regular và Bold (SIL Open Font License 1.1) được nhúng vào binary (`internal/report/fonts`) để hiển thị tiếng Việt.
3. Excel dùng `excelize`, như import ngân sách.

### Báo cáo

4. Hai loại báo cáo:
   - `monthly`: chi phí của kỳ (thực, hoá đơn, kỳ trước), theo dịch vụ, theo account, ngân sách, anomaly, tiết kiệm tiềm năng, và chargeback nếu kỳ đã khoá;
   - `chargeback`: bảng chargeback của một version đã duyệt.
5. Mỗi báo cáo có ba file: `report.xlsx`, `report.pdf` và `evidence.zip`. Gói bằng chứng chứa hai file trên, các dòng và journal của version (nếu có), và `manifest.json`. Manifest ghi SHA-256 của từng file, run của dữ liệu nguồn, mã băm của version, và đầu chuỗi audit lúc tạo.
6. File được lưu trong PostgreSQL (`ct.report_files`, tối đa 50 MiB mỗi file) cùng SHA-256. Audit `reports.generated` ghi các hash đó vào hash chain. Không cần quyền S3 hay presigned URL mới, và file đi theo backup của RDS.
7. Báo cáo được sinh bằng job `report.generate` (tối đa 3 lần thử). Lịch tháng là setting `reports.monthly` của tenant. Job `report.schedule` chạy mỗi giờ; từ ngày đã đặt, job tạo báo cáo của tháng trước, mỗi kỳ một lần (unique index). Khi xong, hệ thống phát `report.ready`.

### Chargeback và khoá kỳ

8. Chi phí được phân bổ theo **một chiều** do tenant chọn (setting `chargeback.dimension`): `sub_account_id` (mặc định) hoặc `tag:<key>`. Giá trị được ánh xạ tới cost center qua bảng ánh xạ, hoặc khớp thẳng với mã cost center. Phần còn lại là "chưa phân bổ" (`cost_center_id` rỗng).
9. Số chargeback là `effective_cost` (chi phí sau chiết khấu, đã phân bổ cam kết). `billed_cost` được giữ kèm để đối soát.
10. **Khoá kỳ** (`close`) và **restatement** đều tạo một version mới:
    - version lưu các dòng (cost center × account × dịch vụ × tiền tệ, cùng các adjustment), tên và tài khoản GL của cost center tại thời điểm đó, run nguồn, kết quả đối soát và tổng;
    - mã băm SHA-256 của các dòng ở dạng chuẩn được lưu cùng version;
    - role ứng dụng chỉ có `SELECT, INSERT` trên `ct.period_version_lines`, nên không sửa được dòng đã lưu;
    - mỗi lần đọc, hệ thống tính lại mã băm (`verified`); journal chỉ xuất khi khớp.
11. Mỗi version cần maker-checker: analyst gửi, `approver` khác người gửi duyệt (loại duyệt `period_version`). Mỗi kỳ chỉ có một version chờ duyệt. Khi được duyệt, kỳ chuyển sang `locked` với `current_version` mới, và hệ thống phát `chargeback.period_locked` hoặc `chargeback.period_restated`.
12. **Đối soát** khi khoá: với mỗi nguồn và tiền tệ, hoá đơn do Finance nhập quyết định (lệch tối đa 0,5%). Khi chưa có hoá đơn, kết quả đối soát với Cost Explorer của pipeline quyết định. Kỳ không khớp chỉ khoá được khi có lý do override (ít nhất 10 ký tự); lý do được lưu trong version và hiện trong yêu cầu duyệt.
13. **Adjustment** được ghi theo kỳ và cost center, có lý do. Adjustment nằm trong mọi version được yêu cầu sau khi ghi. Khi một version đã dùng một adjustment, adjustment đó không xoá được; muốn huỷ thì ghi một adjustment ngược dấu.
14. **Drift:** sau khi khoá, dữ liệu muộn có thể đổi mart. Màn chargeback so tổng hiện tại với version đang hiệu lực; muốn cập nhật thì làm restatement.
15. **Journal** CSV tổng hợp theo cost center và tiền tệ, làm tròn 2 chữ số theo phương pháp phần dư lớn nhất, để tổng các dòng bằng tổng đã làm tròn. Journal chênh lệch (`delta=true`) là version trừ version đã duyệt liền trước. Journal chỉ phụ thuộc dữ liệu của version, nên mỗi lần xuất ra cùng một file.

### Ticket

16. Ticket có loại `general`, `action` (một hành động tối ưu đã duyệt) hoặc `anomaly`. Mỗi hành động chỉ có một ticket đang mở.
17. **SLA** theo giờ lịch (24/7), đặt bằng setting `tickets.sla` của tenant. Mặc định: P1 1 giờ phản hồi / 8 giờ xử lý; P2 4/24; P3 8/72; P4 24/168. Job `ticket.sla` chạy 5 phút một lần, đánh dấu quá hạn và phát `ticket.sla_breached` một lần cho mỗi mục tiêu (P1 ở mức `critical`).
18. **Vòng đời:** `open` → `in_progress` → `resolved` → `closed`; `cancelled` và `rolled_back` là trạng thái cuối.
    - Ticket chỉ đóng được khi checklist đã xong hết.
    - Ticket của hành động chỉ chuyển `resolved` khi hành động đã được ghi `implemented` ở màn Tối ưu.
    - Người được giao (quyền `tickets:respond`) làm việc trên ticket của mình, nhưng không huỷ hay đóng ticket.
19. **Theo dõi kết quả:** khi ticket của hành động chuyển `resolved`, hệ thống lên lịch kiểm D+1, D+7 và D+30 (job `ticket.followup`, mỗi giờ). Mỗi lần kiểm ghi:
    - trạng thái finding của Cost Optimization Hub;
    - chi phí trung bình mỗi ngày của account và dịch vụ của tài nguyên, 14 ngày trước thay đổi so với sau thay đổi;
    - so với tiết kiệm dự kiến (tiết kiệm tháng ÷ 30).
    Ở D+30, nếu thực đạt dưới 50% dự kiến, hệ thống phát `ticket.savings_check`.
20. **Rollback** cần cả `tickets:manage` và `actions:implement`. Hành động được ghi `rolled_back` (finding mở lại), các lần kiểm còn lại bị huỷ, và ticket kết thúc ở `rolled_back`.

## Hệ quả

- Không thêm runtime hay dịch vụ AWS. Binary `backend` lớn thêm khoảng 1,3 MB vì font.
- Phép so sánh sau thay đổi ở mức account và dịch vụ, nên workload khác cùng dịch vụ cũng ảnh hưởng tới số. Mart không giữ chi phí theo tài nguyên. Số đo chính xác theo tài nguyên cần mart theo `resource_id`, để sau.
- SLA chưa tính giờ làm việc và ngày nghỉ.
- File báo cáo nằm trong DB. Với hàng trăm báo cáo lớn mỗi tháng, nên chuyển sang bucket có Object Lock.

## Phương án đã cân nhắc

| Phương án | Ưu | Nhược | Lý do không chọn |
|---|---|---|---|
| HTML → PDF bằng Chromium headless | Bố cục tự do bằng HTML/CSS | Image lớn thêm vài trăm MB, thêm tiến trình và bề mặt tấn công | Không cần bố cục phức tạp |
| Chỉ Excel | Ít việc nhất | Không đáp ứng F15 (PDF) | Thiếu yêu cầu |
| Lưu file báo cáo trên S3 | Không giới hạn kích thước, Object Lock | Thêm quyền IAM, presigned URL qua VPC endpoint, thêm cấu hình | Chưa cần ở khối lượng hiện tại |
| Khoá kỳ bằng cách đánh dấu mart | Đơn giản | Mart được dựng lại mỗi lượt ingest, số cũ không giữ được | Trái tiêu chí tái tạo version |

## Bổ sung bởi ADR-0017

- Khi hành động có plan của một playbook, checklist của ticket lấy từ các bước của plan, và phép đo D+1, D+7, D+30 lọc thêm theo Region và `usage_type` mà playbook khai báo; chi phí phát sinh của thay đổi được ghi riêng.
- Ticket có thêm loại sự kiện `execution` trên timeline.
- Rollback bằng automation thành công tự chuyển hành động và ticket sang `rolled_back` và huỷ các lần kiểm còn lại.
