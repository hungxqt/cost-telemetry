# Multi-cloud: AWS, Azure và Google Cloud

Tài liệu này mô tả cách Cost Telemetry đọc chi phí của ba cloud, cách dữ liệu được chuẩn hoá và bảo vệ, và cách kiểm thử. Quyết định kiến trúc nằm trong [ADR-0014](adr/0014-multi-cloud-data-providers.md).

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

Hosting provider (nơi Cost Telemetry chạy) là AWS, hoặc Azure ([ADR-0015](adr/0015-cloud-neutral-hosting-azure-cell.md), [runbook](runbooks/azure-cell.md)) và Google Cloud ([ADR-0016](adr/0016-gcp-cell.md), [runbook](runbooks/gcp-cell.md)) cho cell dedicated. Cell trên Azure đọc nguồn Azure của chính tenant Entra của nó bằng managed identity. Cell trên Google Cloud đọc nguồn Google Cloud bằng service account `ingest`, trực tiếp hoặc impersonate service account của nguồn; nguồn đó để trống `wif_provider`. Cell ngoài AWS báo `not_configured` cho nguồn của hai cloud còn lại; các nguồn đó cần cell chạy trên AWS. Data provider là bất kỳ cloud nào có adapter. Deployment model (shared SaaS, dedicated cell, cài trong tài khoản khách) không phụ thuộc hai khái niệm trên.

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

Không cộng hai đơn vị tiền tệ. Mọi tổng của API, budget, anomaly, chargeback và báo cáo có trường `currency`:

- Trang Tổng quan chọn tiền tệ có chi phí lớn nhất và liệt kê các tiền tệ khác (`currencies`); người dùng đổi tiền tệ bằng bộ chọn.
- Budget chỉ tính chi phí cùng tiền tệ với budget; chi phí tiền tệ khác của cùng phạm vi nằm trong `other_currencies`, không cộng vào `actual`.
- Anomaly được phát hiện riêng theo provider và tiền tệ.

Quy đổi là **tuỳ chọn** và không bao giờ thay số đã lưu:

| Quy tắc | Cách làm |
|---|---|
| Nguồn tỷ giá | Tenant tự nhập bộ tỷ giá (`POST /api/v1/fx/rate-sets`), mỗi bộ có tên, ngày hiệu lực, nguồn và phiên bản |
| Bất biến | Role ứng dụng chỉ có quyền `SELECT, INSERT` trên `fx_rate_sets` và `fx_rates`; sửa sai bằng phiên bản mới cùng tên và ngày hiệu lực |
| Chính xác | Tỷ giá `numeric(38,18)`; `converted = amount × rate` tính chính xác, chỉ làm tròn khi hiển thị |
| Chỉ tỷ giá trực tiếp | Không suy ra tỷ giá nghịch đảo hay tỷ giá chéo, vì đều phải làm tròn |
| Thiếu tỷ giá | Tiền tệ đó nằm trong `missing`, không được cộng; `complete = false` |
| Truy vết | Mỗi kết quả ghi rõ bộ tỷ giá (ID, tên, ngày hiệu lực, phiên bản, nguồn); tạo bộ tỷ giá được ghi audit |

`GET /api/v1/cost/converted?month=&to=&rate_set=` bắt buộc có `rate_set`. Trang Tổng quan chỉ hiện thẻ quy đổi khi tháng có nhiều tiền tệ và tenant đã có bộ tỷ giá.

## 8. Chính sách dữ liệu (governance)

Mỗi tenant có một chính sách dữ liệu (`ct.tenant_data_policy`, có phiên bản, mọi thay đổi ghi audit kèm giá trị trước và sau):

| Thiết lập | Mặc định | Tác dụng |
|---|---|---|
| `allowed_providers` | `["aws"]` | Dữ liệu chi phí của cloud nào được chép vào cell. **Azure và Google Cloud bị chặn đến khi quản trị viên tenant cho phép** |
| `source_locations` | trống (mọi nơi) | Vị trí dữ liệu nguồn được phép: region bucket AWS, region storage account Azure (khách khai báo), location dataset BigQuery. Khi có giới hạn, nguồn không rõ vị trí bị chặn |
| `processing_regions` | trống (mọi nơi) | Region AWS mà cell được xử lý dữ liệu của tenant |
| `raw_retention_days` | 400 | File gốc (bronze) của kỳ đã kết thúc quá số ngày này bị xoá |
| `aggregate_retention_months` | 37 | Gold, mart và coverage của kỳ cũ hơn bị xoá; tối thiểu 13 tháng để kỳ đã xoá không bao giờ được thu thập lại |
| `ai_processing` | bật | Trợ lý AI có được gửi dữ liệu chi phí tới mô hình |

```mermaid
flowchart LR
  P["Chính sách của tenant<br/>(RLS, có phiên bản)"] --> G{"Enforcer<br/>trước khi mở nguồn"}
  G -- "provider không được phép,<br/>region hoặc vị trí sai" --> B["policy_blocked<br/>không đọc, không chép"]
  G -- "được phép" --> C["Thu thập"]
  P --> R["Retention<br/>trong bước analyze"]
  R --> L["Xoá bronze cũ"]
  R --> M["Gỡ kỳ cũ khỏi manifest,<br/>xoá mart và gold"]
  P --> A{"Trợ lý AI"}
  A -- "ai_processing = false" --> X["Từ chối, không gọi mô hình"]
```

- Pipeline gọi `Enforcer.Allow` trước khi mở nguồn; nguồn bị chặn không được đọc, sức khoẻ là `policy_blocked`, các nguồn khác vẫn chạy. Recommendations và metrics của Azure, Google Cloud cũng tuân theo chính sách.
- Retention chạy trong bước `analyze`, dưới lease của tenant: gỡ kỳ hết hạn khỏi manifest gold trước (người đọc không bao giờ thấy file sắp bị xoá), rồi xoá mart, coverage và object gold, ghi kết quả vào `retention_runs`. Kỳ đã chốt chargeback và audit log giữ theo retention riêng.
- Tắt một nguồn: ngừng thu thập, dữ liệu đã công bố giữ đến khi retention xoá. Khách thu hồi quyền ở phía cloud của họ bất kỳ lúc nào; không có bí mật nào cần thu hồi.
- Đổi chính sách: `PUT /api/v1/governance/policy` (quyền `governance:manage`, chỉ tenant admin; cần `expected_version` để không ghi đè thay đổi của người khác), `ingest policy set`, hoặc tab **Chính sách dữ liệu** trên trang Nguồn dữ liệu.

## 9. Chi phí phát sinh

Không ghi giá dịch vụ cụ thể vì giá thay đổi theo Region và thời điểm. Các khoản cần biết:

| Khoản | Ai trả | Cách giảm |
|---|---|---|
| Đọc Blob Storage (operation và egress ra Internet) | Khách hàng (Azure) | Chỉ tải run mới của kỳ đã đổi; Parquet Snappy |
| Truy vấn BigQuery (bytes processed) | Project job của khách | Lọc theo `BillingPeriodStart`, chỉ đọc cột cần, dry run, `max_bytes_billed` |
| Egress GCP | Khách hàng | Như trên |
| Cost Management Query API, Cost Explorer | Cost Explorer tính phí theo request (khách AWS); Query API không tính phí nhưng có giới hạn tốc độ | Một lần mỗi lần chạy, chỉ khi bật đối soát |
| S3 lake, ECS, RDS, log | Nhà vận hành Cost Telemetry | Chỉ xử lý kỳ thay đổi, retention theo chính sách |

Log `bigquery delivery read` ghi `bytes_processed` và `bytes_billed` của từng truy vấn.

## 10. Hạ tầng

Module Terraform `infra/modules/cell` có biến `federation` (`enabled`, `issuer`, `isolation`, `tenants`):

- `tenant_role` (bắt buộc cho cell pooled ngoài dev): mỗi tenant có role `<prefix>-<cell>-<env>-t-<tenant>`; Step Functions truyền role đó làm `TaskRoleArn` cho mọi bước, cả `CheckSource` và `MarkFailed`. Role chỉ đọc ghi prefix lake `tenants/<tenant>/`, và chỉ nó được gọi `sts:GetWebIdentityToken` với audience `ct-src-*`, RS256, tối đa 300 giây.
- `shared` (dev, cell dedicated hoặc customer-hosted): role ingest của cell xin token với cùng giới hạn.
- Execution có `mode = "check"` chỉ chạy `ingest check-source`, không giữ lease, không tạo run.
- Output `tenant_ingest_role_arns` và `federation_subject_template` cho người vận hành gửi khách.

Mẫu phía khách: [Bicep cho Azure](../deploy/customer/azure/cost-read.bicep), [Terraform cho Google Cloud](../deploy/customer/gcp/cost-read.tf). Vận hành: [runbook](runbooks/multicloud-sources.md).

## 11. Kết nối nguồn

- Azure: [deploy/customer/azure/README.md](../deploy/customer/azure/README.md)
- Google Cloud: [deploy/customer/gcp/README.md](../deploy/customer/gcp/README.md)
- AWS: [deploy/customer/README.md](../deploy/customer/README.md)

## 12. Kiểm thử

| Phạm vi | Test |
|---|---|
| Normalizer Azure (Parquet, CSV, CSV gzip), GCP, CUR; tổng chính xác đến chữ số cuối | `TestMultiCloudPipelineIsExactAndIdempotent`, `TestAzureCSVExportsMatchParquet` (DuckDB) |
| Snapshot, coverage, conflict, authority, idempotency, lỗi cô lập | `TestOverlappingSourcesAreNeverCountedTwice`, `TestFailedSourceKeepsPublishedDataAndOthersContinue` (PostgreSQL, DuckDB) |
| Chính sách dữ liệu, retention, quy đổi tiền tệ, chặn AI | `TestDataPolicyBlocksCrossCloudTransferUntilAllowed`, `TestRetentionRemovesExpiredRawFilesAndAggregates`, `TestRateSetsAreImmutableVersionedAndConvertExactly`, `TestAskAnswerAndLimits` |
| Federation (Entra, Google STS, impersonation), Blob, Query API, BigQuery, Advisor, Recommender, Monitor | `internal/federation`, `internal/provider/azure`, `internal/provider/gcp` |
| Terraform cell (tenant role, check mode, biến federation), mẫu Google Cloud | `infra/modules/cell/tests`, `deploy/customer/gcp/tests` (`terraform test`) |
| Demo cục bộ ba cloud | `make demo` |

## 13. Mô hình mối đe doạ

| Mối đe doạ | Kiểm soát | Bằng chứng | Rủi ro còn lại |
|---|---|---|---|
| Truy cập chéo tenant: task của tenant A đọc nguồn của tenant B | Task chạy bằng role của tenant (`TaskRoleArn`); `federation.Guard` so role của tiến trình với tenant trước khi xin token; nguồn đọc dưới RLS | `TestGuardRefusesAnotherTenantsRole`, test Terraform `federation_runs_each_tenant_as_its_own_role` | Kết nối DB vẫn dùng `ct_app` chung; cô lập DB dựa vào RLS và tenant context của ứng dụng |
| Confused deputy: khách B cấu hình nguồn trỏ vào identity của khách A | Audience `ct-src-<128 bit>` do server sinh, riêng từng nguồn; credential của A chỉ tin subject của A và audience của nguồn A | `TestValidateGeneratesIdentifiers`, `TestAWSIssuerValidatesRequestAndClassifiesErrors` | Khách phải cấu hình đúng cả ba giá trị; sai subject chỉ dẫn đến từ chối, không dẫn đến truy cập |
| Replay token | Token 300 giây, RS256, audience riêng, chỉ qua TLS, không bao giờ log hay lưu (kiểu `Token` không in được giá trị) | `TestEntraNeverLeaksTheAssertion`, `TestRedact`, `TestAWSIssuerRequestAndCache` | Token bị lộ trong 5 phút vẫn dùng được với đúng nguồn đó |
| Lộ bí mật | Không có client secret, key JSON hay access key nào được lưu cho Azure hay Google Cloud; lỗi của provider được redact trước khi lưu | Bảng `data_source_azure` và `data_source_gcp` không có cột bí mật; review mã | Không áp dụng cho AWS ExternalId (không phải bí mật) |
| Cấu hình độc hại, SSRF | Endpoint dựng từ tên đã kiểm định dạng (storage account, container, project, dataset); không nhận URL tuỳ ý; HTTP client không theo redirect, có timeout; nguồn `file://` chỉ có trong local | `TestValidateRejectsUnsafeInput`, `TestHTTPClientDoesNotFollowRedirects` | — |
| Thay nguồn dữ liệu: manifest trỏ ra ngoài export, hoặc delivery giả | Manifest chỉ được liệt kê file trong thư mục export; snapshot ghi delivery ID, số dòng và hash; kiểm tra chất lượng trước khi công bố | `TestManifestCannotPointOutsideTheExport`, test pipeline | Khách có quyền ghi vào container của chính họ thì có thể sửa dữ liệu của chính họ |
| File hỏng hoặc cố tình làm sai | Schema không có normalizer bị từ chối (`schema_unsupported`); kiểm tra chất lượng (cột bắt buộc, tiền trống, tổng); snapshot lỗi không thay snapshot đã công bố | `TestFailedSourceKeepsPublishedDataAndOthersContinue`, `TestMultiCloudPipelineIsExactAndIdempotent` | — |
| Cạn tài nguyên | Giới hạn kích thước delivery (mặc định 50 GiB), giới hạn đọc response (1 đến 256 MiB tuỳ API), dry run và `maximumBytesBilled` cho BigQuery, look-back 13 tháng, lease và timeout từng bước | `TestQueryCostLimit`, cấu hình pipeline | Một tenant lớn vẫn chiếm hết task ingest của cell trong thời gian chạy |
| Mất tenant context | `ct.current_tenant_id()` trả NULL khi chưa đặt, nên policy RLS không khớp dòng nào; job mang tenant; retention và chính sách đọc trong transaction của tenant | Test RLS trong `internal/db`, integration test `governance` | — |
| Chép dữ liệu trái chính sách | `governance.Enforcer` chặn trước khi mở nguồn; Azure và Google Cloud bị chặn mặc định; recommendations và metrics cũng bị chặn | `TestDataPolicyBlocksCrossCloudTransferUntilAllowed` | Vị trí storage Azure do khách khai báo, chưa được xác minh bằng API |
