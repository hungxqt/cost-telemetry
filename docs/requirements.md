# Yêu cầu sản phẩm

Trạng thái: bản nháp, chờ review. Các quyết định đã chốt nằm ở [docs/open-decisions.md](open-decisions.md).

**Mức ưu tiên:**
- **P0:** MVP, hoàn thành ở cuối Giai đoạn 2. Phạm vi chính xác chờ chốt D10 (`docs/open-decisions.md`).
- **P1:** pilot với khách đầu tiên.
- **P2:** sau pilot.

## 1. Mục tiêu

- Giúp tổ chức dùng AWS:
  - thấy chi phí theo ứng dụng và đơn vị;
  - phát hiện bất thường;
  - tìm cơ hội tối ưu có bằng chứng;
  - đưa đề xuất qua quy trình duyệt.
  Khách hàng trọng tâm là ngân hàng và doanh nghiệp có yêu cầu tuân thủ.
- Mặc định chỉ đọc vào hạ tầng của khách hàng: sản phẩm không tự thay đổi tài nguyên của khách. Ngoại lệ duy nhất là chế độ Managed của Optimization Playbooks (F24), phải được bật ở deployment, được khách opt-in và được duyệt theo từng thay đổi; khi đó sản phẩm kích hoạt automation do khách sở hữu và phải được mô tả là thay đổi hạ tầng gián tiếp (ADR-0017).
- Mọi con số do code Go hoặc SQL tính và truy được về dòng dữ liệu nguồn. AI chỉ diễn giải, phân tích và chọn công cụ; không tự tạo số và không tự quyết trạng thái.
- Các chức năng FinOps cốt lõi hoạt động đầy đủ khi tắt AI.

## 2. Người dùng

| Vai trò | Việc chính |
|---|---|
| FinOps analyst | Phân tích chi phí, gửi câu hỏi cho owner, đề xuất hành động, import ngân sách |
| Owner ứng dụng | Trả lời câu hỏi về tài nguyên của team mình, xác nhận hoặc xin ngoại lệ |
| Người duyệt (Finance) | Duyệt hành động, ngân sách và khoá kỳ. Không duyệt đề xuất của chính mình |
| Đội vận hành | Nhận ticket, ghi nhận đã thực hiện hoặc rollback; ở chế độ Managed, yêu cầu chạy và rollback playbook đã duyệt |
| Người xem | Xem mọi màn được phép, không thao tác |
| Quản trị tenant | Quản lý người dùng, vai trò, SSO và cấu hình tenant; đặt chính sách thực thi, connection và playbook của khách (không duyệt, không chạy) |
| Vận hành nền tảng | Khởi tạo cell, tạo tenant, onboarding nguồn, hỗ trợ có thời hạn (break-glass). Mặc định không xem số liệu của tenant |

## 3. Chức năng

| ID | Chức năng | Mô tả | Ưu tiên |
|---|---|---|---|
| F01 | Kết nối nguồn AWS | Onboarding bằng template role chỉ đọc (CloudFormation và Terraform), ExternalId riêng cho mỗi nguồn; kiểm tra kết nối; trạng thái từng nguồn | P0 |
| F02 | Thu thập chi phí | Data Exports (CUR 2.0, FOCUS) từ bucket của payer; Cost Explorer để đối soát và forecast; incremental, backfill tới 13 tháng | P0 |
| F03 | Chuẩn hoá | Bảng chuẩn theo FOCUS, kiểm conformance, giữ liên kết tới dòng gốc | P0 |
| F04 | Tổng quan và Cost Explorer | Lọc và nhóm theo account, dịch vụ, tag, ứng dụng, thời gian; gross/net; tiền tệ và tỷ giá theo tenant | P0 |
| F05 | Phân bổ chi phí | Virtual tag, quy tắc chia chi phí dùng chung, danh sách dòng chưa phân bổ kèm gợi ý | P1 |
| F06 | Ngân sách và ngưỡng | Import ngân sách theo template, có version và duyệt; ngưỡng theo account hoặc ứng dụng | P1 |
| F07 | Anomaly và forecast | AWS Cost Anomaly Detection kết hợp quy tắc riêng; tách mức tăng theo dịch vụ và tài nguyên. Phát hiện là P0, giải thích bằng AI là P1 | P0 / P1 |
| F08 | Telemetry và traffic | CloudWatch metrics, VPC Flow Logs, inventory; phân loại tài nguyên idle hoặc tải thấp | P1 |
| F09 | Tối ưu | Đối chiếu Compute Optimizer và Cost Optimization Hub với telemetry; ước tính tiết kiệm; khử trùng lặp | P1 |
| F10 | Workflow owner | Câu hỏi cho owner, trả lời, ngoại lệ có thời hạn | P1 |
| F11 | Hành động và duyệt | Đề xuất; maker-checker; mức rủi ro (đảo ngược được hay không); xuất bàn giao cho quy trình change của khách | P1 |
| F12 | Ticket vận hành | Vòng đời, SLA theo mức, checklist trước khi đóng, theo dõi kết quả sau D+1/D+7/D+30, rollback | P2 |
| F13 | Chargeback và khoá kỳ | Đối soát hoá đơn, khoá kỳ, adjustment và restatement có version, xuất journal | P2 |
| F14 | Trợ lý AI | Hỏi đáp có trích nguồn; giải thích anomaly và finding; trần chi phí và số câu theo tenant và người dùng; guardrail; tắt được hoàn toàn | P1 |
| F15 | Báo cáo | Báo cáo định kỳ, export Excel và PDF, gói bằng chứng | P1 |
| F16 | Thông báo | Sự kiện nghiệp vụ được gửi tới email, Teams, webhook hoặc ITSM qua email; cấu hình theo tenant | P1 |
| F17 | Quản trị tenant | Người dùng, vai trò, ma trận quyền, SSO (OIDC/SAML), khoá/mở tài khoản, nhật ký đăng nhập | P0 |
| F18 | Vận hành nền tảng | Tạo tenant khi khởi tạo cell (dòng lệnh), cấu hình, bật/tắt tính năng theo deployment và tenant, branding theo tenant, break-glass có thời hạn. Giao diện quản trị nhiều tenant chỉ cần khi có Pooled Cell | P0 (dòng lệnh) / P2 (giao diện) |
| F19 | Audit | Mọi thao tác ghi có audit chỉ ghi thêm, chống sửa (hash chain + WORM), export cho kiểm toán | P0 |
| F20 | Chi phí AI | Chi phí Bedrock theo model và account, lấy từ metadata của invocation logs | P2 |
| F21 | Nguồn Azure và Google Cloud | Export FOCUS của Azure Cost Management và Cloud Billing; danh tính không khoá; trạng thái theo capability; snapshot, chống tính trùng giữa nguồn chồng lấn, đối soát có mức độc lập; phân tích, budget, anomaly và tối ưu theo provider | P1 |
| F22 | Chính sách dữ liệu | Theo tenant, có phiên bản và audit: provider được chép dữ liệu vào cell (mặc định chỉ AWS), vị trí dữ liệu nguồn, Region xử lý, retention dữ liệu thô và tổng hợp, cho phép xử lý AI | P1 |
| F23 | Quy đổi tiền tệ | Tuỳ chọn; bộ tỷ giá do tenant nhập, bất biến, có nguồn, ngày hiệu lực và phiên bản; luôn giữ số gốc; không bao giờ cộng hai tiền tệ khi không quy đổi | P2 |
| F24 | Optimization Playbooks | Thư viện playbook có sẵn và playbook của khách, có phiên bản, ánh xạ theo loại đề xuất. Ba chế độ: Read-only (mặc định), Assisted (plan có kiểm tra tài nguyên, bàn giao, xác minh sau thay đổi) và Managed (kích hoạt automation do khách sở hữu, không bao giờ assume role có quyền ghi). Phê duyệt gắn với mã băm của plan và hết hạn; chính sách thực thi theo tenant (mặc định từ chối), cửa sổ thay đổi, đóng băng, tag loại trừ, giới hạn, kill switch; rollback; tách tiết kiệm ước tính, chi phí phát sinh và tiết kiệm thực tế. Chi tiết: `docs/optimization-playbooks/` | P0 Assisted / P1 Managed trên AWS / P2 playbook của khách, Azure, Google Cloud |

## 4. Yêu cầu phi chức năng

Các dòng có dấu (*) là mục tiêu đề xuất, chờ khách hàng xác nhận. Phân tích và khuyến nghị cho từng mục nằm ở `docs/open-decisions.md` §4.

| ID | Nhóm | Mục tiêu |
|---|---|---|
| NFR-AVL (*) | Khả dụng | API: pilot 99,5%/tháng; production 99,9%/tháng |
| NFR-REC (*) | Khôi phục | RPO ≤ 15 phút cho DB trạng thái (PITR); RTO ≤ 4 giờ khi hỏng AZ hoặc hỏng dữ liệu; dữ liệu lake dựng lại được từ nguồn |
| NFR-FRS | Độ mới dữ liệu | Chi phí ≤ 24 giờ sau khi AWS phát hành; anomaly ≤ 1 giờ |
| NFR-PERF | Hiệu năng | p95 API đọc ≤ 500 ms; trợ lý AI p95 ≤ 30 s; một lượt ingest đầy đủ ≤ 30 phút cho tenant ≤ 100 account |
| NFR-ISO | Cách ly tenant | Không có đường đọc chéo tenant ở DB (RLS), S3 (IAM) và chỉ mục tìm kiếm; test tự động phủ mọi route và mọi loại job |
| NFR-SEC | Bảo mật | TLS 1.2+ mọi chặng; KMS CMK theo cell; secret xoay vòng; không có truy cập tương tác vào runtime production; quyền vào account khách chỉ đọc, trừ quyền bắt đầu automation đã ghim phiên bản khi khách opt-in Managed (F24) |
| NFR-REM | Khắc phục có kiểm soát | Không execution managed nào chạy khi thiếu một trong các điều kiện: deployment và tenant ở `managed`, luật chính sách khớp, phê duyệt của người thứ hai còn hạn và khớp mã băm plan, tài nguyên không đổi so với lúc duyệt, kill switch tắt. Một thay đổi thất bại không bao giờ được tự thử lại. Sản phẩm không xoá dữ liệu, volume, snapshot và không mua cam kết |
| NFR-RES (*) | Data residency | Dữ liệu, kể cả backup và xử lý AI, ở trong Region đã cấu hình. Xử lý ngoài Region chỉ khi có phê duyệt tường minh; không tự động fallback |
| NFR-AUD (*) | Audit | Giữ online ≥ 1 năm; bản WORM ≥ 5 năm |
| NFR-OBS | Quan sát | Log có cấu trúc, trace phân tán, SLO và alarm; mọi lượt pipeline truy được theo `run_id` |
| NFR-COST | Chi phí | Đo chi phí AWS theo cell và theo tenant; mục tiêu cụ thể chốt sau Giai đoạn 1 |
| NFR-I18N | Ngôn ngữ giao diện | Tiếng Việt, tiếng Anh |
| NFR-DEP | Triển khai | Cùng mã nguồn và cùng module Terraform cho Dedicated Cell, Customer-Hosted Cell và Pooled Cell; không fork theo khách |
| NFR-NET | Mạng hạn chế | Cell chạy được không cần Internet: dịch vụ AWS qua VPC endpoint, image nằm trong ECR của cell, không gọi dịch vụ ngoài AWS ở runtime |
| NFR-AI | AI tuỳ chọn | Tắt AI không làm mất chức năng FinOps cốt lõi |
| NFR-NUM | Số tài chính | Không dùng số thực nhị phân; decimal chính xác và PostgreSQL `NUMERIC`; quy tắc làm tròn tường minh (ADR-0011) |

## 5. Ràng buộc kỹ thuật đã chốt

| Quyết định | Nội dung | Tham chiếu |
|---|---|---|
| D1 | Go là ngôn ngữ backend duy nhất (API, worker, ingestion, data processing, AI agent, migration). Frontend React + TypeScript + Vite, hạ tầng Terraform, DB PostgreSQL | ADR-0009 |
| D2 | Single-tenant first, multi-tenant ready. Ưu tiên Dedicated Cell và Customer-Hosted Cell; tenant context và RLS có từ đầu; AI ưu tiên single-Region, không fallback | ADR-0001, ADR-0006 |
| D6 | Tài liệu tiếng Việt; code, schema, API, cấu hình, log, tên file bằng tiếng Anh | ADR-0012 |
| D7 | GitHub public repository, GitHub Actions với OIDC; dev/stg/prod theo hướng multi-account | ADR-0010 |

## 6. Ngoài phạm vi (bản đầu)

- Thay đổi tài nguyên trong account khách mà không có phê duyệt của người cho từng thay đổi, và mọi thay đổi bằng role do cell giữ (phương án bị loại ở ADR-0017). Xoá dữ liệu, volume, snapshot; mua Reserved Instance hoặc Savings Plans.
- Chế độ Managed ở cell chạy trên Azure hoặc Google Cloud (cell chỉ có một danh tính ingest).
- Chạy (hosting) Cost Telemetry trên cloud ngoài AWS. Dữ liệu chi phí của Azure và Google Cloud được hỗ trợ (F21, ADR-0014); xử lý tại phía nguồn (chỉ gửi tổng hợp) chưa có.
- Huấn luyện hoặc fine-tune model.
- Giao diện quản trị SaaS nhiều tenant (chỉ cần khi có Pooled Cell).
