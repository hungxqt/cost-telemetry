# Báo cáo Giai đoạn 4: telemetry và tối ưu

Ngày: 2026-12-25. Phạm vi theo `docs/roadmap.md`, Giai đoạn 4, với các lựa chọn đã thống nhất:

- Nguồn đề xuất: AWS Cost Optimization Hub (gồm cả Compute Optimizer).
- Bằng chứng: CloudWatch metrics.
- VPC Flow Logs: để sau.
- Owner: xác định theo tag do tenant chọn.

## 1. Tóm tắt

Phần code đã xong và được kiểm ở local và CI. Ba tiêu chí hoàn thành:

| Tiêu chí | Trạng thái |
|---|---|
| Mỗi finding có bằng chứng truy được | Đạt trong test. Mỗi finding giữ ID đề xuất của Cost Optimization Hub, engine nguồn (ví dụ `ComputeOptimizer`), thời điểm AWS làm mới đề xuất, và câu truy vấn CloudWatch chính xác (namespace, metric, statistic, dimension, chu kỳ 1 ngày, khoảng 14 ngày) cùng số liệu. Kết quả đối chiếu là `confirmed`, `contradicted` hoặc `unverified`. **Chưa chạy với account thật** |
| Tiết kiệm không đếm trùng | Đạt. Mỗi tài nguyên chỉ tính đề xuất có tiết kiệm lớn nhất; các đề xuất khác hiện là phương án thay thế, không cộng vào tổng. Mua cam kết (Savings Plans, RI) được báo riêng vì có thể chồng với rightsizing |
| Luồng duyệt có audit đầy đủ | Đạt. Hỏi owner, trả lời, ngoại lệ, đề xuất hành động, gửi duyệt, duyệt, ghi kết quả đều ghi audit trong cùng transaction. Người đề xuất không tự duyệt được (code và `CHECK` trong DB) |

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00005`: `findings`, `owner_mappings`, `actions`; cột `telemetry_role_name` của nguồn; loại duyệt `optimization_action` | `internal/db/migrations` |
| Thu thập | Bước `analyze` đọc mọi đề xuất (kể cả phương án thay thế) qua role của khách; upsert theo ID đề xuất; đề xuất không còn trả về thì finding thành `resolved` và không được tính; phát `optimization.findings_refreshed` khi có finding mới | `internal/optimize/collector.go` |
| Bằng chứng | Đọc CloudWatch (`GetMetricData`, chu kỳ 1 ngày, 14 ngày) qua role chỉ đọc ở từng workload account. Tối đa 200 tài nguyên có tiết kiệm lớn nhất mỗi lượt; mỗi tài nguyên tối đa một lần mỗi ngày. Có cho EC2, RDS, EBS, Lambda | `internal/optimize` |
| Phân loại | `idle`, `underutilized`, `active`, `unknown` (cần ≥ 7 ngày dữ liệu). Đối chiếu với hành động: Stop và Delete cần `idle`; Rightsize cần không `active`; Graviton và nâng cấp là `unverified` | `internal/optimize/rules.go` |
| Owner | Owner là giá trị của tag do tenant chọn (ví dụ `app`). Giá trị được ánh xạ tới người dùng qua bảng ánh xạ, hoặc khớp thẳng với e-mail của người dùng. Owner mới được tính lại mỗi lượt và khi đổi cấu hình | `optimization.owner_tag_key`, `ct.owner_mappings` |
| Workflow owner (F10) | Analyst hỏi owner (`optimization.owner_requested`). Owner đồng ý, từ chối (cần lý do) hoặc xin ngoại lệ có thời hạn (≤ 1 năm, cần lý do). Ngoại lệ hết hạn thì finding tự mở lại | `internal/optimize/service.go` |
| Hành động (F11) | Analyst đề xuất cho finding đã được đồng ý. Mức rủi ro lấy từ đề xuất: không rollback được là `high`, cần restart là `medium`, còn lại `low`. Người đề xuất gửi duyệt; `approver` khác người đề xuất duyệt. Hành động đã duyệt xuất CSV (chống công thức) cho quy trình change của khách. Operations ghi `implemented` (bắt buộc mã change ticket), `rolled_back` hoặc `cancelled` | `internal/optimize/service.go` |
| Quyền | 6 permission mới. Analyst đề xuất, không duyệt; `approver` duyệt; `operations` ghi kết quả; `app_owner` chỉ trả lời cho tài nguyên của mình | `internal/rbac` |
| API | 12 route `/api/v1/optimization/*` | `internal/httpapi/optimization.go`, OpenAPI 0.5.0 |
| SPA | Màn Tối ưu: tổng tiết kiệm (cộng decimal chính xác), bằng chứng theo từng finding, chỉ tài nguyên của tôi, trả lời, đề xuất, gửi duyệt, ghi kết quả, xuất CSV, cấu hình owner | `web/src/pages/OptimizationPage.tsx` |
| Khách | Role payer có thêm `cost-optimization-hub:ListRecommendations/GetRecommendation`; template StackSet `telemetry-read-role.cfn.yaml` (chỉ `cloudwatch:GetMetricData`); lệnh `ingest source telemetry` | `deploy/customer`, `infra/modules/customer-read-role` |
| Thông báo | 3 loại sự kiện mới, có bản dịch tiếng Việt | `internal/events`, `internal/notify` |

## 3. Kiểm thử

| Kiểm thử | Nội dung |
|---|---|
| Integration tối ưu | Cost Optimization Hub và CloudWatch giả, đi hết luồng sau: (1) EC2 có 2 đề xuất (rightsize 40, stop 55,5), chỉ 55,5 được tính, tổng tài nguyên 63,5, cam kết 100 báo riêng; (2) bằng chứng đúng namespace, dimension, 14 điểm; tài nguyên `idle`, stop là `confirmed`; (3) owner xác định qua ánh xạ tag; (4) volume biến mất ở lượt sau thì thành `resolved`; (5) bằng chứng không đọc lại trong ngày; (6) người không phải owner không trả lời được; từ chối cần lý do; ngoại lệ có hạn; (7) không có hai hành động mở cho một finding; người khác không gửi duyệt được; người đề xuất không tự duyệt; `tenant_admin` không duyệt được; (8) CSV có hành động đã duyệt; `implemented` cần mã change; finding thành `actioned`; (9) audit có đủ 9 loại sự kiện |
| Unit | Chọn đề xuất được tính (tie-break ổn định); phân loại theo ngưỡng biên và thiếu ngày; đối chiếu; rủi ro; truy vấn CloudWatch theo loại tài nguyên (RDS lấy identifier từ ARN, Lambda bỏ version); chống công thức trong CSV; route API (owner không đề xuất được, analyst không ghi kết quả được, lọc "của tôi", CSV `no-store`) |
| Web | Tổng tiết kiệm không cộng finding bị từ chối và cam kết; hiện bằng chứng; owner đồng ý |

Kết quả chạy cụ thể ở mục 6.

## 4. Quyết định đã áp dụng

| Quyết định | Lý do |
|---|---|
| Cost Optimization Hub là nguồn đề xuất duy nhất ở giai đoạn này | Hub đã gộp Compute Optimizer và các engine khác, có ước tính tiết kiệm sau chiết khấu, một API cho cả organization. Ít quyền hơn gọi từng dịch vụ |
| Đọc cả phương án thay thế (`IncludeAllRecommendations`) và tự chọn đề xuất được tính | Quy tắc khử trùng nằm trong code, kiểm được bằng test và truy được trên giao diện |
| Cam kết tách khỏi tổng tiết kiệm của tài nguyên | Tiết kiệm từ Savings Plans phụ thuộc mức dùng sau rightsizing; cộng chung sẽ đếm trùng |
| Bằng chứng CloudWatch theo ngày, giới hạn 200 tài nguyên mỗi lượt | Đủ để phân loại, chi phí `GetMetricData` thấp và đoán trước được |
| Owner theo tag và bảng ánh xạ | Không cần inventory đầy đủ; khách tự chọn tag phản ánh tổ chức của họ |
| Hành động chỉ là hand-off (CSV), không đổi tài nguyên | Giữ nguyên tắc chỉ đọc vào hạ tầng khách (requirements §1) |

## 5. Còn tồn tại

| Vấn đề | Hướng xử lý |
|---|---|
| Chưa chạy với Cost Optimization Hub và CloudWatch thật | Cần account có hub bật ở cấp organization |
| VPC Flow Logs, inventory đầy đủ (Config hoặc Resource Explorer) chưa làm | Đã thống nhất để sau; cần đo dung lượng log (D5) |
| Cost Optimization Hub chỉ có endpoint ở `us-east-1`; cell không có NAT ở Region khác không đọc được | Như Cost Explorer: lượt chạy có cảnh báo; cần endpoint liên Region hoặc NAT |
| Theo dõi tiết kiệm thực tế sau D+1/D+7/D+30 | Giai đoạn 6 (ticket, F12) |
| Thông báo cho owner đi qua kênh chung của tenant, chưa gửi riêng tới từng người | Thêm kênh theo người dùng khi khách cần |
| Màn Tối ưu chưa có bộ lọc theo account và loại hành động | API đã hỗ trợ lọc theo account; thêm trên giao diện khi cần |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit của giai đoạn này.

| Kiểm tra | Kết quả |
|---|---|
| `go vet` (thường và tag `integration`) | Không lỗi |
| Unit test Go | 23 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | `optimize`, `db`, `budget`, `identity` đạt (các package khác không đổi so với Giai đoạn 3) |
| Test DuckDB và pipeline (target `test` của `ingest.Dockerfile`, Linux) | Đạt |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO |
| Web | lint, typecheck, 14 test, build đạt |
| Terraform | Module `cell` 11/11, `customer-read-role` 3/3; `validate` đạt |
| Trivy `fs` và `config` (HIGH, CRITICAL), denylist, `sqlc diff` | Đạt |
| Chạy thử trên Compose | Migration `00005` áp dụng (schema version 5); `ingest source telemetry` lưu tên role; `ingest run` chạy bộ phân tích tối ưu (nguồn `file://` không có Cost Optimization Hub nên không có finding); các route đọc trả 200; CSV xuất ra có đúng header |
