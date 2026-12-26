# Báo cáo Giai đoạn 6: báo cáo, chargeback, ticket

Ngày: 2026-12-26. Phạm vi theo `docs/roadmap.md`, Giai đoạn 6, với lựa chọn D12 theo đề xuất: PDF bằng `maroto/v2` (thuần Go). Quyết định chi tiết ở [ADR-0013](adr/0013-reports-chargeback-tickets.md).

## 1. Tóm tắt

Phần code đã xong và được kiểm ở local và CI. Chưa chạy với hoá đơn, dữ liệu hay người dùng thật.

Tiêu chí hoàn thành: "Khoá kỳ và restatement tái tạo đúng số của mọi version". **Đạt trong test tích hợp**, theo bốn cơ chế sau:
- Mỗi version lưu các dòng của nó, tên và tài khoản GL của cost center lúc đó, và mã băm SHA-256 của nội dung.
- Role ứng dụng không có quyền `UPDATE` hay `DELETE` trên các dòng; test xác nhận lệnh `UPDATE` bị từ chối.
- Sau khi mart thay đổi và có một restatement, version 1 vẫn khớp mã băm, và journal của nó giống từng byte với lần xuất trước.
- Journal chênh lệch v2 so với v1 chỉ chứa phần thay đổi.

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00007`: cost center, ánh xạ, hoá đơn, kỳ, version, dòng của version, adjustment, báo cáo và file, ticket, checklist, timeline, theo dõi kết quả; loại duyệt `period_version`. Mọi bảng có RLS | `internal/db/migrations` |
| Phân bổ | Một chiều do tenant chọn: account (mặc định) hoặc `tag:<key>`. Ánh xạ giá trị → cost center; giá trị trùng mã cost center thì tự khớp; phần còn lại là chưa phân bổ. Số chargeback là `effective_cost` | `internal/chargeback/lines.go` |
| Đối soát | Theo nguồn và tiền tệ: hoá đơn (lệch tối đa 0,5%), hoặc Cost Explorer khi chưa có hoá đơn. Không khớp thì cần lý do override | `internal/chargeback/service.go` |
| Khoá kỳ, restatement | Version bất biến có mã băm; maker-checker; mỗi kỳ một version chờ duyệt; drift khi dữ liệu muộn đổi mart; adjustment đã dùng thì không xoá được | `internal/chargeback` |
| Journal | CSV theo cost center và tiền tệ, làm tròn theo phần dư lớn nhất để tổng khớp; journal chênh lệch; chống công thức trong ô | `internal/chargeback/lines.go` |
| Báo cáo | Báo cáo tháng và bảng chargeback; Excel (tổng quan, dịch vụ, account, chargeback, ngân sách, anomaly), PDF A4 có tiếng Việt (Noto Sans nhúng sẵn), gói bằng chứng ZIP có manifest SHA-256 và đầu chuỗi audit; lịch tháng theo tenant; sự kiện `report.ready` | `internal/report` |
| Ticket | Loại chung, hành động, anomaly; SLA theo P1–P4 (setting `tickets.sla`); checklist bắt buộc trước khi đóng; timeline; ticket hành động chỉ `resolved` sau khi hành động được ghi implemented; kiểm D+1/D+7/D+30; rollback ghi lại hành động | `internal/ticket` |
| Worker | Job `report.generate`, `report.schedule` (mỗi giờ), `ticket.sla` (5 phút), `ticket.followup` (mỗi giờ) | `cmd/worker` |
| Quyền | 10 permission mới: `chargeback:read/manage/approve`, `reports:read/create/schedule`, `tickets:read/manage/respond/configure` | `internal/rbac` |
| API | 27 route mới | `internal/httpapi/phase6.go`, OpenAPI 0.7.0 |
| Thông báo | 6 loại sự kiện mới, có bản tiếng Việt: khoá kỳ, restatement, báo cáo sẵn sàng, ticket được giao, quá hạn SLA, tiết kiệm thấp hơn dự kiến | `internal/events`, `internal/notify` |
| SPA | Màn Chargeback, Báo cáo, Ticket | `web/src/pages` |
| Tài liệu | ADR-0013; runbook khoá kỳ và báo cáo, runbook ticket | `docs/adr`, `docs/runbooks` |

Không có biến cấu hình hay thay đổi Terraform mới: file báo cáo nằm trong PostgreSQL, và worker không gọi dịch vụ AWS mới.

## 3. Kiểm thử

| Kiểm thử | Nội dung |
|---|---|
| Integration chargeback | Mart, đối soát Cost Explorer và người dùng thật trong PostgreSQL. Luồng kiểm: (1) ánh xạ tới cost center không tồn tại bị từ chối; (2) tháng chưa kết thúc không khoá được; (3) hoá đơn lệch 10% chặn khoá kỳ, sửa hoá đơn thì qua; (4) gửi khoá v1; version thứ hai chờ duyệt bị từ chối; người gửi tự duyệt bị từ chối; `tenant_admin` duyệt bị từ chối; approver duyệt được; (5) v1 khớp mã băm, journal đúng số (600,00 và 250,00 chưa phân bổ); (6) role ứng dụng không `UPDATE` được dòng; (7) mart đổi thì có drift +10; (8) adjustment −5, restatement cần lý do; v2 được duyệt; adjustment đã dùng không xoá được; (9) v1 vẫn khớp và journal v1 giống từng byte; journal chênh lệch có −5,00 và +10,00, không có cost center không đổi; (10) audit có các sự kiện `chargeback.*` |
| Integration báo cáo | Bảng chargeback cho version chưa duyệt bị từ chối; báo cáo tháng sinh ba file, hash lưu khớp nội dung, phát một `report.ready`; lịch tháng không tạo trước ngày đã đặt và chỉ tạo một lần cho mỗi kỳ |
| Integration ticket | SLA P1 sau 2 giờ: đánh dấu và phát sự kiện đúng một lần; owner chỉ làm trên ticket của mình và không huỷ được; ticket hành động không `resolved` khi hành động chưa implemented; đóng khi checklist chưa xong bị từ chối; D+7 đo 10 → 9 mỗi ngày là 33,3% của 3 dự kiến; D+30 phát `ticket.savings_check`; rollback cần `actions:implement`, ghi hành động `rolled_back`; hành động đã rollback không mở được ticket mới |
| Unit | Phân bổ và thứ tự dòng; mã băm không phụ thuộc số chữ số thập phân nhưng đổi khi số đổi; làm tròn theo phần dư (ba phần ba của 100 cộng lại đúng 100,00); journal và journal chênh lệch; ngưỡng 0,5%; định dạng số tiếng Việt và tiếng Anh; Excel đủ sheet với tên tiếng Việt; PDF hợp lệ; gói bằng chứng có hash khớp manifest |
| API | Ma trận quyền của các route mới; tham số sai trả 400; khớp OpenAPI |
| Web | Kỳ đã khoá hiện bản xem trước, link journal, drift, và gửi restatement đúng nội dung; ticket hiện lần kiểm D+7, quá hạn SLA, owner không thấy nút đóng, đánh dấu checklist |

Kết quả chạy cụ thể ở mục 6.

## 4. Quyết định đã áp dụng

| Quyết định | Lý do |
|---|---|
| PDF bằng `maroto/v2` với Noto Sans nhúng sẵn (D12) | Thuần Go, không thêm Chromium vào image; font OFL hiển thị đúng tiếng Việt |
| File báo cáo trong PostgreSQL, hash trong audit | Không thêm quyền S3; file đi theo backup của RDS; tính toàn vẹn kiểm được qua hash chain |
| Version bất biến ở mức quyền DB, kèm mã băm | Không dựa vào code ứng dụng để giữ số đã khoá; sai lệch bị phát hiện khi đọc |
| Một chiều phân bổ cho mỗi tenant (account hoặc một tag) | Đủ cho chargeback cơ bản; quy tắc chia chi phí dùng chung (F05) được thay bằng adjustment |
| Chargeback theo `effective_cost` | Phân bổ đúng phần chiết khấu và cam kết cho người dùng |
| Hoá đơn quyết định đối soát khi có | Hoá đơn là chứng từ kế toán; Cost Explorer chỉ là tham chiếu độc lập |
| Theo dõi kết quả ở mức account và dịch vụ | Mart không có chi phí theo tài nguyên; số đo được ghi rõ là xấp xỉ |
| SLA theo giờ lịch | Đơn giản và đoán trước được; giờ làm việc để sau |

## 5. Còn tồn tại

| Vấn đề | Hướng xử lý |
|---|---|
| Chưa chạy với hoá đơn và dữ liệu thật | Cần kỳ đầu tiên của khách; so journal với số Finance hạch toán |
| Quy tắc chia chi phí dùng chung (F05) chưa có | Dùng adjustment trong lúc chờ; làm quy tắc chia theo tỷ lệ khi khách cần |
| Theo dõi kết quả chưa đo theo tài nguyên | Thêm mart theo `resource_id` cho các tài nguyên có hành động |
| SLA chưa tính giờ làm việc, ngày nghỉ | Thêm lịch làm việc của tenant khi khách yêu cầu |
| Chưa đồng bộ ticket hai chiều với ITSM của khách | Hiện chỉ gửi sự kiện qua e-mail, webhook, Teams; thêm connector khi biết ITSM (D10) |
| Màn Ticket chỉ giao cho chính người tạo | Thêm chọn người dùng khi có API danh sách người dùng cho analyst |
| Giữ báo cáo và journal bao lâu | Chốt cùng NFR-AUD; journal có thể là chứng từ kế toán (tới 10 năm) |
| Lượng file lớn trong DB | Chuyển sang bucket có Object Lock khi số báo cáo mỗi tháng tăng |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit của giai đoạn này.

| Kiểm tra | Kết quả |
|---|---|
| `gofmt`, `go vet` (thường và tag `integration`), `go mod tidy` | Không lỗi |
| Unit test Go | 25 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | 30 package đạt, gồm `chargeback`, `report`, `ticket` và `db` (migration `00007` lên và xuống) |
| Test DuckDB và pipeline (target `test` của `ingest.Dockerfile`, Linux) | Đạt |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO |
| Web | lint, typecheck, 18 test, build đạt |
| Trivy `fs` (HIGH, CRITICAL), denylist, `sqlc diff`, actionlint | Đạt |
| PDF | Trang đầu của PDF mẫu được chuyển thành ảnh (`pdftoppm`) và kiểm bằng mắt: tiếng Việt hiển thị đúng, bảng không chồng dòng |
| Chạy thử trên Compose | Migration `00007` áp dụng (schema version 7). Với hai người dùng break-glass (analyst, approver) trên dữ liệu mẫu: khoá kỳ 2026-11 với lý do override (dữ liệu mẫu không có hoá đơn); approver duyệt; kỳ `locked` v1; version khớp mã băm (47 dòng); tải journal. Báo cáo tháng sinh ba file (evidence.zip 41 KB, report.pdf 69 KB, report.xlsx 12 KB); SHA-256 của file tải về khớp cả API lẫn header `X-CT-SHA256`. Tạo ticket P2 có checklist mặc định; đóng thẳng từ `open` bị từ chối (409) |
