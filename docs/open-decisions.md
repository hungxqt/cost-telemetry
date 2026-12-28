# Quyết định và thông tin cần chốt

Cập nhật: 2026-12-24.

## 1. Đã chốt

| ID | Quyết định | Nội dung chính | Tham chiếu |
|---|---|---|---|
| D1 | Backend technology stack | Go là ngôn ngữ backend duy nhất (API, business logic, worker, ingestion, data processing, AI agent, migration). Frontend React + TypeScript + Vite; Terraform; PostgreSQL. CGO chỉ cho workload cần thư viện native (DuckDB). Không có Python, Rust hay TypeScript ở backend | [ADR-0009](adr/0009-language-and-runtime.md) (Chấp nhận) |
| D2 | Deployment model | Single-tenant first, multi-tenant ready. Ưu tiên Dedicated Cell và Customer-Hosted Cell; Pooled Cell sau. Tenant context và RLS có từ đầu. Control plane tách về mặt logic. AI ưu tiên single-Region, không tự động fallback, chạy được khi tắt AI | [ADR-0001](adr/0001-cell-based-multi-tenancy.md), [ADR-0006](adr/0006-llm-access.md) |
| D6 | Ngôn ngữ tài liệu | Tài liệu tiếng Việt. Riêng README có hai bản: tiếng Anh là mặc định (`README.md`), tiếng Việt ở `README.vi.md` (2026-12-26). `docs/architecture.en.md` là bản tóm tắt kiến trúc bằng tiếng Anh (2026-12-28). Code, comment, schema, API, cấu hình, log, Terraform, tên file và thư mục, Git bằng tiếng Anh | [ADR-0012](adr/0012-repository-structure.md) |
| D7 | Repository và AWS environment (phần nền tảng) | GitHub **public** repository `hungxqt/cost-telemetry`, GitHub Actions. Hướng multi-account dev/stg/prod; dev và stg có thể chung account. OIDC, tách role plan và deploy, promote cùng image digest, duyệt thủ công ở prod. Region cấu hình được, mặc định dự kiến `ap-southeast-1` | [ADR-0010](adr/0010-iac-and-delivery.md) |

## 2. D7: thông tin provisioning của mỗi môi trường

Đây không phải quyết định kiến trúc mà là dữ liệu riêng của từng môi trường. Repo dùng placeholder (`<…>`) ở mọi chỗ cần các giá trị này.

| Thông tin | Dùng ở đâu | Dùng khi |
|---|---|---|
| GitHub repository | `hungxqt/cost-telemetry` (public), Go module path `github.com/hungxqt/cost-telemetry`; `github_repository` cho trust policy OIDC của `ci-access`; CODEOWNERS | Dựng `ci-access` |
| AWS account ID cho `dev`, `stg`, `prod`, và việc `dev` có chung account với `stg` hay không | `infra/stacks/*/env/*.tfvars`, `allowed_account_ids`, biến của GitHub environment | Dựng cell |
| Account và repository ECR dùng làm registry build | `release.yml` (`CT_BUILD_ROLE_ARN`, `CT_ECR_REPOSITORY`) | Release |
| Xác nhận Region (mặc định `ap-southeast-1`) | Mọi stack, chính sách AI | Dựng cell |
| Tên miền, hosted zone, chứng chỉ ACM | ALB HTTPS, CloudFront | Dựng cell |
| GitHub environments (`build`, `<env>-plan`, `<env>`), người duyệt cho `prod`, secret `CT_DENYLIST` | `ci.yml`, `release.yml`, `deploy.yml` | CI và deploy |
| IdP của khách (OIDC issuer hoặc SAML metadata) | SSO (`migrate configure-sso`) | Onboarding khách |
| Kênh tiếp nhận báo cáo lỗ hổng | `SECURITY.md` | Phát hành |
| Quy tắc tổ chức: SCP, permissions boundary bắt buộc, tag policy | `infra/modules/github-oidc` (`permissions_boundary_arn`), `default_tags` | Dựng account |

## 3. Quyết định còn mở

| ID | Câu hỏi | Lựa chọn | Đề xuất | Chặn |
|---|---|---|---|---|
| D3 | Model Bedrock cho single-Region | Theo trang Regional availability của Bedrock (kiểm ngày 2026-12-24), ở `ap-southeast-1` chỉ **Claude Sonnet 5** và **Cohere Embed English/Multilingual** có In-Region. Các model Claude mới hơn chỉ có qua Global; Amazon Nova chỉ có qua Geo | Dùng Claude Sonnet 5 + Cohere Embed Multilingual ở chế độ in-Region. Chỉ dùng model qua Geo hoặc Global khi khách duyệt bằng văn bản (`CT_AI_CROSS_REGION_APPROVAL_REF`). **Đã áp dụng ở Giai đoạn 5** (2026-12-25) cho model hỏi đáp; embedding chưa dùng vì hybrid search để sau. Model ID đặt theo cấu hình khi bật trong account; AI vẫn tuỳ chọn | Không chặn. Khi bật AI ở một cell: kiểm model đã bật trong account và chạy `agent eval` (`docs/runbooks/assistant.md`) |
| D5 | Quy mô 12 tháng: số cell, account mỗi tenant, dung lượng CUR và Flow Logs mỗi tháng | — | Cần số liệu để định cỡ DB, task ingest và mô hình giá | Giai đoạn 1 (định cỡ) |
| D8 | IdP | Amazon Cognito (liên kết OIDC/SAML) · OIDC/SAML trực tiếp trong Go | **Đã áp dụng: OIDC trực tiếp (`go-oidc`)**, 2026-12-25. SAML thêm khi khách yêu cầu; Cognito chỉ khi cần tài khoản cục bộ có MFA | — |
| D10 | Phạm vi MVP | Xem §4 | Xem §4 | Giai đoạn 1 |
| D11 | Cách chạy DuckDB | Nhúng trong `cmd/ingest` (CGO) · SQL trên PostgreSQL | **Đã áp dụng: nhúng trong `cmd/ingest`** ([spike](spikes/duckdb-transform.md), ADR-0004) | — |
| D12 | Sinh PDF | `maroto/v2` · HTML → PDF bằng Chromium headless · bỏ PDF, chỉ Excel | **Đã áp dụng: `maroto/v2`** với font Noto Sans nhúng sẵn, 2026-12-26 ([ADR-0013](adr/0013-reports-chargeback-tickets.md)) | — |
| D13 | Sinh interface server Go từ OpenAPI (`oapi-codegen`) | Có · không (contract test như hiện tại) | **Tạm giữ contract test** (Giai đoạn 1 có 7 endpoint nghiệp vụ). Xem lại khi số endpoint tăng đáng kể | Không chặn |

## 4. Phân tích D10 và các NFR có dấu (*)

Các mục dưới đây là **khuyến nghị**, chưa được chấp nhận.

### D10. Phạm vi MVP

**Phân tích:**
- **F18:** với Dedicated Cell, việc tạo tenant là một bước khởi tạo cell (`migrate bootstrap-tenant`), đã có từ Giai đoạn 0. Giao diện quản trị nhiều tenant không cần cho MVP.
- **F17:** khách tuân thủ hầu như không chấp nhận đăng nhập bằng mật khẩu cục bộ. SSO phải có trong MVP, không chỉ RBAC.
- **F02:** cần chọn một nguồn chính. CUR 2.0 qua Data Exports được bật phổ biến hơn và có dữ liệu theo tài nguyên. Cost Explorer dùng để đối soát. Export FOCUS gốc có thể để P1.
- **F04:** giới hạn ở mart theo ngày với tập chiều cố định (ADR-0002), tránh phải đưa DuckDB vào API.
- **F07:** lấy kết quả từ AWS Cost Anomaly Detection có chi phí thấp, nhưng anomaly không có thông báo thì ít giá trị.
- **Khả năng triển khai:** D2 ưu tiên Customer-Hosted, nên MVP phải chứng minh cài được trong account của khách.

**Khuyến nghị:** MVP gồm:
- F01;
- F02 (CUR 2.0 + Cost Explorer);
- F03;
- F04 (mart theo ngày);
- F07 (Cost Anomaly Detection, kèm một kênh email tối thiểu);
- F17 (SSO OIDC, SAML nếu IdP của khách yêu cầu; RBAC 6 vai trò);
- F18 ở dạng dòng lệnh;
- F19 (hash chain + WORM);
- Dedicated Cell và Customer-Hosted Cell cài được bằng Terraform.

AI không nằm trong MVP.

**Cần xác nhận:** chủ sản phẩm, cùng khách đầu tiên (IdP, nguồn dữ liệu đang bật).

### NFR-AVL. Khả dụng: pilot 99,5%, production 99,9%

- **Phân tích:**
  - Với 2 task ECS ở 2 AZ, RDS Multi-AZ và ALB, mức hạ tầng đạt khoảng 99,9% hoặc cao hơn.
  - Phần lớn rủi ro nằm ở lỗi phát hành và lỗi ứng dụng, nên blue/green kèm tự rollback quan trọng hơn thêm bản sao.
  - Đặt 99,9% buộc phải có Multi-AZ, khiến chi phí DB tăng khoảng gấp đôi so với single-AZ.
- **Khuyến nghị:**
  - Đo trên API (`/readyz` và tỷ lệ 5xx), không tính bảo trì đã báo trước 48 giờ.
  - Pilot 99,5% (cho phép RDS single-AZ ở `stg`); production 99,9% với Multi-AZ.
  - Tách SLO độ mới dữ liệu: 95% lượt ingest hằng ngày hoàn tất trong 2 giờ.
- **Cần xác nhận:** khách hàng (giờ làm việc hay 24/7, khung bảo trì).

### NFR-REC. RPO ≤ 15 phút, RTO ≤ 4 giờ

- **Phân tích:**
  - RDS PITR ghi transaction log khoảng mỗi 5 phút, nên RPO 15 phút khả thi.
  - Khôi phục PITR một DB dưới 100 GB thường mất dưới 1 giờ, cộng thời gian trỏ ứng dụng sang DB mới. Vì vậy RTO 4 giờ khả thi cho sự cố AZ và hỏng dữ liệu.
  - Sự cố toàn Region không được bao phủ, vì NFR-RES giữ dữ liệu trong một Region.
- **Khuyến nghị:**
  - RPO 15 phút, RTO 4 giờ cho sự cố AZ, lỗi phát hành và hỏng dữ liệu.
  - Sự cố toàn Region: ngoài phạm vi pilot. Với production, chọn giữa chấp nhận rủi ro và copy backup sang Region khác. Phương án sau mâu thuẫn với NFR-RES và cần khách duyệt riêng.
  - Diễn tập restore mỗi quý và ghi thời gian thực tế.
- **Cần xác nhận:** yêu cầu BCP/DR của khách.

### NFR-RES. Data residency

- **Phân tích:**
  - Nguyên tắc đã chốt ở D2. Phần còn mở là Region cụ thể, và việc khách có chấp nhận bất kỳ xử lý nào ngoài Region hay không. Các trường hợp liên quan: AI (D3), backup copy sang Region khác, và dịch vụ toàn cầu như CloudFront/WAF (log của chúng có thể ở `us-east-1`).
  - Khi giữ in-Region tuyệt đối ở `ap-southeast-1`, AI chỉ còn Claude Sonnet 5 và Cohere Embed.
- **Khuyến nghị:**
  - Mặc định `ap-southeast-1` cho dữ liệu, backup và AI.
  - Liệt kê rõ các dịch vụ toàn cầu sẽ dùng (CloudFront, WAF, IAM) để khách duyệt một lần.
  - Customer-Hosted Cell có thể dùng ALB + WAF regional thay cho CloudFront nếu khách không chấp nhận dịch vụ toàn cầu.
- **Cần xác nhận:** bộ phận an ninh và tuân thủ của khách.

### NFR-AUD. Audit: online ≥ 1 năm, WORM ≥ 5 năm

- **Phân tích:**
  - Object Lock ở chế độ `COMPLIANCE` không thể rút ngắn hay xoá trước hạn, kể cả bởi root user. Chọn quá dài sẽ khoá chi phí lưu trữ (nhỏ, vì audit ít dữ liệu); chọn quá ngắn có thể vi phạm quy định.
  - Quy định ngành và quy định kế toán có thể yêu cầu thời hạn dài hơn cho một số chứng từ (có thể tới 10 năm). Ví dụ là journal chargeback khi được dùng làm chứng từ kế toán.
- **Khuyến nghị:**
  - Giữ biến `audit_retention_days`, mặc định 1825 ngày.
  - Chỉ dựng `prod` sau khi khách xác nhận thời hạn bằng văn bản.
  - Tách hai loại bản lưu: audit thao tác (5 năm) và chứng từ tài chính xuất ra (theo quy định kế toán của khách).
- **Cần xác nhận:** bộ phận tuân thủ và kế toán của khách.
