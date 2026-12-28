# Multi-cloud: AWS, Azure và Google Cloud

Tài liệu này mô tả cách Cost Telemetry đọc chi phí của ba cloud, cách dữ liệu được chuẩn hoá và bảo vệ, và những gì đã hoặc chưa được kiểm chứng. Quyết định kiến trúc nằm trong [ADR-0014](adr/0014-multi-cloud-data-providers.md).

## 1. Tổng quan

```mermaid
flowchart LR
  subgraph Customer["Tài khoản của khách hàng"]
    CUR["AWS Data Exports<br/>CUR 2.0 (S3)"]
    AZ["Azure Cost Management export<br/>FOCUS (Blob Storage)"]
    BQ["Cloud Billing FOCUS export<br/>(BigQuery linked dataset)"]
  end
  subgraph Cell["Cell Cost Telemetry (AWS)"]
    SFN["Step Functions<br/>một execution mỗi tenant"]
    ING["Task ingest<br/>(role của tenant)"]
    LAKE[("S3 lake<br/>bronze / gold")]
    PG[("PostgreSQL<br/>mart, snapshot, coverage<br/>RLS")]
    API["API + SPA"]
  end
  SFN --> ING
  ING -- "AssumeRole + ExternalId" --> CUR
  ING -- "JWT -> Entra -> token Storage" --> AZ
  ING -- "JWT -> Google STS -> BigQuery" --> BQ
  ING --> LAKE --> ING
  ING --> PG --> API
```

Hosting provider (nơi Cost Telemetry chạy) luôn là AWS trong phiên bản này. Data provider là bất kỳ cloud nào có adapter. Deployment model (shared SaaS, dedicated cell, cài trong tài khoản khách) không phụ thuộc hai khái niệm trên.

## 2. Ma trận tính năng

| Tính năng | AWS | Azure | Google Cloud |
|---|---|---|---|
| Nguồn dữ liệu | CUR 2.0 Parquet | Export FOCUS 1.0, 1.0r2, 1.2-preview (Parquet, CSV, CSV gzip) | FOCUS export (Preview), BigQuery |
| Xác thực | AssumeRole + ExternalId | Federated credential của managed identity | Workload Identity Federation (OIDC) |
| Đối soát | Cost Explorer (độc lập với file export) | Cost Management Query API, tuỳ chọn | Standard export: chỉ kiểm tra chéo cùng nguồn |
| Recommendations | Cost Optimization Hub | Azure Advisor (cost) | Recommender |
| Metrics tài nguyên | CloudWatch | Azure Monitor | Cloud Monitoring |
| Anomaly gốc | Cost Anomaly Detection | Không có API đọc; dùng bộ phát hiện nội bộ | Không dùng; bộ phát hiện nội bộ |
| Commitment coverage | Savings Plans, RI: compute và database | Reservations, savings plans: Virtual Machines | Không hỗ trợ: export không có cột commitment |
| Commitment utilization | Chưa | Chưa | Chưa |
| Tags | Resource tags (phân biệt hoa thường) | Tags (Azure không phân biệt hoa thường) | Labels (chữ thường) |
| Resource group | Không có | `x_ResourceGroupName` | Không có |
| ServiceCategory | Ánh xạ từ product code cho dịch vụ phổ biến | Có sẵn trong export | Ánh xạ từ tên dịch vụ cho dịch vụ phổ biến |

API `GET /api/v1/providers` trả về cùng ma trận này, kèm lý do cho từng ô "không hỗ trợ".

## 3. Mô hình dữ liệu

```mermaid
flowchart TB
  D["Delivery của một kỳ<br/>(execution CUR, run Azure, watermark GCP)"] --> S["source_snapshots<br/>schema, định dạng, số dòng"]
  S --> Q["data_quality_results"]
  S --> G["Gold FOCUS + mart file (S3)<br/>snapshot_id, normalization_version"]
  G --> C{"Coverage theo ô<br/>provider, billing account,<br/>sub account, kỳ, tiền tệ"}
  C -- published --> M["mart_cost_daily"]
  C -- shadowed / conflict --> SC["source_coverage<br/>(không vào mart)"]
  S --> T["snapshot_totals<br/>theo kỳ hoá đơn và tháng phát sinh"]
  T --> R["Đối soát"]
```

| Nhóm | Ở đâu |
|---|---|
| Danh tính và lineage: tenant, source, provider, kind, schema version, normalization version, run, snapshot | `source_snapshots`, `mart_cost_daily.snapshot_id`, manifest gold |
| Billing hierarchy: billing account, scope, sub account, kỳ hoá đơn, kỳ phát sinh | `data_sources.scope_type/scope_id`, `source_coverage`, mart |
| Dịch vụ và tài nguyên | Mart (service, category, region, resource group); chi tiết tài nguyên trong gold |
| Tài chính: billed, effective, list, contracted, tiền tệ, charge category và class, pricing category, số lượng | Mart (billed, effective, list, currency, category, class, pricing); gold (contracted, pricing currency, quantity) |
| Commitment | Gold (ID, type, status, category); mart (`commitment_scope`) |
| Allocation: tags, labels, resource group | Mart (`allocation_tags` theo key được chọn, `resource_group`) |

Quy ước giá trị trống: NULL ở tầng gold là "provider không cung cấp". Ở mart, `''` có cùng nghĩa. Chi phí trống không bao giờ thành 0: delivery bị từ chối ở bước kiểm tra chất lượng.

## 4. Danh tính và cô lập tenant

```mermaid
sequenceDiagram
  participant SFN as Step Functions
  participant T as Task ingest (role tenant A)
  participant STS as AWS STS (regional)
  participant E as Microsoft Entra
  participant B as Blob Storage (khách)
  SFN->>T: RunTask, TaskRoleArn = role tenant A
  T->>T: Guard: role của tiến trình = role tenant A?
  T->>STS: GetWebIdentityToken(aud = ct-src-…, RS256, 300 s, tag tenant/source)
  STS-->>T: JWT (iss = issuer tài khoản cell, sub = ARN role tenant A)
  T->>E: client_credentials + client_assertion = JWT
  E-->>T: access token (Storage)
  T->>B: List / Get (chỉ đọc)
```

Ba lớp bảo vệ:

1. Task của tenant A chạy bằng role của tenant A; chỉ role tenant được phép gọi `GetWebIdentityToken`, và chỉ cho audience `ct-src-*`.
2. Credential của khách tin đúng subject của tenant và đúng audience của nguồn.
3. Tenant, nguồn và audience lấy từ dữ liệu của tenant dưới RLS, không từ request.

Token được cache theo (tenant, nguồn, audience, đích), hết hạn trong vòng một giờ, không được log. Thông báo lỗi của Entra, Google, Blob và BigQuery được redact trước khi lưu.

## 5. Chống tính trùng

Một tenant có thể cấu hình hai nguồn chứa cùng chi phí, ví dụ export ở billing profile Azure và export ở một subscription thuộc profile đó, hoặc payer AWS và một linked account. Mỗi ô (provider, billing account, sub account, kỳ, tiền tệ) chỉ được một nguồn công bố:

| Tình huống | Kết quả |
|---|---|
| Ô chưa có trong mart | Nguồn mới công bố |
| Ô đã có từ nguồn khác, không có quy tắc | `conflict`: dòng mới không vào mart, sức khoẻ nguồn là `overlap_conflict`, dữ liệu cũ giữ nguyên |
| Có quy tắc `scope_authority` cho billing account hoặc sub account | Nguồn được chỉ định công bố; dòng của nguồn khác bị gỡ (`shadowed`) |
| Cùng delivery được nạp lại | Cùng snapshot, kết quả giống hệt |
| Delivery mới cho kỳ đã công bố | Snapshot mới thay snapshot cũ trong một transaction |
| Delivery lỗi | Snapshot `rejected`, snapshot đã công bố của kỳ giữ nguyên |

Đặt quy tắc: `ingest source authority -tenant T -provider azure -billing-account <id> -id <source> -reason "..."` hoặc `PUT /api/v1/sources/authorities`. Mọi nguồn của provider đó được nạp lại.

## 6. Đối soát

| Nguồn | Tham chiếu | Assurance | Kỳ so sánh | Chi phí |
|---|---|---|---|---|
| AWS | Cost Explorer `UnblendedCost` | provider_api | Kỳ hoá đơn | Billed |
| Azure | Cost Management Query API `ActualCost` | provider_api | Tháng phát sinh | Billed |
| Google Cloud | Standard usage cost export, `cost + credits` theo `invoice.month` | same_origin | Kỳ hoá đơn | Billed |

Chỉ kết quả `passed` với assurance `invoice` hoặc `provider_api` được hiển thị là "đã đối soát". Kiểm tra chéo cùng nguồn hiển thị là "đã kiểm tra chéo". Dung sai mặc định 0,5%, đổi được bằng setting `reconciliation.tolerance` (`{"ratio":"0.005","amount":"1.00"}`) và được lưu cùng từng kết quả.

## 7. Tiền tệ

Không cộng hai đơn vị tiền tệ. Mọi tổng của API, budget, anomaly, chargeback và báo cáo có trường `currency`. Dashboard chọn một tiền tệ, liệt kê các tiền tệ khác. Quy đổi tuỳ chọn dùng bảng tỷ giá có nguồn và phiên bản; xem `docs/multicloud.md` mục 10 khi bật.

## 8. Chi phí phát sinh

Không ghi giá dịch vụ cụ thể vì giá thay đổi theo Region và thời điểm. Các khoản cần biết:

| Khoản | Ai trả | Cách giảm |
|---|---|---|
| Đọc Blob Storage (operation và egress ra Internet) | Khách hàng (Azure) | Chỉ tải run mới của kỳ đã đổi; Parquet Snappy |
| Truy vấn BigQuery (bytes processed) | Project job của khách | Lọc theo `BillingPeriodStart`, chỉ đọc cột cần, dry run, `max_bytes_billed` |
| Egress GCP | Khách hàng | Như trên |
| Cost Management Query API, Cost Explorer | Cost Explorer tính phí theo request (khách AWS); Query API không tính phí nhưng có giới hạn tốc độ | Một lần mỗi lần chạy, chỉ khi bật đối soát |
| S3 lake, ECS, RDS, log | Nhà vận hành Cost Telemetry | Chỉ xử lý kỳ thay đổi, retention theo chính sách |

Log `bigquery delivery read` ghi `bytes_processed` và `bytes_billed` của từng truy vấn.

## 9. Kết nối nguồn

- Azure: [deploy/customer/azure/README.md](../deploy/customer/azure/README.md)
- Google Cloud: [deploy/customer/gcp/README.md](../deploy/customer/gcp/README.md)
- AWS: [deploy/customer/README.md](../deploy/customer/README.md)

## 10. Trạng thái kiểm chứng

| Hạng mục | Đã kiểm chứng bằng |
|---|---|
| Normalizer Azure (Parquet, CSV, CSV gzip), GCP, CUR | Dữ liệu tổng hợp, DuckDB thật, so tổng chính xác đến chữ số cuối |
| Snapshot, coverage, conflict, authority, idempotency, lỗi cô lập | Integration test với PostgreSQL thật |
| Federation (Entra, Google STS, impersonation), Blob, Query API, BigQuery | HTTP server giả lập trong test |
| Federation và export trên cloud thật | **Chưa**: cần sandbox Azure và GCP (xem ADR-0014, mục "Điều kiện để chuyển sang Chấp nhận") |
