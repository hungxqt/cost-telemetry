# ADR-0014: Dữ liệu chi phí đa đám mây trên một nền tảng chạy trên AWS

- Trạng thái: Đề xuất
- Ngày: 2026-12-30
- Liên quan: ADR-0001 (cell), ADR-0002 (mart), ADR-0004 (lake, DuckDB), ADR-0008 (bảo mật), ADR-0011 (số tài chính)

## Bối cảnh

Cost Telemetry đọc chi phí AWS từ Data Exports CUR 2.0, chuẩn hoá sang FOCUS bằng DuckDB rồi nạp vào mart PostgreSQL. Khách hàng dùng thêm Azure và Google Cloud cần thấy chi phí của cả ba cloud trên cùng một màn hình, cùng ngân sách, chargeback, báo cáo và trợ lý AI.

Ba khái niệm được tách riêng và độc lập với nhau:

| Khái niệm | Ý nghĩa | Giá trị hiện tại |
|---|---|---|
| Hosting provider | Cloud vận hành Cost Telemetry | AWS (control plane và cell) |
| Data provider | Cloud cung cấp dữ liệu chi phí | AWS, Azure, Google Cloud |
| Deployment model | Cách triển khai | Shared SaaS, dedicated cell, cài trong tài khoản khách hàng |

Những gì đã kiểm chứng bằng tài liệu chính thức (tháng 12/2026):

- **AWS IAM outbound identity federation.** `sts:GetWebIdentityToken` trả về JWT ký bởi issuer riêng của tài khoản; `aud` do bên gọi đặt, thời hạn 60 đến 3600 giây (mặc định 300), thuật toán RS256 hoặc ES384, có thể thêm tag làm claim. API không có ở endpoint STS global. `sub` là ARN của role gọi, gồm cả IAM path (không phải ARN session); claim `principal_id` dưới namespace `https://sts.amazonaws.com/` cũng là ARN đó, và tag của request nằm trong `request_tags` của cùng namespace. Request có tag cần thêm quyền `sts:TagGetWebIdentityToken`. Có condition key `sts:IdentityTokenAudience` (nhiều giá trị, nên dùng `ForAllValues:StringLike` kèm `Null` = `false`; `StringLike` thường không bao giờ khớp), `sts:SigningAlgorithm`, `sts:DurationSeconds`. Phải bật tính năng cho từng tài khoản. Các điểm về `sub`, `principal_id`, `request_tags`, quyền tag và condition audience đã chạy thử trên AWS ngày 2026-12-29. Nguồn: [AWS blog](https://aws.amazon.com/blogs/aws/simplify-access-to-external-services-using-aws-iam-outbound-identity-federation/), [hướng dẫn bắt đầu](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_outbound_getting_started.html), [claim của token](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_outbound_token_claims.html), tài liệu SDK `GetWebIdentityToken`.
- **Microsoft Entra workload identity federation.** Federated credential khớp chính xác issuer và subject, nhận đúng một audience (khuyến nghị `api://AzureADTokenExchange`, cho phép giá trị khác), tối đa 20 credential mỗi identity, chỉ RS256 được hỗ trợ chính thức, thay đổi cần vài phút để lan truyền (lỗi `AADSTS70021`). User-assigned managed identity chỉ cần quyền Contributor hoặc Owner. Nguồn: [Microsoft Learn](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-considerations).
- **Azure Cost Management exports.** Dataset "Cost and usage details (FOCUS)" có các phiên bản 1.0-preview(v1), 1.0, 1.0r2 (chỉ khác định dạng ngày có giây) và 1.2-preview. FOCUS hỗ trợ EA (enrollment, department, account, subscription, resource group), MCA (billing account, billing profile, invoice section, subscription, resource group) và MPA (customer, subscription, resource group). **Không** hỗ trợ management group và **không** hỗ trợ MOSP (pay-as-you-go). Định dạng CSV (không nén hoặc Gzip) hoặc Parquet (không nén hoặc Snappy). Luôn chia file và có `manifest.json` cho mỗi lần chạy; năm ngày đầu tháng có thêm lần chạy cho tháng trước. Nguồn: [hướng dẫn exports](https://learn.microsoft.com/en-us/azure/cost-management-billing/costs/tutorial-improved-exports), [schema FOCUS](https://learn.microsoft.com/en-us/azure/cost-management-billing/dataset-schema/cost-usage-details-focus).
- **Google Cloud FOCUS export** (Preview). Là linked dataset bất biến `gcp_billing_immutable_<BA>_<location>`, bảng `gcp_billing_export_focus_<BA>`. Không tính phí lưu trữ nhưng tính phí truy vấn. Dữ liệu cũ hơn 2 năm tự xoá. Mỗi billing account chỉ có một dataset cho mỗi loại export. Tài liệu ghi rõ các khoảng trống so với FOCUS: không có ServiceCategory, ResourceType, BillingAccountName, InvoiceIssuer, các cột CommitmentDiscount (thông tin CUD nằm trong `x_Credits`), Tags (thay bằng `x_Labels`...); ChargeCategory chỉ có Usage, Tax, Adjustment; BilledCost = cost + credits. Nguồn: [FOCUS export](https://docs.cloud.google.com/billing/docs/how-to/export-data-bigquery-tables/focus-export), [thiết lập](https://docs.cloud.google.com/billing/docs/how-to/export-data-bigquery-focus-setup).
- **Google Workload Identity Federation (OIDC).** Token ký RS256 hoặc ES256, `exp - iat` tối đa 24 giờ, audience có thể tuỳ chỉnh. Tài liệu Google liệt kê AWS outbound identity federation là một OIDC IdP hợp lệ. Nguồn: [WIF với IdP khác](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-other-providers).
- **FOCUS 1.3** được phê chuẩn ngày 2025-12-04 ([đặc tả](https://focus.finops.org/docs/specification/v1-3/)). Chưa provider nào trong ba provider xuất bản 1.3 tại thời điểm viết.

## Quyết định

### 1. Phạm vi

1. Control plane và cell tiếp tục chạy trên AWS. Chưa triển khai Cost Telemetry trên Azure hay Google Cloud.
2. AWS giữ CUR 2.0 và `cur_focus.sql`. Azure dùng export FOCUS trong Blob Storage. Google Cloud dùng FOCUS export trong BigQuery.
3. Logic nghiệp vụ (mart, budget, chargeback, báo cáo, anomaly, trợ lý) không import package của provider nào. Architecture test chặn việc này.

### 2. Provider adapter theo capability

- Package `internal/provider` mô tả provider, kind (`aws_cur2`, `azure_focus`, `gcp_focus`), schema version được hỗ trợ và capability (cost export, reconciliation, recommendations, resource metrics, native anomalies, commitment coverage, commitment utilization, tags, resource groups, service category). Mỗi capability có trạng thái hỗ trợ kèm lý do.
- Các interface nhỏ: `Collector` (liệt kê delivery hoàn chỉnh, tải file), `Checker` (kiểm tra kết nối không đọc dữ liệu chi phí), `Reference` (số liệu đối soát). Adapter chỉ hiện thực phần mình hỗ trợ.
- Lỗi mang trạng thái: `ok`, `unsupported`, `not_configured`, `permission_denied`, `unavailable`, `no_data`, `partial`, `stale`, `failed`, `schema_unsupported`, `overlap_conflict`, `policy_blocked`. API và UI không bao giờ thay lỗi bằng số 0 hay danh sách rỗng.
- Gọi Azure và Google bằng REST tối giản trong thư viện chuẩn của Go, không thêm SDK. Lý do: chỉ cần vài endpoint, giữ binary nhỏ và kiểm soát được việc redact token.

### 3. Danh tính không khoá

| Provider | Cơ chế | Ranh giới cô lập |
|---|---|---|
| AWS | AssumeRole vào role chỉ đọc của khách, ExternalId riêng từng nguồn | ExternalId do server sinh; principal được tin là role của cell |
| Azure | JWT từ `GetWebIdentityToken` (RS256, 5 phút) làm client assertion cho managed identity của khách | subject + audience riêng từng nguồn |
| Google Cloud | Cùng JWT, đổi tại Google STS (OIDC provider), rồi impersonate service account chỉ đọc nếu được cấu hình | subject + audience riêng từng nguồn, attribute condition |

Chống confused deputy và truy cập chéo tenant bằng ba lớp, không dựa riêng vào audience:

1. **Ranh giới thực thi.** Trong cell dùng chung (`tenant_role`), mỗi task ingest chạy bằng IAM role riêng của tenant: Step Functions truyền `TaskRoleArn` theo tenant của execution. Subject của token vì vậy chỉ ra tenant. Trước khi xin token, `federation.Guard` so tên role của tiến trình với tenant đang xử lý và từ chối nếu khác. Chỉ role tenant có quyền `sts:GetWebIdentityToken`, giới hạn audience `ct-src-*` bằng condition key.
2. **Audience riêng từng nguồn** (`ct-src-<128 bit ngẫu nhiên>`), do server sinh, duy nhất trong cell, không đổi được. Credential của khách chỉ chấp nhận audience đó.
3. **Ràng buộc do server quản lý.** Tenant, nguồn và audience đọc từ bảng của tenant dưới RLS, không bao giờ lấy từ request.

Chế độ `shared` (ký bằng role của tiến trình) chỉ được dùng ở local, dev, cell dedicated hoặc cài trong tài khoản khách; cấu hình từ chối chế độ này ở stg/prod của cell dùng chung.

Token được cache theo tenant, nguồn, audience và đích; không bao giờ xuất hiện trong log, audit hay phản hồi lỗi (kiểu `Token` không in được giá trị, thông báo lỗi của provider được redact).

So sánh với kiểu provider AWS gốc của Google WIF (ký request `GetCallerIdentity`): chọn OIDC vì một cơ chế dùng chung cho Azure và Google, token ngắn hạn có audience riêng từng nguồn, và Google đã liệt kê AWS outbound federation là IdP được hỗ trợ. Kiểu provider AWS gốc vẫn là phương án dự phòng nếu tài khoản cell chưa bật outbound federation.

### 4. Mô hình chi phí chuẩn

Không đưa mọi trường vào một bảng PostgreSQL:

| Tầng | Nơi lưu | Nội dung |
|---|---|---|
| Bronze | S3 của cell | File gốc của từng delivery, không đổi |
| Gold FOCUS | S3, Parquet | Toàn bộ cột FOCUS đã chuẩn hoá và các cột `x_` cần cho phân tích sau |
| Mart ngày | PostgreSQL | Các cột cần cho truy vấn, kiểm toán và nghiệp vụ |
| Bảng tổng | PostgreSQL | Tổng của snapshot theo kỳ hoá đơn và theo tháng phát sinh; coverage theo ô billing scope |

Mart thêm `provider`, `service_category`, `resource_group`, `charge_class`, `snapshot_id`. Tên cột cũ không đổi; `service_code` và `usage_type` là mã gốc của provider. Một khoá ngoại ghép `(tenant_id, source_id, provider)` buộc provider của dòng mart trùng provider của nguồn.

Normalizer chọn theo cặp (kind, schema version). Schema lạ không được đoán: delivery bị từ chối, dữ liệu đã công bố của kỳ giữ nguyên, sức khoẻ nguồn ghi `schema_unsupported` kèm hướng xử lý.

NULL được giữ là "không có" ở tầng gold. Ở mart, `''` nghĩa là provider không cung cấp giá trị; chi phí NULL làm delivery trượt kiểm tra chất lượng, không bao giờ thành 0.

### 5. Toàn vẹn dữ liệu và chống tính trùng

- **Snapshot.** Mỗi delivery của một kỳ là một snapshot (`ct.source_snapshots`), khoá duy nhất theo (nguồn, kỳ, delivery ID). Nạp lại cùng delivery dùng lại snapshot, nên idempotent.
- **Công bố nguyên tử.** Một kỳ của một nguồn được thay trong một transaction: dòng mart, coverage, tổng snapshot, watermark và trạng thái snapshot. Advisory lock theo tenant bổ sung cho lease của pipeline.
- **Coverage theo ô billing scope** (provider, billing account, sub account, kỳ, tiền tệ). Mỗi ô chỉ có trong mart từ một nguồn:
  - có quy tắc `scope_authority` → nguồn được chỉ định công bố, dòng của nguồn khác bị gỡ (`shadowed`);
  - không có quy tắc và ô đã được nguồn khác công bố → dòng mới chờ quyết định (`conflict`), dữ liệu đã công bố giữ nguyên;
  - còn lại → công bố.
  Không dùng hash cột nghiệp vụ để loại trùng: các dòng chi phí hợp lệ có thể giống nhau.
- **Kiểm tra chất lượng** trước khi công bố: kỳ hoá đơn, kỳ phát sinh, chi phí có mặt và là số thập phân, ListCost của dòng usage, mã tiền tệ ISO 4217, ChargeCategory, ID tài khoản, số dòng so với số provider báo cáo. Kết quả lưu trong `ct.data_quality_results`.
- **Lỗi cô lập theo nguồn.** Một nguồn lỗi không dừng nguồn khác; lần chạy kết thúc `partial`. Chỉ khi mọi nguồn lỗi tạm thời, lần chạy mới thất bại để job thử lại.
- **Nạp lại** theo yêu cầu (`ct.reload_requests`), có lý do và audit.
- **Truy vết** từ số trên dashboard về snapshot, delivery, schema, phiên bản normalizer và lần chạy (`MartLineage`).

### 6. Đối soát

| Assurance | Ví dụ | Được tính là đã đối soát? |
|---|---|---|
| `invoice` | Hoá đơn do Finance nhập khi khoá kỳ | Có |
| `provider_api` | Cost Explorer (AWS), Cost Management Query API (Azure) | Có |
| `same_origin` | Standard usage cost export (GCP) | Không, chỉ là kiểm tra chéo |
| `internal` | Tổng mart khớp coverage của snapshot | Không |

Mỗi tham chiếu khai báo cost basis (billed cost), period basis (kỳ hoá đơn với Cost Explorer và GCP, tháng phát sinh với Azure Query API) và dung sai. Dung sai mặc định 0,5% tương đối, cấu hình được theo tenant (`reconciliation.tolerance`, tỷ lệ và số tuyệt đối), và được lưu cùng từng kết quả. Kết quả trạng thái: `passed`, `mismatch`, `partial`, `not_reconciled`, `unsupported`, `permission_denied`, `failed`. Thiếu tham chiếu không phải lỗi ingestion.

### 7. Tiền tệ

Mọi tổng đều tách theo tiền tệ ở database, API, dashboard, budget, anomaly, optimization, chargeback, báo cáo và trợ lý. Quy đổi là tuỳ chọn (P5): bảng tỷ giá có nguồn, ngày hiệu lực, phiên bản và lịch sử; giá trị gốc luôn được giữ; phép tính dùng decimal chính xác (ADR-0011).

Triển khai: bộ tỷ giá do tenant nhập (`ct.fx_rate_sets`, `ct.fx_rates`) là bất biến với role ứng dụng (chỉ `SELECT, INSERT`); sửa sai bằng phiên bản mới cùng tên và ngày hiệu lực. Quy đổi chỉ dùng tỷ giá trực tiếp của bộ được nêu tên trong request, tính chính xác, liệt kê tiền tệ thiếu tỷ giá thay vì bỏ qua. Không có nguồn tỷ giá tự động.

### 8. Governance và residency

Chính sách theo tenant (và theo nguồn khi cần) quyết định provider nào được đưa dữ liệu về cell AWS, Region lưu và xử lý, thời gian giữ dữ liệu thô và tổng hợp, và việc dùng trợ lý AI. Truyền dữ liệu Azure hoặc Google Cloud về AWS bị từ chối mặc định cho đến khi tenant cho phép; nguồn bị chặn trước khi có byte nào được đọc (`policy_blocked`).

Triển khai: chính sách theo tenant (`ct.tenant_data_policy`, có phiên bản và audit) với provider được phép, vị trí dữ liệu nguồn, Region xử lý, retention dữ liệu thô và tổng hợp, và cờ xử lý AI. `governance.Enforcer` chạy trước khi pipeline mở nguồn, và trước recommendations, metrics của Azure và Google Cloud. Retention chạy trong bước analyze dưới lease của tenant. Chính sách theo từng nguồn chưa có; vị trí của storage account Azure do khách khai báo, chưa được kiểm tra bằng API.

Xử lý tại phía nguồn (chỉ chuyển tổng hợp) chưa được triển khai. Điều kiện để mở rộng: có khách hàng không cho dữ liệu chi tiết rời cloud của họ; khi đó một collector chạy trong tài khoản khách sẽ chỉ gửi mart đã tổng hợp, dùng cùng interface `Collector`.

## Hệ quả

- Thêm provider mới chỉ cần một adapter, một normalizer theo schema version và các mục capability; logic nghiệp vụ không đổi.
- Cell dùng chung muốn đọc Azure và Google Cloud phải bật outbound identity federation cho tài khoản cell, tạo role cho từng tenant và cập nhật trust policy của role AWS khách hàng nếu chuyển sang tenant role.
- Truy vấn BigQuery tính phí vào project job của khách; giới hạn `max_bytes_billed` theo nguồn và dry run trước mỗi truy vấn.
- GCP chưa có tham chiếu đối soát độc lập; UI hiển thị "chưa đối soát" hoặc "đã kiểm tra chéo cùng nguồn".

## Điều kiện để chuyển sang "Chấp nhận"

ADR chuyển sang "Chấp nhận" khi các điểm sau được xác nhận trên tài khoản Azure và Google Cloud của khách đầu tiên:

1. Entra chấp nhận JWT RS256 của AWS outbound federation với audience tuỳ chỉnh, subject là ARN role tenant.
2. Google STS chấp nhận cùng JWT với audience tuỳ chỉnh và attribute condition theo `sub` và `aud`.
3. Claim `sub` của token khi gọi từ ECS task role là ARN của role (không phải ARN session). Ngày 2026-12-29, session của role Lambda và session AssumeRole (role có và không có IAM path) cho `sub` = ARN role gồm cả path; điểm này được xác nhận lại với task role ECS khi chạy cell.
4. Truy vấn trên linked dataset FOCUS chạy được với BigQuery Data Viewer trên dataset và Job User trên project job.
5. Manifest và layout export Azure thực tế khớp tài liệu (manifestVersion 2024-04-01).
6. Mẫu Bicep phía khách biên dịch và triển khai được; federated credential với audience tuỳ chỉnh được Entra chấp nhận.
7. Step Functions truyền được `TaskRoleArn` của tenant cho task ECS, và role đọc AWS của khách tin cậy role tenant đó.

## Phương án đã cân nhắc

| Phương án | Ưu | Nhược | Lý do không chọn |
|---|---|---|---|
| Chạy cell trên Azure/GCP | Dữ liệu không rời cloud nguồn | Nhân đôi IaC, vận hành, bảo mật | Chưa có nhu cầu; thiết kế vẫn mở cho việc này |
| Client secret / service account key | Đơn giản | Khoá dài hạn phải lưu và xoay vòng | Trái nguyên tắc keyless |
| API chi phí riêng của từng cloud thay cho export | Không cần cấu hình export | Mỗi API một mô hình, giới hạn tốc độ, khó tái tạo snapshot | Export FOCUS cho dữ liệu đầy đủ theo kỳ |
| Chuyển AWS sang FOCUS export của AWS | Đồng nhất nguồn | Đổi pipeline đang chạy đúng, rủi ro sai lệch | Không có lợi ích đủ lớn |
| Một bảng mart chứa mọi cột FOCUS | Truy vấn linh hoạt | Bảng phình to, chi phí lưu trữ và index | Gold Parquet giữ đủ cột |
| Loại trùng bằng hash dòng | Không cần cấu hình | Xoá nhầm dòng hợp lệ giống nhau | Coverage theo ô billing scope |
| Audience làm ranh giới duy nhất | Đơn giản | Một lỗi đọc nhầm nguồn là đủ để vượt rào | Thêm tenant role và kiểm tra Guard |
| SDK Azure và Google | Có sẵn retry, auth | Thêm nhiều dependency cho vài endpoint | REST tối giản |
