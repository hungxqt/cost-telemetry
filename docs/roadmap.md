# Lộ trình

Trạng thái: bản nháp v0.2, được đánh giá lại sau các quyết định D1 (Go-only), D2 (Dedicated Cell trước) và D7 (GitHub Actions, multi-account).

## 1. Giả định

- **Đội 4 người:** 2 kỹ sư Go backend, 1 kỹ sư frontend (TypeScript), 1 kỹ sư platform/data (Go + Terraform). Tất cả đã làm Go ở mức production. Nếu đội mới với Go, cộng 20–30%.
- **Đơn vị:** effort tính bằng tuần-người (tn); thời lượng tính bằng tuần lịch, đã trừ phần chạy song song.
- **Đầu vào từ bên ngoài:** account AWS, GitHub organization, IdP của khách và quyết định về thời hạn audit đến đúng lúc cần (xem §5). Mỗi tuần chậm ở đường găng làm lộ trình chậm thêm một tuần.

## 2. Các giai đoạn

| Giai đoạn | Nội dung chính | Effort | Thời lượng | Tiêu chí hoàn thành |
|---|---|---|---|---|
| **0. Nền móng** | Khung repo, Go skeleton 5 entrypoint, cấu hình, log, trace, migration, RLS, OpenAPI, web skeleton, Docker Compose, CI/CD mẫu, Terraform module `cell` (phần nền), test kiến trúc. **Hoàn thành** (xem `docs/phase-0-report.md`) | 6 tn | Xong | CI xanh trên GitHub thật; `docker compose up` chạy được; Terraform test xanh |
| **1. Lát cắt đầu tiên** | Phần compute, mạng và DB của module `cell` (ECS, ALB, RDS, VPC endpoint); spike DuckDB (1 tuần); collector Cost Explorer + CUR 2.0 (AWS SDK, parquet-go); transform FOCUS bằng SQL; hàng đợi job + pipeline + Step Functions; semantic layer v1 và mart; API Tổng quan + Cost Explorer; SPA 2 màn; template role khách | 22 tn | 6–7 tuần. **Hoàn thành** (2026-12-25, xem `docs/phase-1-report.md`) | Một tenant thật thấy 13 tháng chi phí, lệch Cost Explorer ≤ 0,5% mỗi tháng; Dedicated Cell `dev` dựng lại được từ đầu bằng pipeline |
| **2. Bảo mật, danh tính, đóng gói cell** | SSO OIDC (SAML nếu IdP của khách yêu cầu); phiên, RBAC, maker-checker; audit hash chain + WORM; HTTPS, WAF, CloudFront; alarm và dashboard; diễn tập restore; test cách ly; **đóng gói Customer-Hosted**: profile mạng hạn chế (không NAT), sao chép image, hướng dẫn cài đặt | 17 tn | 4–5 tuần. **Phần code đã xong** (xem `docs/phase-2-report.md`); còn diễn tập trên AWS | Baseline ADR-0008 đạt ở `stg`; restore đạt RTO/RPO; cài thử trong một account bị khoá Internet thành công |
| **MVP / pilot-ready** | Kết thúc Giai đoạn 2 | | **Tuần 11–14** | Phạm vi D10 đã chốt chạy ở `stg` của khách đầu tiên |
| **3. Ngân sách, anomaly, thông báo** | Import ngân sách (excelize, template, version, duyệt); quy tắc anomaly + Cost Anomaly Detection; outbox, EventBridge, notifier. **Phần code đã xong** (xem `docs/phase-3-report.md`); còn đo trên AWS | 12 tn | 3–4 tuần | Anomaly mới tới kênh của tenant ≤ 1 giờ; import có version và duyệt |
| **4. Telemetry và tối ưu** | CloudWatch, Flow Logs, inventory, Compute Optimizer/COH; phân loại tài nguyên; finding + ước tính tiết kiệm; workflow owner, hành động và duyệt | 17 tn | 5–6 tuần | Mỗi finding có bằng chứng truy được; tiết kiệm không đếm trùng; luồng duyệt có audit đầy đủ |
| **5. Trợ lý AI** (song song với 4) | Vòng lặp Converse + tool use + structured output viết bằng Go; lịch sử; Guardrails; đo token và chi phí; embedding + hybrid search (spike ADR-0005); bộ đánh giá | 13 tn | 4–5 tuần (cộng 1–2 tuần vào tổng do chạy song song) | Bộ đánh giá đạt ngưỡng; không câu trả lời nào có số không đến từ tool; không gọi model ngoài Region đã cấu hình |
| **6. Báo cáo, chargeback, ticket** | Quyết định và cài đặt PDF; export Excel; khoá kỳ, adjustment, restatement; ticket + SLA | 15 tn | 4–5 tuần | Khoá kỳ và restatement tái tạo đúng số của mọi version |
| **7. Sẵn sàng production** | Load test, diễn tập DR, pentest và sửa lỗi, review chi phí trên mỗi cell, runbook, diễn tập cài Customer-Hosted | 10 tn | 3–4 tuần | Đạt mọi NFR ở `docs/requirements.md` §4; không còn finding pentest mức High |
| **Tổng** | | **~112 tn** | **27–35 tuần** cộng dồn; **nên lập kế hoạch 30–35 tuần** (dự phòng khoảng 10% cho review, tích hợp và chờ đầu vào) | |

## 3. So với bản 28 tuần trước

Bản trước giả định backend Python và ưu tiên SaaS dùng chung. Thời lượng mới được ước lượng lại từ danh sách việc, không cộng trừ theo tỷ lệ.

| Thay đổi | Ảnh hưởng | Lý do |
|---|---|---|
| Một ngôn ngữ backend thay vì hai | −2 đến −3 tn | Không có runtime, CI và lớp giao tiếp thứ hai |
| Không xây control plane SaaS | −2 tn | Dedicated Cell tạo tenant bằng dòng lệnh |
| Hàng đợi trên PostgreSQL thay SQS | −1 tn | Ít hạ tầng hơn; local và test dùng cùng cơ chế |
| Giai đoạn 0 đã xong phần lớn | −1 tuần lịch | Skeleton, CI, IaC nền và test đã có |
| Đóng gói Customer-Hosted và mạng hạn chế | +3 tn | Yêu cầu mới của D2: không NAT, sao chép image, hướng dẫn cài, diễn tập |
| Vòng lặp agent tự viết bằng Go | +2 tn | Không có agent framework; phải tự viết tool loop, structured output, đo token |
| Decimal chính xác xuyên suốt | +1 tn | Kiểu `money.Decimal`, quy tắc làm tròn, phân bổ phần dư, test biên |
| DuckDB cần CGO | +1 tn | Spike, image riêng, build trên Linux và Windows |
| Thư viện PDF của Go chưa rõ | +1 tn (rủi ro) | Có thể phải dùng HTML → PDF bằng Chromium headless |
| **Cộng lại** | khoảng +2 đến +7 tuần so với 28 tuần | MVP ở tuần 11–14; production-ready ở tuần 30–35 khi đã tính dự phòng |

## 4. Đường găng

```text
Account AWS + GitHub org ─┐
                          ├─► Cell dev (ECS, RDS, ALB) ─┐
Spike DuckDB ─► Collector CUR/CE ─► Transform FOCUS ─► Mart + semantic layer ─► API ─► SPA ─► MVP
                                                                                          ▲
IdP của khách (OIDC/SAML) ─────────────────────────────► SSO ─────────────────────────────┘
Xác nhận thời hạn audit ──────────────────────────────────────────────────────► bật Object Lock COMPLIANCE ở prod
```

- Đường găng của MVP đi qua phần dữ liệu: spike → collector → transform → mart → API. Frontend và platform chạy song song với phần này.
- Hai phụ thuộc bên ngoài có thể chặn MVP: **account AWS** (để dựng cell) và **IdP của khách** (để SSO).
- Object Lock ở chế độ `COMPLIANCE` không thể rút ngắn sau khi bật. Prod chỉ được dựng sau khi thời hạn audit đã được xác nhận.

## 5. Rủi ro

| Rủi ro | Khả năng | Ảnh hưởng | Giảm thiểu |
|---|---|---|---|
| **Ít model in-Region cho AI.** Theo trang Regional availability của Bedrock (kiểm ngày 2026-12-24), ở ap-southeast-1 chỉ Claude Sonnet 5 và Cohere Embed English/Multilingual có In-Region; các model Claude mới hơn chỉ có qua Global | Cao | Trung bình | Chọn Claude Sonnet 5 + Cohere Embed Multilingual cho single-Region; hoặc xin phê duyệt geo/global. AI là tuỳ chọn nên không chặn MVP. Kiểm lại ngay đầu Giai đoạn 1 |
| DuckDB + CGO làm build phức tạp (ARM64, Windows) | Thấp (sau spike) | Trung bình | Spike ngày 2026-12-25: cross-build arm64 chạy được; Windows cần MSYS2 gcc hoặc Docker; dùng build tag `cgo`. Dự phòng vẫn là SQL trên PostgreSQL (ADR-0004) |
| Mart PostgreSQL chậm với Cost Explorer khi dữ liệu lớn | Trung bình | Trung bình | Phân vùng theo tháng, index theo chiều lọc; đo ở Giai đoạn 1 với dữ liệu thật |
| Tích hợp IdP của khách (nhất là SAML) kéo dài | Trung bình | Cao | Làm OIDC trước; xin metadata IdP sớm |
| Môi trường Customer-Hosted có SCP, IAM hoặc mạng chặt hơn dự kiến | Trung bình | Cao | Diễn tập cài đặt trong account bị khoá ở Giai đoạn 2; tài liệu quyền tối thiểu |
| Thư viện PDF của Go không đáp ứng | Trung bình | Thấp | Prototype ở Giai đoạn 3; dự phòng HTML → PDF |
| Chậm cấp account AWS hoặc GitHub org | Trung bình | Cao | Code vẫn tiến hành local; ưu tiên xin trong tuần đầu |
| Thời hạn audit chưa chốt trước prod | Thấp | Cao | Không dựng prod tới khi chốt NFR-AUD |
| Đội chưa quen Go | Không rõ | Trung bình | Cộng 20–30% thời lượng; review code bắt buộc ở các module nền |
