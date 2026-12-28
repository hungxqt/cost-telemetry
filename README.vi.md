# Cost Telemetry

[English](README.md) · **Tiếng Việt**

**Nền tảng FinOps cho AWS, triển khai riêng cho từng khách: chi phí, bất thường, tối ưu, chargeback và báo cáo, với quyền chỉ đọc vào account của khách.**

[![ci](https://github.com/hungxqt/cost-telemetry/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hungxqt/cost-telemetry/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-18-4169E1?logo=postgresql&logoColor=white)
![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)
![Terraform](https://img.shields.io/badge/Terraform-IaC-844FBA?logo=terraform&logoColor=white)

---

## Mục lục

- [Sản phẩm làm gì](#sản-phẩm-làm-gì)
- [Ảnh chụp màn hình](#ảnh-chụp-màn-hình)
- [Kiến trúc](#kiến-trúc)
- [Các quyết định thiết kế chính](#các-quyết-định-thiết-kế-chính)
- [Các giai đoạn](#các-giai-đoạn)
- [Công nghệ](#công-nghệ)
- [Chạy thử ở local](#chạy-thử-ở-local)
- [Kiểm thử và chất lượng](#kiểm-thử-và-chất-lượng)
- [Cấu trúc repo](#cấu-trúc-repo)
- [Tài liệu](#tài-liệu)
- [Bảo mật](#bảo-mật)
- [Quy tắc đóng góp](#quy-tắc-đóng-góp)
- [Giấy phép](#giấy-phép)

## Sản phẩm làm gì

| Khu vực | Chức năng |
|---|---|
| **Thu thập** | Đọc CUR 2.0 qua AWS Data Exports bằng role chỉ đọc có ExternalId riêng cho mỗi nguồn. Đối soát với Cost Explorer. Lấy tối đa 13 tháng |
| **Chuẩn hoá** | Chuyển CUR sang FOCUS bằng SQL trên DuckDB. Lake Parquet có manifest; mart theo ngày trong PostgreSQL |
| **Phân tích** | Tổng quan, Cost Explorer (nhóm và lọc theo account, dịch vụ, Region, tag), số tiền là decimal chính xác |
| **Ngân sách và bất thường** | Import ngân sách từ Excel, có version và maker-checker. Kết hợp quy tắc anomaly riêng với AWS Cost Anomaly Detection |
| **Tối ưu** | Đề xuất từ Cost Optimization Hub, có bằng chứng CloudWatch, không đếm trùng tiết kiệm. Độ phủ cam kết của usage compute và database. Hỏi owner, duyệt hành động, bàn giao CSV cho quy trình change của khách |
| **Chargeback** | Phân bổ theo account hoặc tag, đối soát hoá đơn, khoá kỳ thành version bất biến có mã băm, restatement, journal |
| **Báo cáo** | Báo cáo tháng và bảng chargeback dạng Excel, PDF (tiếng Việt) và gói bằng chứng ZIP có manifest SHA-256 |
| **Ticket** | SLA theo mức ưu tiên, checklist trước khi đóng, theo dõi kết quả sau D+1/D+7/D+30, rollback |
| **Thông báo** | E-mail (SES hoặc SMTP), webhook có ký HMAC, Microsoft Teams, EventBridge |
| **Trợ lý AI** (tuỳ chọn) | Hỏi đáp trên Amazon Bedrock trong Region của cell. Mọi con số trong câu trả lời phải lấy từ kết quả tool. Có guardrail, trần số câu hỏi và trần chi phí |
| **Quản trị và audit** | SSO OIDC, RBAC 6 vai trò, maker-checker, break-glass có thời hạn, audit hash chain có bản sao Object Lock |

Sản phẩm **không bao giờ thay đổi tài nguyên của khách**. Mọi quyền vào account của khách là quyền chỉ đọc.

## Ảnh chụp màn hình

Dữ liệu là dữ liệu giả: 100 account và 13 tháng CUR 2.0 sinh bằng `ingest sample`, kèm cost center, hoá đơn và một kỳ đã khoá.

| Tổng quan | Cost Explorer |
|---|---|
| ![Tổng quan: chi phí từ đầu tháng, chi phí theo ngày, dịch vụ và account lớn nhất](docs/images/vi-overview.png) | ![Cost Explorer: chi phí theo tháng, nhóm theo dịch vụ](docs/images/vi-explorer.png) |
| **Chargeback** | **Ticket** |
| ![Chargeback: cost center, đối soát hoá đơn và version đã duyệt](docs/images/vi-chargeback.png) | ![Ticket: SLA, checklist và dòng thời gian](docs/images/vi-tickets.png) |

<details>
<summary>Giao diện tối</summary>

<img src="docs/images/vi-overview-dark.png" alt="Màn Tổng quan ở giao diện tối">

</details>

<details>
<summary>Báo cáo tháng (PDF, trang 1)</summary>

<img src="docs/images/vi-report.png" width="560" alt="Báo cáo chi phí tháng dạng PDF với chargeback, chi phí theo dịch vụ và theo account">

</details>

## Kiến trúc

Mỗi khách chạy trong một **cell** riêng: một VPC, một DB và một lake. Cell nằm trong account do nhà cung cấp quản lý (Dedicated Cell) hoặc trong account của chính khách (Customer-Hosted Cell, chạy được không cần Internet qua VPC endpoint). Tenant context và Row Level Security có sẵn từ đầu, để sau này có thể thêm Pooled Cell (nhiều tenant dùng chung) mà không phải viết lại.

```mermaid
flowchart LR
    user([Người dùng]) -->|HTTPS| waf[WAF + ALB]
    waf --> api["api<br/>REST + SPA"]
    api --> pg[("PostgreSQL<br/>mart, workflow, audit<br/>RLS theo tenant")]
    worker["worker<br/>job, thông báo, báo cáo"] --> pg
    sfn[Step Functions] --> ingest["ingest<br/>collect → transform (DuckDB)<br/>→ mart → reconcile → analyze"]
    ingest --> lake[("S3 lake<br/>bronze / gold")]
    ingest --> pg
    ingest -->|"AssumeRole + ExternalId<br/>chỉ đọc"| customer[("Account AWS của khách<br/>CUR 2.0, Cost Explorer,<br/>Cost Optimization Hub, CloudWatch")]
    agent["agent (tuỳ chọn)<br/>Bedrock Converse + tool"] --> pg
    agent -->|in-Region| bedrock[Amazon Bedrock]
    worker --> notify([E-mail, webhook, Teams, EventBridge])
    pg -.->|"audit export mỗi giờ"| worm[("S3 Object Lock")]
```

Một repo, một module Go, năm entrypoint: `api`, `worker`, `ingest`, `agent`, `migrate`. Tất cả dùng chung một module Terraform `cell` cho mọi mô hình triển khai. Chi tiết ở [docs/architecture.md](docs/architecture.md) và các [ADR](docs/adr/README.md); bản tóm tắt tiếng Anh ở [docs/architecture.en.md](docs/architecture.en.md).

## Các quyết định thiết kế chính

- **Mỗi khách một cell, vẫn bật Row Level Security** ([ADR-0001](docs/adr/0001-cell-based-multi-tenancy.md)). Mỗi khách có mạng, DB, lake và KMS key riêng, sinh từ một module Terraform; mọi bảng của tenant vẫn có `tenant_id` và RLS. Cái giá là nhiều hạ tầng hơn cho mỗi khách. Đổi lại, cách ly không chỉ dựa vào code ứng dụng, và sau này thêm cell dùng chung không phải viết lại.
- **Mart tính sẵn, API không giữ trạng thái** ([ADR-0002](docs/adr/0002-stateless-api-precomputed-marts.md)). Pipeline ghi mart theo ngày vào PostgreSQL. API chỉ đọc mart, qua cache có khoá theo version dữ liệu của tenant, nên một lượt ingest mới đổi khoá trong vài giây. Màn hình mới phải khai báo chỉ số trong semantic layer trước. Đọc đạt p95 16 ms ở 100 request/giây trên 1,59 triệu dòng mart.
- **PostgreSQL làm hàng đợi job** ([ADR-0003](docs/adr/0003-async-jobs-and-orchestration.md)). Worker nhận job bằng `FOR UPDATE SKIP LOCKED` kèm lease, có retry và trạng thái `dead`. Sự kiện nghiệp vụ đi qua outbox ghi trong cùng transaction. Step Functions chỉ giữ thứ tự các bước pipeline; logic nằm trong Go và mỗi bước cũng chạy được bằng dòng lệnh. Trần throughput thấp hơn một broker riêng, đổi lại mỗi cell bớt một dịch vụ phải vận hành và bảo vệ.
- **DuckDB chỉ ở một chỗ** ([ADR-0004](docs/adr/0004-ingest-and-lake-format.md)). Chuyển CUR 2.0 sang FOCUS là SQL có version chạy trên DuckDB nhúng. Chỉ `ingest` build với CGO, và test kiến trúc chặn import DuckDB ở nơi khác. Các binary còn lại là Go thuần, build tĩnh.
- **Trợ lý AI không được tự đặt ra con số** ([ADR-0006](docs/adr/0006-llm-access.md)). Vòng lặp Bedrock Converse tự viết, nhỏ gọn, chạy trong Region của cell. Tool chạy theo tenant và quyền của người hỏi, đọc qua semantic layer, và mọi con số trong câu trả lời cuối phải khớp với kết quả tool.
- **Decimal chính xác từ đầu đến cuối** ([ADR-0011](docs/adr/0011-financial-numbers.md)). `money.Decimal` trong Go, `NUMERIC(38,10)` trong PostgreSQL, `DECIMAL(38,10)` trong DuckDB, số tiền trong JSON là chuỗi. Mọi phép chia và làm tròn ghi rõ scale và chế độ làm tròn, và test fail khi code nghiệp vụ dùng `float32`/`float64`.
- **Kỳ đã khoá là bất biến** ([ADR-0013](docs/adr/0013-reports-chargeback-tickets.md)). Khoá một tháng tạo một version chỉ được ghi thêm, có mã băm SHA-256 của nội dung, và phải do người thứ hai duyệt. Sửa sai là restatement kèm journal chênh lệch, không sửa tại chỗ; file báo cáo có mã băm nằm trong audit chain.

## Các giai đoạn

Sản phẩm được làm theo tám giai đoạn. Báo cáo của mỗi giai đoạn ghi phạm vi, quyết định và kết quả kiểm thử.

| Giai đoạn | Nội dung | Báo cáo |
|---|---|---|
| 0. Nền móng | Khung repo, cấu hình, RLS, OpenAPI, CI/CD, Terraform nền | [phase-0](docs/phase-0-report.md) |
| 1. Lát cắt đầu tiên | Collector CUR 2.0, transform FOCUS, mart, pipeline, Tổng quan và Cost Explorer | [phase-1](docs/phase-1-report.md) |
| 2. Bảo mật và đóng gói cell | SSO, phiên, RBAC, maker-checker, audit hash chain, WAF, Customer-Hosted | [phase-2](docs/phase-2-report.md) |
| 3. Ngân sách, anomaly, thông báo | Import Excel, quy tắc anomaly, outbox, kênh thông báo, break-glass | [phase-3](docs/phase-3-report.md) |
| 4. Telemetry và tối ưu | Cost Optimization Hub, bằng chứng CloudWatch, workflow owner, hành động | [phase-4](docs/phase-4-report.md) |
| 5. Trợ lý AI | Vòng lặp Converse, kiểm số, giới hạn, guardrail, bộ đánh giá | [phase-5](docs/phase-5-report.md) |
| 6. Báo cáo, chargeback, ticket | PDF/Excel, gói bằng chứng, khoá kỳ, restatement, journal, SLA | [phase-6](docs/phase-6-report.md) |
| 7. Sẵn sàng production | Load test, cache mart, diễn tập khôi phục có kiểm toàn vẹn, kiểm chứng NFR, phạm vi pentest, mô hình chi phí | [phase-7](docs/phase-7-report.md), [kiểm chứng NFR](docs/production-readiness.md) |

Load test với 100 account × 13 tháng (1,9 triệu dòng CUR, 1,59 triệu dòng mart), một task API và PostgreSQL 18: một lượt ingest đầy đủ mất 98 giây, API đọc đạt p95 16 ms ở 100 request/giây với 0 lỗi (371 ms khi cache còn trống). Cách đo và kết quả ở [docs/runbooks/load-test.md](docs/runbooks/load-test.md).

## Công nghệ

| Phần | Lựa chọn |
|---|---|
| Backend | Go là ngôn ngữ backend duy nhất ([ADR-0009](docs/adr/0009-language-and-runtime.md)). CGO chỉ dùng trong `ingest` (DuckDB) |
| Database | PostgreSQL 18, pgx, sqlc, goose; Row Level Security cho mọi bảng của tenant |
| Dữ liệu | Parquet trên S3; transform SQL trên DuckDB nhúng ([ADR-0004](docs/adr/0004-ingest-and-lake-format.md)) |
| Hàng đợi | Job trên PostgreSQL (`FOR UPDATE SKIP LOCKED`) và Step Functions cho pipeline ([ADR-0003](docs/adr/0003-async-jobs-and-orchestration.md)) |
| AI | Amazon Bedrock Converse với tool use, viết trực tiếp bằng Go; chỉ in-Region khi chưa có phê duyệt ([ADR-0006](docs/adr/0006-llm-access.md)) |
| Báo cáo | excelize (Excel), maroto (PDF) với font Noto Sans nhúng sẵn ([ADR-0013](docs/adr/0013-reports-chargeback-tickets.md)) |
| Frontend | React 19, TypeScript, Vite; SPA tĩnh do API phục vụ, type sinh từ OpenAPI. Bộ component và một stylesheet riêng (không dùng UI framework, không có inline style dưới CSP chặt), có giao diện sáng và tối |
| Hạ tầng | Terraform (module `cell`, `github-oidc`, `customer-read-role`, `state-backend`); ECS Fargate, RDS, S3, KMS, WAF |
| CI/CD | GitHub Actions với OIDC, action ghim theo SHA, image ghim theo digest |

## Chạy thử ở local

Cần Docker, Go 1.27 và Node.js. Không cần tài khoản AWS.

```sh
cp .env.example .env          # thay các placeholder <...> bằng mật khẩu chỉ dùng local
docker compose up --build     # postgres, migrate, api, worker, ingest-worker

# Tenant demo với 13 tháng CUR 2.0 giả
docker compose run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id demo -name Demo
docker compose run --rm ingest-worker /usr/local/bin/ingest sample -out /data/exports/sample-cur
docker compose run --rm ingest-worker /usr/local/bin/ingest source add -tenant demo -id sample \
  -export file:///data/exports/sample-cur -tag-keys user_project,user_environment
docker compose run --rm ingest-worker /usr/local/bin/ingest run -tenant demo

# Dữ liệu workflow mẫu: người dùng, cost center, kỳ đã khoá và duyệt, ngân sách, ticket, báo cáo
docker compose run --rm migrate /usr/local/bin/migrate seed-demo -tenant demo
```

Trên Linux và macOS, `make demo` chạy toàn bộ các lệnh trên. Mở `http://localhost:8080`. Ở chế độ `local`, mọi request là một người dùng phát triển có mọi quyền. Muốn thử maker-checker với hai người dùng thật (không cần IdP), xem phần break-glass trong [docs/development.md](docs/development.md).

Phát triển giao diện với hot reload: `cd web && npm ci && npm run dev`, rồi mở `http://localhost:5173`.

## Kiểm thử và chất lượng

```sh
make check              # gofmt, golangci-lint, unit test, build, sqlc diff, web, Terraform
make test-integration   # test với PostgreSQL thật trong Docker (testcontainers)
go run ./tools/loadtest -month 2026-11 -rate 20 -duration 60s   # load test (docs/runbooks/load-test.md)
```

CI chạy 11 job trên mỗi push và pull request:
- Go: gofmt, vet, golangci-lint, unit test, build có và không có CGO, govulncheck;
- integration test trên PostgreSQL thật;
- kiểm code sinh bởi sqlc;
- web: type khớp OpenAPI, lint, typecheck, test, build, npm audit;
- Terraform: fmt, validate, test với provider giả;
- build image `backend` và `ingest`;
- transform trên linux/arm64;
- Trivy (lỗ hổng, secret, cấu hình);
- actionlint;
- denylist.

Một số kiểm tra kiến trúc chạy như test: cấm `float32`/`float64` cho tiền, giới hạn nơi được import DuckDB và Bedrock, route và OpenAPI phải khớp nhau.

## Cấu trúc repo

```text
cmd/                 entrypoint: api, worker, ingest, agent, migrate
internal/
  platform/          cấu hình, log, trace, HTTP server, money (decimal)
  db/                migrations (goose), queries và code sinh (sqlc), RLS
  httpapi/           route, quyền, middleware bảo mật
  identity/ oidcauth/ rbac/ audit/
  cur/ transform/ lake/ pipeline/ cost/ semantic/
  budget/ anomaly/ events/ notify/
  optimize/ chargeback/ report/ ticket/ assistant/
  archtest/          test kiến trúc
api/openapi/         hợp đồng HTTP dùng chung Go ↔ TypeScript
web/                 SPA (React + TypeScript)
infra/modules/       cell, github-oidc, customer-read-role, state-backend
infra/stacks/        state-backend, ci-access, cell
deploy/customer/     template CloudFormation cho role chỉ đọc của khách
tools/loadtest/      công cụ load test (không nằm trong image)
docs/                tài liệu tiếng Việt: yêu cầu, kiến trúc, ADR, runbook, báo cáo
```

## Tài liệu

| Tài liệu | Nội dung |
|---|---|
| [requirements.md](docs/requirements.md) | Mục tiêu, người dùng, chức năng F01–F20, yêu cầu phi chức năng |
| [architecture.md](docs/architecture.md) | Thành phần, luồng chính, đa tenant, dữ liệu, bảo mật, vận hành |
| [architecture.en.md](docs/architecture.en.md) | Bản tóm tắt kiến trúc bằng tiếng Anh |
| [adr/](docs/adr/README.md) | 13 quyết định kiến trúc |
| [roadmap.md](docs/roadmap.md) | Giai đoạn, effort, rủi ro |
| [open-decisions.md](docs/open-decisions.md) | Quyết định đã chốt và còn mở |
| [development.md](docs/development.md) | Môi trường, chạy local, kiểm thử, cấu hình `CT_*`, triển khai lần đầu |
| [production-readiness.md](docs/production-readiness.md) | Cách kiểm từng yêu cầu phi chức năng và bằng chứng trong repo |
| [runbooks/](docs/runbooks) | SSO, thông báo, break-glass, trợ lý AI, khoá kỳ, ticket, load test, khôi phục, cài Customer-Hosted, sự cố bảo mật |

## Bảo mật

- Baseline ở [ADR-0008](docs/adr/0008-security-baseline.md):
  - TLS 1.3 ở ALB, WAF, KMS key riêng cho mỗi cell, xác thực IAM vào RDS;
  - không có ECS Exec, container chỉ đọc, image distroless ghim theo digest;
  - quyền IAM tối thiểu cho từng task.
- Chống CSRF, CSP chặt, cookie `Secure`/`HttpOnly`/`SameSite`. Mặc định từ chối với mọi route.
- Webhook chỉ gửi tới host trong allow-list, không theo redirect.
- Audit chỉ ghi thêm, có hash chain, bản sao WORM; `migrate verify-integrity` kiểm lại sau khi khôi phục.
- Báo cáo lỗ hổng: xem [SECURITY.md](SECURITY.md). Không mở issue công khai cho lỗ hổng.

## Quy tắc đóng góp

- Không đưa tên thương hiệu, tên khách hàng hay định danh liên quan vào bất kỳ file hoặc đường dẫn nào. CI kiểm bằng danh sách từ cấm nằm ngoài repo (`scripts/check-denylist.*`).
- Không có account ID, Region, tên miền hay secret thật trong repo. File mẫu dùng placeholder `<...>`.
- README có bản tiếng Anh (mặc định) và tiếng Việt; `docs/architecture.en.md` viết bằng tiếng Anh, các tài liệu khác trong `docs/` viết bằng tiếng Việt; code, comment, API, cấu hình, log và commit bằng tiếng Anh (D6).
- Mỗi quyết định kiến trúc là một ADR trong `docs/adr/`. Hạ tầng chỉ thay đổi qua Terraform.
- Số tài chính dùng `money.Decimal` và `NUMERIC`, không dùng số thực nhị phân ([ADR-0011](docs/adr/0011-financial-numbers.md)).

## Giấy phép

[MIT](LICENSE). Font Noto Sans nhúng trong `internal/report/fonts` dùng giấy phép SIL Open Font License 1.1 ([OFL.txt](internal/report/fonts/OFL.txt)).
