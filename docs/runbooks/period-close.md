# Runbook: khoá kỳ chargeback và báo cáo

Phạm vi: chuẩn bị cost center, khoá một kỳ, restatement, xuất journal và báo cáo (Giai đoạn 6, F13 và F15, ADR-0013). Mọi thao tác ở màn Chargeback và Báo cáo của SPA, hoặc qua API `/api/v1/chargeback/*` và `/api/v1/reports*`.

## 1. Vai trò

| Việc | Ai làm | Quyền |
|---|---|---|
| Cost center, ánh xạ, hoá đơn, adjustment, gửi khoá kỳ hoặc restatement | FinOps analyst | `chargeback:manage` |
| Duyệt khoá kỳ và restatement | Approver (Finance), khác người gửi | `chargeback:approve` + `approvals:decide` |
| Tạo báo cáo | Analyst, approver | `reports:create` |
| Lịch báo cáo tháng | Quản trị tenant | `reports:schedule` |

## 2. Chuẩn bị một lần

1. Tạo cost center: mã (chữ, số, `_.-`, tối đa 64 ký tự), tên, tài khoản GL.
2. Chọn chiều phân bổ:
   - `sub_account_id` (mặc định): mỗi account được ánh xạ tới một cost center;
   - `tag:<key>`: giá trị của một cost allocation tag (tag phải được bật trong Billing và có trong CUR).
3. Nhập ánh xạ `giá trị = mã cost center`. Giá trị trùng với một mã cost center thì không cần ánh xạ. Phần không khớp nằm ở "Chưa phân bổ".

Đổi chiều hay ánh xạ không ảnh hưởng tới version đã khoá. Thay đổi chỉ áp dụng cho version gửi sau đó.

## 3. Khoá một kỳ

Thời điểm nên khoá: sau khi AWS chốt hoá đơn tháng (thường vài ngày đầu tháng sau) và lượt ingest sau đó đã chạy xong.

1. Mở màn Chargeback, chọn tháng. Phần "Phân bổ theo dữ liệu hiện tại" là bản xem trước, chưa được lưu.
2. Kiểm phần Đối soát. Với mỗi nguồn (payer):
   - đã nhập hoá đơn: tổng hoá đơn so với `billed_cost` của mart, lệch tối đa 0,5%;
   - chưa nhập hoá đơn: dùng kết quả đối soát với Cost Explorer của pipeline.
   Nhập hoá đơn bằng form "Lưu hoá đơn". Một kỳ có thể có nhiều số hoá đơn; hệ thống cộng chúng theo nguồn và tiền tệ.
3. Thêm adjustment nếu cần, ví dụ credit, refund hoặc chi phí dùng chung chia tay: cost center, số tiền (âm là giảm), tiền tệ, lý do.
4. Bấm "Gửi duyệt khoá kỳ". Nếu đối soát chưa khớp, hệ thống yêu cầu lý do override (ít nhất 10 ký tự); lý do này hiện trong yêu cầu duyệt.
5. Approver duyệt ở màn Quản trị → Yêu cầu duyệt (loại `period_version`). Khi được duyệt, kỳ chuyển sang "Kỳ đã khoá" và kênh thông báo nhận `chargeback.period_locked`.

## 4. Restatement

Dùng khi kỳ đã khoá nhưng số cần đổi: dữ liệu muộn của AWS (màn Chargeback báo drift), adjustment mới, hoặc sửa ánh xạ.

1. Thêm adjustment hoặc sửa ánh xạ nếu cần.
2. Nhập lý do (ít nhất 10 ký tự) và bấm "Gửi duyệt restatement".
3. Approver duyệt. Version mới trở thành version hiện hành; các version cũ vẫn được giữ nguyên.

Adjustment đã nằm trong một version thì không xoá được. Muốn huỷ, ghi một adjustment ngược dấu.

## 5. Journal

- **Journal** của một version: một dòng cho mỗi cost center và tiền tệ, làm tròn 2 chữ số, tổng các dòng bằng tổng đã làm tròn. File chỉ phụ thuộc version nên mỗi lần tải đều giống nhau.
- **Journal chênh lệch** (với restatement): version đó trừ version đã duyệt liền trước. Hạch toán file này để điều chỉnh bút toán đã ghi.
- Cột: `billing_period, version, base_version, cost_center_id, cost_center_name, gl_account, currency, amount, description`. Phần chưa phân bổ có mã `UNALLOCATED`.
- Nếu các dòng lưu trong DB không còn khớp mã băm của version, API từ chối xuất journal. Khi đó xử lý theo `docs/runbooks/security-incidents.md`.

## 6. Báo cáo

1. Màn Báo cáo → chọn tháng và loại:
   - "Báo cáo tháng": chi phí, dịch vụ, account, ngân sách, anomaly, tiết kiệm tiềm năng, và chargeback nếu kỳ đã khoá;
   - "Bảng chargeback": một version đã duyệt.
2. Worker sinh `report.xlsx`, `report.pdf` và `evidence.zip`. Báo cáo ở trạng thái `failed` có lỗi trong cột trạng thái; job thử tối đa 3 lần.
3. Lịch tháng (quản trị tenant): bật, chọn ngày 1–28 và ngôn ngữ. Từ ngày đó, worker tạo báo cáo của tháng trước một lần và phát `report.ready` tới các kênh đăng ký loại sự kiện này.

### Kiểm gói bằng chứng

Gói `evidence.zip` có `manifest.json`. Manifest ghi:
- SHA-256 của từng file trong gói;
- version chargeback, mã băm nội dung và kết quả kiểm;
- run của dữ liệu nguồn;
- đầu chuỗi audit (`audit_head.seq`, `audit_head.hash`) lúc tạo.

Cách kiểm:

```sh
unzip evidence.zip -d pack && cd pack
jq -r '.files[] | "\(.sha256)  \(.name)"' manifest.json | sha256sum -c -
```

Hash của `report.xlsx`, `report.pdf` và `evidence.zip` cũng nằm trong audit `reports.generated`. Hash chain và bản export Object Lock của audit chứng minh hash đó không bị sửa sau này.

## 7. Sự cố

| Triệu chứng | Kiểm tra |
|---|---|
| "the period has not ended" | Chỉ khoá được tháng đã kết thúc (UTC) |
| "version N is waiting for approval" | Mỗi kỳ chỉ có một version chờ duyệt. Approver duyệt hoặc từ chối trước; yêu cầu hết hạn sau 7 ngày |
| Đối soát không khớp | So số hoá đơn (đúng nguồn, đúng tiền tệ) với `billed_cost` của mart. Lệch lớn thường do lượt ingest chưa chạy sau khi AWS chốt hoá đơn: chạy lại ingest rồi xem lại |
| Nhiều chi phí "Chưa phân bổ" | Bổ sung ánh xạ. Với chiều tag, kiểm tag đã được bật làm cost allocation tag trước kỳ đó |
| Báo cáo `failed` | Xem log worker `report generation failed` và cột lỗi |
