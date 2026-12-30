# Kiến trúc

Quyết định chi tiết nằm ở [docs/adr/](adr/README.md). Bản tóm tắt tiếng Anh: [architecture.en.md](architecture.en.md).

## 1. Nguyên tắc

1. **Single-tenant first, multi-tenant ready.** Ưu tiên Dedicated Cell và Customer-Hosted Cell. Tenant context và RLS có từ migration đầu tiên, nên mở được sang Pooled Cell mà không viết lại tầng dữ liệu (ADR-0001).
2. **Một ngôn ngữ backend.** Go cho toàn bộ backend, chạy theo kiểu modular monolith với nhiều entrypoint (ADR-0009).
3. **Tính trước, API chỉ đọc.** Pipeline tính số liệu vào mart; API không giữ trạng thái (ADR-0002).
4. **Việc dài chạy bất đồng bộ.** Hàng đợi job trên PostgreSQL; pipeline điều phối bằng Step Functions (ADR-0003).
5. **SQL cho phép biến đổi lớn.** Go điều phối, SQL có version trên DuckDB nhúng làm phép biến đổi; không tự viết query engine (ADR-0004).
6. **Code tính số, LLM diễn giải.** Phép tính tài chính và chuyển trạng thái nằm trong Go hoặc SQL. Số tài chính là decimal chính xác (ADR-0006, ADR-0011).
7. **Bảo mật mặc định, mọi thứ bằng IaC, chạy được trong mạng hạn chế** (ADR-0008, ADR-0010).
8. **Đơn giản, đảo ngược được.** Chỉ thêm thành phần khi có số đo cho thấy cần.
9. **Mặc định chỉ đọc; thay đổi hạ tầng là uỷ quyền có kiểm soát.** Cell không bao giờ giữ role thay đổi được tài nguyên của khách. Chế độ Managed chỉ kích hoạt automation do khách sở hữu, sau phê duyệt của người cho từng thay đổi (ADR-0017).

## 2. Ngữ cảnh

```mermaid
flowchart LR
  user["Người dùng của tenant<br/>(FinOps, owner, Finance, vận hành)"]
  op["Vận hành nền tảng"]
  idp["IdP của khách<br/>(OIDC)"]
  sys["Cost Telemetry<br/>(một cell)"]
  aws["Account AWS của khách<br/>(payer, workload)"]
  bedrock["Amazon Bedrock<br/>(Region của cell)"]
  chan["Kênh thông báo<br/>(e-mail, Teams, webhook, EventBridge)"]

  user -->|HTTPS| sys
  op -->|Terraform, CLI| sys
  sys -->|đăng nhập liên kết| idp
  sys -->|AssumeRole chỉ đọc + ExternalId| aws
  sys -->|"token ngắn hạn, chỉ đọc"| others["Azure và Google Cloud của khách<br/>(export FOCUS)"]
  sys -->|Converse, tuỳ chọn| bedrock
  sys -->|sự kiện| chan
```

## 3. Thành phần trong một cell

```mermaid
flowchart LR
  ALB["ALB HTTPS + WAF"]
  subgraph CELL["Cell (VPC private, VPC endpoint, không cần NAT)"]
    API["cmd/api<br/>REST API + SPA, Fargate ARM64"]
    WK["cmd/worker<br/>job, outbox, thông báo, báo cáo"]
    AG["cmd/agent (tuỳ chọn)<br/>Bedrock Converse + tool"]
    MIG["cmd/migrate<br/>task một lần mỗi deploy"]
    SCH["EventBridge Scheduler"]
    SF["Step Functions<br/>pipeline theo tenant"]
    ING["cmd/ingest<br/>collect · transform · mart · reconcile · analyze"]
    LAKE[("S3 lake<br/>bronze / gold")]
    PG[("RDS PostgreSQL Multi-AZ<br/>mart · workflow · job · audit<br/>RLS theo tenant")]
    BUS["EventBridge bus<br/>tích hợp của khách"]
    CHAN["Kênh của tenant<br/>e-mail · webhook · Teams"]
    WORM[("S3 Object Lock<br/>bản sao audit")]
    CWL["CloudWatch Logs"]
    SNS["SNS alarm"]
  end
  ALB --> API --> PG
  WK --> PG
  AG --> PG
  MIG --> PG
  SCH --> SF --> ING
  ING --> LAKE
  ING -->|dựng mart| PG
  PG -->|outbox| WK
  WK -->|notify.deliver| CHAN
  WK -->|PutEvents| BUS
  WK -->|xuất mỗi giờ| WORM
  API -.-> CWL
  WK -.-> CWL
  ING -.-> CWL
  CWL -->|metric filter trên log alarm| SNS
```

Ở mọi mô hình triển khai, ALB dẫn thẳng tới `cmd/api`, và `cmd/api` phục vụ cả file tĩnh của SPA với CSP chặt (ADR-0007).

## 4. Entrypoint và đóng gói

| Entrypoint | Vai trò | CGO | Chạy trên |
|---|---|---|---|
| `cmd/api` | HTTP API, xác thực, RBAC, đọc mart, nhận lệnh ghi, phục vụ SPA | Không | ECS service sau ALB |
| `cmd/worker` | Job: export audit, phát outbox, gửi thông báo, sinh báo cáo, SLA và theo dõi ticket, dọn dữ liệu hết hạn | Không | ECS service |
| `cmd/agent` | Trợ lý AI: nhận job hỏi đáp. Chỉ chạy khi `CT_AI_ENABLED=true` | Không | ECS service, tuỳ chọn |
| `cmd/ingest` | Thu thập CUR 2.0, transform (SQL trên DuckDB), dựng mart, đối soát, phân tích | Có (DuckDB, ADR-0004) | ECS task do Step Functions gọi |
| `cmd/migrate` | Migration (goose), kiểm RLS, `bootstrap-tenant`, cấp break-glass, `verify-integrity` | Không | ECS task một lần trước mỗi deploy |

- Các entrypoint không CGO được đóng vào **một image** (`build/docker/backend.Dockerfile`, distroless static, non-root). Task definition chọn binary qua `command`, nên chỉ có một digest để promote.
- `cmd/ingest` có image riêng (distroless `cc`) vì cần CGO cho DuckDB. Test kiến trúc chặn import DuckDB ngoài `internal/transform`.

## 5. Mã nguồn

Cấu trúc chi tiết ở ADR-0012.

```text
cmd/            wiring của từng entrypoint
internal/
  platform/     app, buildinfo, config, logging, telemetry, httpserver, money
  tenancy/      tenant ID và context
  db/           pgxpool, InTenant, migrate, kiểm RLS; migrations/, queries/, dbgen/ (sqlc)
  httpapi/      route + quyền, xác thực, middleware, lỗi RFC 9457, ETag
  identity/ oidcauth/ rbac/ audit/ secretref/
                người dùng, phiên, OIDC, vai trò, maker-checker, break-glass, audit hash chain
  jobs/         hàng đợi job trên PostgreSQL (ADR-0003)
  events/       outbox, dispatch, EventBridge
  notify/       kênh thông báo, gửi e-mail/webhook/Teams
  blob/, lake/  object store (S3, thư mục local); layout lake, manifest, CURRENT
  cur/          đọc Data Exports CUR 2.0
  transform/    DuckDB + SQL (CGO, chỉ cmd/ingest)
  cost/         nạp mart, truy vấn, cache, đối soát Cost Explorer
  semantic/     metric và chiều; biên dịch truy vấn sang SQL tham số hoá
  pipeline/     collect → transform → mart → reconcile → analyze; khởi chạy Step Functions
  ingestctl/    API liệt kê và yêu cầu run mà không link DuckDB
  budget/       template Excel, version, duyệt, ngưỡng
  anomaly/      quy tắc, AWS Cost Anomaly Detection
  optimize/     Cost Optimization Hub, bằng chứng CloudWatch, workflow owner, hành động
  chargeback/   cost center, đối soát hoá đơn, khoá kỳ, restatement, journal
  report/       báo cáo Excel, PDF và gói bằng chứng, lịch tháng
  ticket/       SLA, checklist, theo dõi D+1/D+7/D+30, rollback
  playbook/     định nghĩa playbook, thư viện có sẵn, check, plan và mã băm, chính sách thực thi, state machine của execution (thuần, không I/O)
  remediation/  plan, phê duyệt gắn mã băm, execution, engine, connection, kill switch (ADR-0017); vào account khách chỉ qua interface Inspector và Executor
  assistant/    trợ lý AI: chính sách Region, lớp kiểm, tool, vòng lặp Converse, giới hạn, bộ đánh giá
  devdata/      dữ liệu CUR giả cho local và test
  archtest/     test kiến trúc
api/openapi/    hợp đồng HTTP dùng chung Go ↔ TypeScript
web/            SPA
infra/          module và stack Terraform
```

## 6. Luồng chính

### 6.1 Khởi tạo cell và onboarding nguồn
1. Vận hành chạy `infra/stacks/state-backend`, `infra/stacks/ci-access` và `infra/stacks/cell` cho account và môi trường đích.
2. Job `migrate up` tạo schema, rồi `migrate bootstrap-tenant` tạo tenant của khách.
3. Quản trị tạo nguồn bằng `ingest source add`. Lệnh này sinh ExternalId riêng cho nguồn đó.
4. Khách chạy template CloudFormation trong `deploy/customer`, tạo role chỉ đọc chỉ trust đúng role ingest của cell kèm ExternalId.

### 6.2 Ingest
1. EventBridge Scheduler khởi động state machine theo lịch của tenant.
2. Với mỗi tenant, state machine chạy tuần tự:
   - **`ingest collect`:** assume role của khách, sao chép file CUR 2.0 mới từ Data Exports vào `bronze`.
   - **`ingest transform`:** chạy SQL có version trên DuckDB, ghi `gold/runs/<run_id>/` cùng `manifest.json`, sau đó mới đổi `gold/CURRENT`.
   - **`ingest mart`:** dựng mart trong PostgreSQL bằng một transaction cho mỗi lượt, trong tenant context.
   - **`ingest reconcile`:** so mart với Cost Explorer (ngưỡng 0,5%).
   - **`ingest analyze`:** chạy quy tắc anomaly trên mart, đọc AWS Cost Anomaly Detection, kiểm ngưỡng ngân sách; phát sự kiện qua outbox.
3. Mỗi bước có retry và timeout. Lỗi đi vào nhánh đánh dấu lượt chạy thất bại. Mọi bước cũng chạy được bằng dòng lệnh khi phát triển local.
4. Nguồn Azure và Google Cloud đi qua cùng các bước (mục 12). Các nguồn được cô lập với nhau: nguồn lỗi, chồng lấn hoặc bị chính sách dữ liệu chặn được ghi vào sức khoẻ của nguồn, các nguồn khác vẫn chạy và lượt chạy kết thúc `partial`. Bước `analyze` cũng chạy retention theo chính sách của tenant. Execution có `mode = "check"` chỉ kiểm tra kết nối một nguồn.

### 6.3 Đọc màn hình
SPA gọi `/api/*` qua ALB tới `cmd/api`. API làm các bước:
1. Xác thực phiên và kiểm quyền của route (mặc định từ chối).
2. Mở transaction trong tenant của phiên, đọc mart qua RLS. Cache trong mỗi task API có khoá theo version dữ liệu của tenant phục vụ các lần đọc lặp lại.
3. Trả JSON. Số tiền ở dạng chuỗi decimal; truy vấn chi phí có ETag.

### 6.4 Trợ lý AI
1. API chạy lớp kiểm tất định và kiểm trần dùng (số câu mỗi người mỗi ngày, chi phí mỗi tenant mỗi tháng). Câu bị chặn được trả lời ngay. Câu hợp lệ được ghi cùng một tin nhắn `pending` (giữ quyền của người hỏi) và job `assistant.answer`, rồi API trả `202`. SPA đọc lại hội thoại tới khi tin nhắn hết `pending`.
2. `cmd/agent` nhận job và chạy vòng lặp Converse:
   - model trả yêu cầu tool, Go chạy tool trong tenant của job với quyền của người hỏi, trả `toolResult`;
   - lặp tới khi model nộp câu trả lời qua tool structured output, hoặc chạm trần vòng, token hay thời gian.
3. Go kiểm schema và đối chiếu mọi con số trong câu trả lời với kết quả tool, rồi lưu câu trả lời kèm nguồn trích dẫn. Mỗi câu hỏi ghi một dòng `assistant_usage` (token, chi phí ước tính, độ trễ, kết quả).
4. Model và Region theo chính sách của deployment. Không có fallback sang Region khác; dùng Geo hoặc Global cần phê duyệt bằng văn bản (ADR-0006).

### 6.5 Workflow và thông báo
Lệnh ghi (duyệt, trả lời, khoá kỳ) chạy trong một transaction gồm cập nhật trạng thái, ghi audit và ghi outbox. Thay đổi cần người thứ hai (cấp vai trò `tenant_admin` hoặc `approver`, version ngân sách, hành động tối ưu, version của kỳ) đi qua maker-checker. Khoá kỳ và restatement lưu các dòng của version trong một bảng mà role ứng dụng chỉ được đọc và thêm, kèm mã băm nội dung, nên số của mọi version tái tạo được (ADR-0013). Worker đọc outbox, tạo một lần gửi cho mỗi kênh của tenant khớp loại sự kiện và mức độ, gửi bằng job có retry, và phát sự kiện lên EventBridge bus của cell nếu bật. Notifier chạy trong worker thay vì Lambda (ADR-0003).

### 6.6 Import file ngân sách
Người dùng tải file `.xlsx` theo template lên API. API đọc file với giới hạn kích thước và giải nén, kiểm theo template, trả lỗi theo từng dòng nếu sai, rồi tạo version nháp; file gốc không được lưu, chỉ lưu SHA-256 (ADR-0008).

## 7. Đa tenant và mô hình triển khai

| Mô hình | Cách ly |
|---|---|
| Dedicated Cell | Account riêng do nhà cung cấp quản lý; KMS, mạng, DB riêng; RLS vẫn bật |
| Customer-Hosted Cell | Như Dedicated, đặt trong account của khách; image sao chép vào ECR của cell; không phụ thuộc hạ tầng nhà cung cấp |
| Pooled Cell | Nhiều tenant dùng chung một cell: RLS ở DB, prefix S3 theo tenant, KMS theo cell |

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
  bronze/<source_id>/cur2/billing_period=YYYY-MM/<execution_id>/   file nguồn như nhận được
  gold/runs/<run_id>/<table>/source=<source_id>/billing_period=YYYY-MM/
  gold/runs/<run_id>/manifest.json                                 bảng, số dòng, checksum
  gold/CURRENT                                                     run_id đang hiệu lực, chỉ đổi sau khi lượt ghi xong
```

- **PostgreSQL:**
  - schema `ct`;
  - bảng control plane (`tenants`) chỉ cho ứng dụng đọc;
  - bảng tenant có RLS;
  - mart `mart_*` có khoá `(tenant_id, run_id, …)`;
  - số tiền là `NUMERIC(38,10)`;
  - file báo cáo lưu trong `ct.report_files` cùng SHA-256 (ADR-0013).
- **Schema:** migration SQL là nguồn gốc. sqlc sinh code Go type-safe; contract test bắt lệch giữa route và OpenAPI.
- **Vòng đời:** lifecycle S3 dọn multipart dở và bản cũ; bản audit trong Object Lock giữ theo `audit_retention_days` (tối thiểu 365 ngày ở `stg` và `prod`, NFR-AUD).

## 9. Bảo mật

Chi tiết và danh sách kiểm soát nằm ở ADR-0008. Các điểm chính:

- HTTPS bắt buộc (TLS 1.3 ở ALB), WAF với AWS managed rules và giới hạn theo IP, header bảo mật và CSP chặt.
- SSO OIDC theo tenant (authorization code + PKCE + nonce); RBAC 6 vai trò, mặc định từ chối; maker-checker; break-glass có thời hạn với TOTP.
- KMS CMK theo cell; TLS tới DB có kiểm chứng chỉ; secret qua Secrets Manager.
- Binary tĩnh trên distroless non-root, ghim theo digest; container chỉ đọc; role DB tách DML và DDL; không có ECS Exec.
- VPC endpoint cho dịch vụ AWS; không cần NAT. Ra ngoài AWS chỉ khi tenant cấu hình webhook, Teams hoặc SMTP, và chỉ tới host trong allow-list, không theo redirect.
- Mặc định sản phẩm không thay đổi tài nguyên của khách, và cell không bao giờ giữ role có quyền đó. Khi deployment bật `managed` và khách opt-in, một role remediation riêng bắt đầu được automation đã ghim phiên bản trong account khách; mọi role khác của cell bị Deny trên trigger role (mục 13, ADR-0017).

## 10. Quan sát và vận hành

- **Log:** `slog` JSON có `service`, `environment`, `version`, `request_id`, `trace_id`, `span_id`, `tenant_id`. Access log ghi route pattern, không ghi path thô.
- **Trace:** OpenTelemetry. Mặc định chỉ propagation; `CT_TRACES_EXPORTER=otlp` xuất qua OTLP/HTTP (Jaeger khi phát triển local).
- **Health:** `/healthz` (process sống), `/readyz` (kết nối DB).
- **Alarm:** sự kiện cần người xử lý được ghi log với trường `alarm` (ví dụ `alarm=login_failure`). Metric filter của CloudWatch đếm chúng, alarm gửi tới SNS mã hoá KMS; dashboard theo cell. Danh sách alarm ở ADR-0008. Tất cả viết bằng IaC.
- **Runbook** trong [runbooks/](runbooks): SSO, thông báo, break-glass, trợ lý AI, khoá kỳ, ticket, Optimization Playbooks, load test, khôi phục, cài Customer-Hosted, sự cố bảo mật.

## 11. Môi trường và phát hành

Chi tiết ở ADR-0010.

- **Môi trường:** `dev`, `stg`, `prod`, hướng tới mỗi môi trường một account. `dev` và `stg` có thể chung account.
- **State:** độc lập theo cell và môi trường.
- **Build và promote:** `release.yml` build image một lần cho mỗi commit trên `main`; `deploy.yml` promote cùng digest qua `dev → stg → prod`.
- **Quyền CI:** plan bằng role chỉ đọc; apply bằng role deploy trong GitHub environment có duyệt thủ công ở `prod`.
- **Thứ tự mỗi lần deploy:** promote image theo digest → `terraform apply` → role DB → `migrate up` → ECS rolling update có circuit breaker, chờ service ổn định. Migration theo kiểu expand/contract; rollback bằng digest trước đó.

## 12. Đa cloud

Cell chạy trên AWS (hosting provider); cell dedicated cũng chạy được trên Azure ([ADR-0015](adr/0015-cloud-neutral-hosting-azure-cell.md)) và Google Cloud ([ADR-0016](adr/0016-gcp-cell.md)). Azure và Google Cloud là **data provider**: cell đọc dữ liệu chi phí của chúng. Deployment model (dedicated, pooled, customer-hosted) độc lập với cả hai. Quyết định ở [ADR-0014](adr/0014-multi-cloud-data-providers.md); chi tiết ở [multicloud.md](multicloud.md).

```mermaid
flowchart LR
  subgraph Providers["Data provider (adapter theo capability)"]
    A["aws: CUR 2.0"]
    Z["azure: FOCUS 1.0 / 1.0r2 / 1.2-preview"]
    G["gcp: FOCUS (BigQuery)"]
  end
  P{"Chính sách dữ liệu<br/>của tenant"} --> C["collect<br/>snapshot + kiểm tra chất lượng"]
  A --> P
  Z --> P
  G --> P
  C --> N["normalizer theo (kind, schema)<br/>DuckDB"]
  N --> V{"Coverage theo ô billing<br/>published / shadowed / conflict"}
  V --> M[("mart_cost_daily<br/>provider, service_category,<br/>resource_group, snapshot_id")]
  M --> R["Đối soát<br/>provider_api / same_origin"]
  M --> F["Overview, budget, anomaly,<br/>optimization theo provider"]
```

| Thành phần | Package |
|---|---|
| Mô tả provider, capability, trạng thái lỗi | `internal/provider`, `internal/provider/{aws,azure,gcp}` |
| Token ngắn hạn, cache, Guard | `internal/federation` |
| Quản lý nguồn, sức khoẻ, snapshot, coverage, authority | `internal/sources`, API `/api/v1/sources`, `/api/v1/providers` |
| Chính sách dữ liệu, retention | `internal/governance`, API `/api/v1/governance/policy` |
| Bộ tỷ giá, quy đổi | `internal/fx`, API `/api/v1/fx/rate-sets`, `/api/v1/cost/converted` |
| Tenant role, check mode, biến `federation` | `infra/modules/cell/federation.tf`, `pipeline.tf` |
| Template cho khách | `deploy/customer/azure`, `deploy/customer/gcp` |

## 13. Optimization Playbooks

Tính năng biến một đề xuất tối ưu thành thay đổi có kiểm soát ([ADR-0017](adr/0017-optimization-playbooks.md), thiết kế chi tiết ở [optimization-playbooks/design.md](optimization-playbooks/design.md)). Mặc định tắt.

```mermaid
flowchart LR
  F[Finding] --> A[Action<br/>maker-checker]
  A --> P[Plan bất biến<br/>plan_hash]
  P -->|assisted| H[Bàn giao cho quy trình change của khách]
  P -->|managed| E[Execution]
  E -->|role remediation| T[Trigger role của khách]
  T --> D[Automation của khách<br/>role thực thi của khách]
  H --> V[Xác minh: đọc lại tài nguyên]
  D --> V
  V --> S[Ticket: D+1, D+7, D+30]
```

- **Ba chế độ.** Chế độ hiệu lực là mức thấp hơn giữa deployment (`CT_REMEDIATION_MODE`: `off`, `assisted`, `managed`) và chính sách của tenant (`read_only`, `assisted`, `managed`). `managed` chỉ có ở cell trên AWS.
- **Ba đối tượng.** Action giữ vòng đời nghiệp vụ và phê duyệt như cũ. Plan là bản chụp bất biến của playbook, tham số, tài nguyên và thay đổi cụ thể; phê duyệt gắn với `plan_hash` và có hạn. Execution có state machine riêng; nó chỉ chạm Action ở hai điểm: apply thành công thì `implemented`, rollback thành công thì `rolled_back`.
- **Ba cổng trước một thay đổi managed.** API kiểm quyền, chính sách và phê duyệt; engine kiểm lại với dữ kiện vừa đọc từ tài nguyên; automation của khách tự kiểm kill switch, tag chấp thuận và trạng thái.
- **Nơi chạy.** Worker không vào account khách: nó khởi động state machine với `mode = "playbook"`. `inspect` và `verify` chạy bằng role ingest; `execute` chạy bằng role remediation.
- **Không tự thử lại.** Lần gọi provider có token idempotency; kết quả không rõ thành `unknown` và chỉ người giải quyết.

| Nội dung | Vị trí |
|---|---|
| Thư viện playbook, check, chính sách, state machine | `internal/playbook` |
| Dịch vụ, engine, job | `internal/remediation`, API `/api/v1/optimization/...` |
| Inspector và executor | `internal/provider/{aws,azure,gcp}` |
| Role remediation, nhánh `Playbook`, alarm | `infra/modules/cell/remediation.tf` |
| Template phía khách | `deploy/customer/remediation/{aws,azure,gcp}` |
| Vận hành | `docs/runbooks/optimization-playbooks.md` |
