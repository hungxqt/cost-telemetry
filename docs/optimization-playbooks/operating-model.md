# Mô hình vận hành, trách nhiệm và tuân thủ của Managed Remediation

Phạm vi: tác động của Optimization Playbooks tới chi phí vận hành, trách nhiệm của khách, yêu cầu tuân thủ và điều khoản dịch vụ ([ADR-0017](../adr/0017-optimization-playbooks.md)). Tài liệu này là đầu vào cho pháp chế và bộ phận bán hàng; nó không phải văn bản hợp đồng.

## 1. Ba chế độ, ba mức cam kết

| | `read_only` | `assisted` | `managed` |
|---|---|---|---|
| Sản phẩm thay đổi hạ tầng của khách | Không | Không | Gián tiếp: khởi động automation của khách |
| Quyền cell có trong account khách | Đọc | Đọc, thêm `Describe*` | Đọc, cộng bắt đầu các automation đã khai báo |
| Ai thực hiện thay đổi | Khách | Khách, theo playbook | Automation và role của khách, do sản phẩm khởi động |
| Mô tả với khách | Sản phẩm chỉ đọc | Sản phẩm chỉ đọc | **Không còn là sản phẩm chỉ đọc** |

Khách sở hữu role thực thi không làm cho chế độ `managed` thành chỉ đọc. Sản phẩm quyết định **lúc nào** và **với tham số nào** automation chạy, trong phạm vi khách cho phép. Mọi tài liệu bán hàng, hợp đồng và câu trả lời bảng hỏi bảo mật phải nói đúng như vậy.

## 2. Chi phí vận hành

### 2.1 Phía cell

| Hạng mục | Yếu tố | Ước lượng |
|---|---|---|
| Task ingest cho mỗi lần kiểm tra, xác minh hoặc thực thi | Một task Fargate, khoảng 2 tới 12 phút | Cùng đơn giá với task ingest hiện có ([cost-model.md](../cost-model.md)). Một lần kiểm tra 3 phút ở cấu hình mặc định tốn dưới 0,01 USD |
| Theo dõi execution chờ duyệt phía khách | Tối đa một task mỗi 30 phút cho tới khi hết chờ | Một execution chờ đủ 7 ngày khởi động khoảng 340 task ngắn |
| Step Functions | Bốn chuyển trạng thái mỗi lần | Không đáng kể |
| Database | Năm bảng; mỗi plan vài KB | Không đáng kể |
| CloudWatch | Ba metric filter và alarm khi bật tính năng | Ba alarm-tháng |
| Service thường trực mới | Không có | 0 |

Chi phí cố định tăng thêm khi bật: ba alarm. Chi phí còn lại theo số lần dùng. Với 100 execution mỗi tháng, mỗi execution ba lần khởi động task, tổng chi phí Fargate dưới 5 USD mỗi tháng.

Rủi ro chi phí: dùng `aws:approve` với thời gian chờ dài làm số task theo dõi tăng. Runbook khuyến nghị thời gian chờ không quá 24 giờ.

### 2.2 Phía khách

| Hạng mục | Ai trả | Ghi chú |
|---|---|---|
| Systems Manager Automation | Khách | Tính theo bước và thời gian chạy, có hạn mức miễn phí mỗi tháng. Khách kiểm bảng giá Systems Manager của Region |
| Lời gọi `Describe*` | Khách | Không tính phí |
| CloudTrail, EventBridge | Khách | Theo cấu hình sẵn có của khách |
| Snapshot do playbook tạo | Khách | Tăng chi phí cho tới khi khách xoá. Plan ghi rõ |
| IOPS và throughput `gp3` vượt baseline | Khách | Plan ghi số lượng |
| Azure Automation, Workflows | Khách | Theo bảng giá của từng dịch vụ |

### 2.3 Công vận hành

| Việc | Tần suất | Ai |
|---|---|---|
| Rà chính sách thực thi và danh sách tag chấp thuận | Hằng quý | Khách (tenant admin, approver) |
| Diễn tập kill switch ba tầng | Hai lần mỗi năm | Vận hành nền tảng cùng khách |
| Xử lý execution `unknown` | Khi có alarm | Operations của khách; vận hành nền tảng hỗ trợ |
| Cập nhật template khi thư viện lên phiên bản | Theo bản phát hành | Khách triển khai; nhà cung cấp thông báo trước |
| Rà log `StartAutomationExecution` trong CloudTrail | Hằng tháng | Khách |

## 3. Phân chia trách nhiệm

| Trách nhiệm | Nhà cung cấp | Khách |
|---|---|---|
| Tính đúng của playbook tích hợp sẵn và các điều kiện kiểm tra | ✔ | |
| Phát hành template document khớp với phiên bản playbook | ✔ | |
| Kiểm tra trước khi chạy (cổng 1, cổng 2) hoạt động đúng | ✔ | |
| Bảo mật của cell; thông báo khi nghi cell bị xâm nhập | ✔ (Dedicated) | ✔ (Customer-Hosted) |
| Quyết định bật `assisted` hoặc `managed` | | ✔ |
| Phạm vi được phép: account, Region, môi trường, playbook, tag chấp thuận | | ✔ |
| Nội dung và quyền của document, role thực thi sau khi triển khai | | ✔ |
| Phê duyệt từng hành động (maker-checker) | | ✔ |
| Xác nhận những điều hệ thống không tự kiểm được (standby, DR, workload định kỳ) | | ✔ |
| Quy trình change nội bộ và mã change ticket | | ✔ |
| Sao lưu và khả năng khôi phục của workload | | ✔ |
| Playbook do khách tự định nghĩa và automation của chúng | | ✔ |
| Giám sát CloudTrail và alarm phía khách | | ✔ |
| Hậu quả của thay đổi nằm trong phạm vi khách đã cho phép và đã duyệt | | ✔ |
| Hậu quả của thay đổi **khác** với plan đã duyệt do lỗi của sản phẩm | ✔ (theo giới hạn trách nhiệm của hợp đồng) | |

## 4. Yêu cầu tuân thủ

### 4.1 Quản lý thay đổi

- Phê duyệt trong sản phẩm **không thay thế** quy trình change của khách. Chính sách có `require_change_ref` để buộc mỗi execution mang mã change ticket.
- Với khách cần bằng chứng duyệt nằm trong hệ thống của họ, bước `aws:approve` đặt quyết định cuối vào account của khách.
- Cửa sổ thay đổi và giai đoạn đóng băng của chính sách nên khớp lịch change của khách; sản phẩm không tự đồng bộ với ITSM.

### 4.2 Tách nhiệm vụ

Sản phẩm cưỡng chế: người đề xuất không duyệt; người tạo chính sách không duyệt chính sách; quyền chạy tách khỏi quyền duyệt và quyền đặt phạm vi. Khách chịu trách nhiệm không gán cả ba vai trò cho một người. Khi khách dùng claim của IdP để gán vai trò, việc tách nhiệm vụ nằm ở nhóm của IdP.

### 4.3 Bằng chứng kiểm toán

| Câu hỏi của kiểm toán | Bằng chứng |
|---|---|
| Ai đề xuất, ai duyệt, duyệt nội dung gì | Audit chain: `actions.proposed`, `actions.approved` với `plan_hash`; plan bất biến |
| Thay đổi đã chạy có đúng nội dung đã duyệt | `executions.started` mang `plan_hash` và tham số đã gửi; đầu ra của automation; CloudTrail của khách |
| Trạng thái trước và sau | `evidence` của execution: facts trước và sau |
| Ai cho phép phạm vi | Phiên bản chính sách và yêu cầu duyệt của nó |
| Có ai dừng khẩn cấp | `remediation.kill_switch_on`, `remediation.kill_switch_off` |
| Log có bị sửa | Chuỗi băm; bản WORM; CloudTrail độc lập |

Thời hạn giữ theo NFR-AUD. Plan và execution không bị xoá bởi retention của dữ liệu chi phí.

### 4.4 Câu hỏi cần khách trả lời trước khi bật `managed`

1. Quy định nội bộ có cho phép bên thứ ba khởi động thay đổi trên hạ tầng, kể cả ở môi trường không phải production?
2. Cơ quan quản lý của khách có coi đây là thuê ngoài vận hành không? Nếu có, hợp đồng cần điều khoản tương ứng.
3. Account nào, môi trường nào được phép; ai giữ quyền gắn tag chấp thuận?
4. Có cần phê duyệt trong account của khách (`aws:approve`) cho mọi execution không?
5. Ai nhận alarm của execution thất bại và `unknown`, trong khung giờ nào?
6. Khách có yêu cầu thông báo trước khi nhà cung cấp phát hành phiên bản playbook mới không?

### 4.5 Mô hình triển khai

| Mô hình | Ghi chú cho `managed` |
|---|---|
| Customer-Hosted Cell | Cell nằm trong account của khách; khách vận hành cả ba lớp kiểm soát. Rủi ro bên thứ ba thấp nhất |
| Dedicated Cell | Nhà cung cấp vận hành cell. Khách dựa vào lớp kiểm soát trong account của mình |
| Pooled Cell | Chỉ khi cell dùng role remediation riêng cho từng tenant. Khuyến nghị bật `aws:approve` |
| Cell trên Azure, Google Cloud | Không có `managed`: cell chỉ có một danh tính ingest nên không tách được danh tính kích hoạt. Dùng `read_only` hoặc `assisted`; khách cần `managed` thì dùng cell trên AWS |

## 5. Điều khoản dịch vụ cần xem xét

Các điểm dưới đây cần pháp chế soạn thành điều khoản. Chúng chỉ áp dụng cho khách bật `managed`, bằng một phụ lục riêng mà khách ký.

1. **Định nghĩa.** Managed Remediation là việc sản phẩm khởi động automation do khách sở hữu, trong phạm vi khách cấu hình. Nhà cung cấp không giữ quyền thay đổi trực tiếp tài nguyên của khách.
2. **Kích hoạt chủ động.** Tính năng tắt mặc định. Khách bật bằng ba hành động có ghi nhận: triển khai template trong account của mình, cấu hình chính sách thực thi, và phê duyệt chính sách bởi người thứ hai.
3. **Phạm vi do khách xác định.** Danh sách account, Region, môi trường, playbook và tài nguyên mang tag chấp thuận là quyết định của khách.
4. **Phê duyệt.** Mỗi thay đổi cần phê duyệt của người do khách chỉ định. Phê duyệt gắn với nội dung cụ thể và có thời hạn.
5. **Giới hạn của kiểm tra tự động.** Kiểm tra trước khi chạy không phát hiện được mọi phụ thuộc của workload. Khách xác nhận các điều kiện mà hệ thống nêu là không tự kiểm được.
6. **Không bảo đảm mức tiết kiệm.** Tiết kiệm ước tính lấy từ nhà cung cấp cloud. Tiết kiệm thực tế phụ thuộc cách dùng của khách.
7. **Chi phí phát sinh.** Chi phí của automation, snapshot và cấu hình hiệu năng thuộc về khách.
8. **Trách nhiệm với gián đoạn.** Phân định giữa thay đổi đúng plan đã duyệt (trách nhiệm của khách) và thay đổi sai plan do lỗi sản phẩm (trách nhiệm của nhà cung cấp, trong giới hạn hợp đồng).
9. **Playbook do khách định nghĩa.** Nhà cung cấp không chịu trách nhiệm về nội dung và automation của chúng.
10. **Dừng khẩn cấp.** Khách dừng được bất cứ lúc nào mà không cần nhà cung cấp. Nhà cung cấp có quyền tắt tính năng khi nghi có sự cố bảo mật, và thông báo cho khách.
11. **Sự cố bảo mật.** Nhà cung cấp thông báo trong thời hạn thoả thuận khi nghi cell bị xâm nhập. Khách được khuyến nghị đặt kill switch phía mình ngay khi nhận thông báo.
12. **Thay đổi phiên bản.** Nhà cung cấp thông báo trước khi đổi playbook tích hợp sẵn. Plan đã duyệt theo phiên bản cũ không chạy được với phiên bản mới.
13. **Bằng chứng và kiểm toán.** Thời hạn giữ; quyền của khách xuất plan, execution và audit.
14. **Chấm dứt.** Khách xoá stack là thu hồi toàn bộ quyền. Dữ liệu plan và execution được giữ theo điều khoản lưu trữ.
15. **AI.** Trợ lý AI không phê duyệt và không khởi động thay đổi.

Với chế độ `assisted`, điều khoản hiện có về sản phẩm chỉ đọc vẫn đúng. Cần thêm một câu: playbook là hướng dẫn; khách chịu trách nhiệm về việc thực hiện.

## 6. Việc cần làm trước khi cung cấp cho khách

- [ ] Pháp chế soạn phụ lục Managed Remediation từ mục 5.
- [ ] Cập nhật bảng trả lời bảo mật chuẩn: mô tả ba chế độ, không dùng cụm "chỉ đọc" cho `managed`.
- [ ] Cập nhật phạm vi pentest và thực hiện pentest có account thử.
- [ ] Bảo hiểm trách nhiệm nghề nghiệp: xác nhận phạm vi bao gồm việc khởi động thay đổi hạ tầng của khách.
- [ ] Quy trình thông báo sự cố có bước "khuyến nghị khách đặt kill switch".
- [ ] Hoàn tất các điều kiện chuyển ADR-0017 sang "Chấp nhận".
