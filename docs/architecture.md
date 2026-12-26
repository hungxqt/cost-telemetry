# Kiến trúc

Trạng thái: bản nháp, chờ review. Quyết định chi tiết nằm ở [docs/adr/](adr/README.md).

## 1. Nguyên tắc

1. **Single-tenant first, multi-tenant ready.** Ưu tiên Dedicated Cell và Customer-Hosted Cell. Tenant context và RLS có từ đầu, nên mở được sang Pooled Cell mà không viết lại tầng dữ liệu (ADR-0001).
2. **Một ngôn ngữ backend.** Go cho toàn bộ backend, chạy theo kiểu modular monolith với nhiều entrypoint (ADR-0009).
3. **Tính trước, API chỉ đọc.** Pipeline tính số liệu vào mart; API không giữ trạng thái (ADR-0002).
4. **Việc dài chạy bất đồng bộ.** Hàng đợi job trên PostgreSQL; pipeline điều phối bằng Step Functions (ADR-0003).
5. **SQL cho phép biến đổi lớn.** Go điều phối, SQL trên engine phân tích làm phép biến đổi; không tự viết query engine (ADR-0004).
6. **Code tính số, LLM diễn giải.** Phép tính tài chính và chuyển trạng thái nằm trong Go hoặc SQL. Số tài chính là decimal chính xác (ADR-0006, ADR-0011).
7. **Bảo mật mặc định, mọi thứ bằng IaC, chạy được trong mạng hạn chế** (ADR-0008, ADR-0010).
8. **Đơn giản, đảo ngược được.** Chỉ thêm thành phần khi có số đo cho thấy cần.

## 2. Ngữ cảnh

```mermaid
flowchart LR
  user["Người dùng của tenant<br/>(FinOps, owner, Finance, vận hành)"]
  op["Vận hành nền tảng"]
  idp["IdP của khách<br/>(OIDC / SAML)"]
  sys["Cost Telemetry<br/>(một cell)"]
  aws["Account AWS của khách<br/>(payer, workload, log archive)"]
  bedrock["Amazon Bedrock<br/>(Region đã cấu hình)"]
  chan["Kênh thông báo<br/>(email, Teams, webhook, ITSM)"]

  user -->|HTTPS| sys
  op -->|Terraform, CLI| sys
  sys -->|đăng nhập liên kết| idp
  sys -->|AssumeRole chỉ đọc + ExternalId| aws
  sys -->|Converse, tuỳ chọn| bedrock
  sys -->|sự kiện| chan
```

## 3. Thành phần trong một cell

```mermaid
flowchart LR
  subgraph EDGE["Biên"]
    CF["CloudFront + WAF<br/>SPA tĩnh trên S3"]
    ALB["ALB HTTPS + WAF"]
  end
  subgraph CELL["Cell (VPC private, VPC endpoint, không cần NAT)"]
    API["cmd/api<br/>Fargate ARM64, ≥2 task"]
    WK["cmd/worker<br/>job trên PostgreSQL"]
    AG["cmd/agent<br/>Bedrock Converse + tool use"]
    MIG["cmd/migrate<br/>job trước mỗi deploy"]
    SCH["EventBridge Scheduler"]
    SF["Step Functions<br/>pipeline theo tenant"]
    ING["cmd/ingest<br/>collect · transform · mart"]
    LAKE[("S3 lake<br/>bronze / silver / gold")]
    PG[("PostgreSQL Multi-AZ<br/>mart · workflow · jobs · audit<br/>RLS · FTS + pgvector")]
    BUS["EventBridge bus<br/>tích hợp của khách"]
    CHAN["Kênh của tenant<br/>e-mail · webhook · Teams"]
    WORM[("S3 Object Lock<br/>bản sao audit")]
    UP[("S3 uploads<br/>GuardDuty Malware Protection")]
  end
  CF --> ALB --> API
  API --> PG
  WK --> PG
  AG --> PG
  MIG --> PG
  API -->|presigned URL| UP
  UP -->|sự kiện| SF
  SCH --> SF
  SF --> ING
  ING --> LAKE
  ING -->|dựng mart| PG
  PG -->|outbox| WK
  WK -->|notify.deliver| CHAN
  WK -->|PutEvents| BUS
  PG -.->|xuất định kỳ| WORM
```

Customer-Hosted Cell không có CloudFront: ALB dẫn thẳng tới `cmd/api`, và `cmd/api` phục vụ cả file tĩnh của SPA (ADR-0007).

## 4. Entrypoint và đóng gói

| Entrypoint | Vai trò | CGO | Chạy trên |
|---|---|---|---|
| `cmd/api` | HTTP API, xác thực, RBAC, đọc mart, nhận lệnh ghi, cấp presigned URL | Không | ECS service sau ALB |
| `cmd/worker` | Xử lý job: export audit, phát outbox, gửi thông báo, dọn dữ liệu hết hạn | Không | ECS service |
| `cmd/agent` | Trợ lý AI: hỏi đáp, giải thích, embedding. Chỉ chạy khi `CT_AI_ENABLED=true` | Không | ECS service, tuỳ chọn |
| `cmd/ingest` | Thu thập (AWS SDK, parquet-go), transform (SQL/DuckDB), dựng mart | Có, nếu dùng DuckDB (ADR-0004) | ECS task do Step Functions gọi |
| `cmd/migrate` | Migration (goose), kiểm RLS, `bootstrap-tenant` | Không | ECS task một lần trước mỗi deploy |

- Các entrypoint không CGO được đóng vào **một image** (`build/docker/backend.Dockerfile`, distroless static, non-root). Task definition chọn binary qua `command`, nên chỉ có một digest để promote.
- `cmd/ingest` có image riêng (distroless `cc`) nếu spike chọn DuckDB nhúng.
- Một entrypoint không mặc định là một ECS service. Ví dụ, `worker` và `agent` có thể chạy chung một task khi tải thấp.

## 5. Mã nguồn

Cấu trúc chi tiết ở ADR-0012.

```text
cmd/            wiring của từng entrypoint
internal/
  platform/     app, buildinfo, config, logging, telemetry, httpserver, money
  tenancy/      tenant ID và context
  db/           pgxpool, InTenant, migrate, kiểm RLS; migrations/, queries/, dbgen/ (sqlc)
  httpapi/      route + quyền, xác thực, middleware, lỗi RFC 9457, ETag
  jobs/         hàng đợi job trên PostgreSQL (ADR-0003)
  blob/, lake/  object store (S3, thư mục local); layout lake, manifest, CURRENT
  cur/          đọc Data Exports CUR 2.0
  transform/    DuckDB + SQL (CGO, chỉ cmd/ingest)
  cost/         nạp mart, truy vấn, đối soát Cost Explorer
  semantic/     metric và chiều; biên dịch truy vấn sang SQL tham số hoá
  pipeline/     collect → transform → mart → reconcile; khởi chạy Step Functions
  ingestctl/    API liệt kê và yêu cầu run mà không link DuckDB
  devdata/      dữ liệu CUR giả cho local và test
  assistant/    trợ lý AI: chính sách Region, lớp kiểm, tool, vòng lặp Converse, giới hạn, bộ đánh giá
  archtest/     test kiến trúc
api/openapi/    hợp đồng HTTP dùng chung Go ↔ TypeScript
web/            SPA
infra/          module và stack Terraform
```

Module nghiệp vụ được thêm khi có nghiệp vụ thật. Giai đoạn 3 thêm `internal/events` (outbox, dispatch, EventBridge), `internal/notify` (kênh, gửi e-mail/webhook/Teams), `internal/budget` (template Excel, version, duyệt, ngưỡng) và `internal/anomaly` (quy tắc, AWS Cost Anomaly Detection). Giai đoạn 4 thêm `internal/optimize` (đề xuất từ Cost Optimization Hub, bằng chứng CloudWatch, workflow owner, hành động và duyệt). Giai đoạn 5 hoàn thiện `internal/assistant` (luồng ở mục 6.4). Giai đoạn 6 thêm `internal/chargeback` (cost center, đối soát hoá đơn, khoá kỳ thành version bất biến, restatement, journal), `internal/report` (báo cáo Excel, PDF và gói bằng chứng, lịch tháng) và `internal/ticket` (SLA, checklist, theo dõi D+1/D+7/D+30, rollback); xem ADR-0013.

## 6. Luồng chính

### 6.1 Khởi tạo cell và onboarding nguồn
1. Vận hành chạy `infra/stacks/state-backend`, `infra/stacks/ci-access` và `infra/stacks/cell` cho account và môi trường đích.
2. Job `migrate up` tạo schema, rồi `migrate bootstrap-tenant` tạo tenant của khách.
3. Quản trị tạo nguồn. Hệ thống sinh ExternalId riêng cho nguồn đó.
4. Khách chạy template CloudFormation hoặc Terraform, tạo role chỉ đọc trust đúng role ingest của cell.
5. Hệ thống chạy lượt kiểm tra kết nối và ghi trạng thái từng quyền.

### 6.2 Ingest
1. Scheduler, hoặc sự kiện upload, khởi động state machine.
2. Với mỗi tenant, state machine chạy tuần tự:
   - **`ingest collect`:** assume role của khách, đọc phần dữ liệu mới, ghi `bronze` và `silver` bằng parquet-go.
   - **`ingest transform`:** chạy SQL có version trên DuckDB, ghi `gold/runs/<run_id>/` cùng `manifest.json`, sau đó mới đổi `gold/CURRENT`.
   - **`ingest mart`:** dựng mart trong PostgreSQL bằng một transaction cho mỗi lượt, trong tenant context.
   - **`ingest analyze`:** chạy quy tắc anomaly trên mart, đọc AWS Cost Anomaly Detection, kiểm ngưỡng ngân sách; phát sự kiện qua outbox.
3. Mỗi bước có retry và timeout. Lỗi đi vào nhánh báo SNS và ghi trạng thái lượt chạy. Mọi bước cũng chạy được bằng dòng lệnh khi phát triển local.

### 6.3 Đọc màn hình
SPA gọi `/api/*` qua ALB tới `cmd/api`. API làm các bước:
1. Xác thực phiên và kiểm quyền của route (mặc định từ chối).
2. Mở transaction trong tenant của phiên, đọc mart qua RLS.
3. Trả JSON. Số tiền ở dạng chuỗi decimal.

### 6.4 Trợ lý AI
1. API chạy lớp kiểm tất định và kiểm trần dùng (số câu mỗi người mỗi ngày, chi phí mỗi tenant mỗi tháng). Câu bị chặn được trả lời ngay. Câu hợp lệ được ghi cùng một tin nhắn `pending` (giữ quyền của người hỏi) và job `assistant.answer`, rồi API trả `202`. SPA đọc lại hội thoại tới khi tin nhắn hết `pending`.
2. `cmd/agent` nhận job và chạy vòng lặp Converse:
   - model trả yêu cầu tool, Go chạy tool trong tenant của job với quyền của người hỏi, trả `toolResult`;
   - lặp tới khi model nộp câu trả lời qua tool structured output, hoặc chạm trần vòng, token hay thời gian.
3. Go kiểm schema và đối chiếu mọi con số trong câu trả lời với kết quả tool, rồi lưu câu trả lời kèm nguồn trích dẫn. Mỗi câu hỏi ghi một dòng `assistant_usage` (token, chi phí ước tính, độ trễ, kết quả).
4. Model và Region theo chính sách của deployment. Không có fallback sang Region khác (ADR-0006).

### 6.5 Workflow và thông báo
Lệnh ghi (duyệt, trả lời, khoá kỳ) chạy trong một transaction gồm cập nhật trạng thái, ghi audit và ghi outbox. Khoá kỳ và restatement lưu các dòng của version trong một bảng mà role ứng dụng chỉ được đọc và thêm, kèm mã băm nội dung, nên số của mọi version tái tạo được (ADR-0013). Worker đọc outbox, tạo một lần gửi cho mỗi kênh của tenant khớp loại sự kiện và mức độ, gửi bằng job có retry, và phát sự kiện lên EventBridge bus của cell nếu bật. Notifier chạy trong worker thay vì Lambda (ADR-0003, ghi chú Giai đoạn 3).

### 6.6 Upload file
API cấp presigned URL vào `tenants/<tenant_id>/uploads/`. GuardDuty Malware Protection quét file, worker kiểm tra theo template, rồi file được chấp nhận kích hoạt một lượt ingest nhẹ.

## 7. Đa tenant và mô hình triển khai

| Mô hình | Ưu tiên | Cách ly |
|---|---|---|
| Dedicated Cell | Giai đoạn đầu | Account riêng do nhà cung cấp quản lý; KMS, mạng, DB riêng; RLS vẫn bật |
| Customer-Hosted Cell | Giai đoạn đầu | Như Dedicated, đặt trong account của khách; image sao chép vào ECR của cell; không phụ thuộc hạ tầng nhà cung cấp |
| Pooled Cell | Sau | RLS ở DB, IAM ABAC theo prefix S3, KMS theo cell |

**Tenant context:**
- Request lấy tenant từ phiên đăng nhập; job lấy tenant từ bản ghi job. Tenant không bao giờ lấy từ input tuỳ ý hay output của model.
- `db.InTenant` đặt `ct.tenant_id` cho riêng transaction. Kết nối không có tenant không đọc được dòng nào.
- `migrate up` từ chối hoàn tất nếu có bảng mang `tenant_id` mà chưa bật và ép RLS.

**Cấu hình tính năng:**
- Theo deployment: biến `CT_*` và biến Terraform.
- Theo tenant: bảng `ct.tenant_settings`.

## 8. Dữ liệu

```text
s3://<lake-bucket>/tenants/<tenant_id>/
  bronze/<source>/...            dữ liệu nguồn như nhận được
  silver/<table>/<partition>/    đã chuẩn hoá, incremental
  gold/runs/<run_id>/            bảng phục vụ của một lượt + manifest.json
  gold/CURRENT                   run_id đang hiệu lực, chỉ đổi sau khi lượt ghi xong
  uploads/<batch_id>/            file người dùng tải lên
```

- **PostgreSQL:**
  - schema `ct`;
  - bảng control plane (`tenants`) chỉ cho ứng dụng đọc;
  - bảng tenant có RLS;
  - mart `mart_*` có khoá `(tenant_id, run_id, …)`;
  - số tiền là `NUMERIC(38,10)`.
- **Schema:** migration SQL là nguồn gốc. sqlc sinh code Go type-safe; contract test bắt lệch giữa route và OpenAPI.
- **Vòng đời:** lifecycle S3 theo lớp dữ liệu; bản audit trong Object Lock theo thời hạn đã chốt (NFR-AUD).

## 9. Bảo mật

Chi tiết và danh sách kiểm soát đã có nằm ở ADR-0008. Các điểm chính:

- HTTPS bắt buộc, WAF, header bảo mật.
- SSO theo tenant; RBAC mặc định từ chối; maker-checker.
- KMS CMK theo cell; TLS tới DB; secret qua Secrets Manager.
- Binary tĩnh trên distroless non-root; role DB tách DML và DDL; không có ECS Exec ở `stg`/`prod`.
- VPC endpoint cho dịch vụ AWS; không cần NAT; không gọi ra ngoài AWS ở runtime.

## 10. Quan sát và vận hành

- **Log:** `slog` JSON có `service`, `environment`, `version`, `request_id`, `trace_id`, `span_id`, `tenant_id`. Access log ghi route pattern, không ghi path thô.
- **Trace:** OpenTelemetry. Mặc định chỉ propagation; `CT_TRACES_EXPORTER=otlp` xuất qua OTLP/HTTP (ADOT collector trong cell, hoặc Jaeger khi phát triển local).
- **Health:** `/healthz` (process sống), `/readyz` (kết nối DB).
- **Theo dõi:** SLO cho khả dụng API, độ trễ p95, độ mới dữ liệu theo tenant, tỷ lệ lượt ingest thành công, và số job `dead`. Alarm viết bằng IaC.
- **Runbook** cho: lượt ingest lỗi, Bedrock bị throttle, DB đầy, khôi phục PITR, xoay vòng ExternalId.

## 11. Môi trường và phát hành

Chi tiết ở ADR-0010.

- **Môi trường:** `dev`, `stg`, `prod`, hướng tới mỗi môi trường một account. `dev` và `stg` có thể chung account.
- **State:** độc lập theo cell và môi trường.
- **Build và promote:** build image một lần trên `main`, rồi promote cùng digest qua `dev → stg → prod`.
- **Quyền CI:** plan bằng role chỉ đọc; apply bằng role deploy trong GitHub environment có duyệt thủ công ở `prod`.
- **Thứ tự mỗi lần deploy:** `terraform apply` → `migrate up` → ECS blue/green → smoke test. Migration theo kiểu expand/contract; rollback bằng digest trước đó.
