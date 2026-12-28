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
- [Kiến trúc](#kiến-trúc)
- [Trạng thái](#trạng-thái)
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
| **Tối ưu** | Đề xuất từ Cost Optimization Hub, có bằng chứng CloudWatch, không đếm trùng tiết kiệm. Hỏi owner, duyệt hành động, bàn giao CSV cho quy trình change của khách |
| **Chargeback** | Phân bổ theo account hoặc tag, đối soát hoá đơn, khoá kỳ thành version bất biến có mã băm, restatement, journal |
| **Báo cáo** | Báo cáo tháng và bảng chargeback dạng Excel, PDF (tiếng Việt) và gói bằng chứng ZIP có manifest SHA-256 |
| **Ticket** | SLA theo mức ưu tiên, checklist trước khi đóng, theo dõi kết quả sau D+1/D+7/D+30, rollback |
| **Thông báo** | E-mail (SES hoặc SMTP), webhook có ký HMAC, Microsoft Teams, EventBridge |
| **Trợ lý AI** (tuỳ chọn) | Hỏi đáp trên Amazon Bedrock trong Region của cell. Mọi con số trong câu trả lời phải lấy từ kết quả tool. Có guardrail, trần số câu hỏi và trần chi phí |
| **Quản trị và audit** | SSO OIDC, RBAC 6 vai trò, maker-checker, break-glass có thời hạn, audit hash chain có bản sao Object Lock |

Sản phẩm **không bao giờ thay đổi tài nguyên của khách**. Mọi quyền vào account của khách là quyền chỉ đọc.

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

Một repo, một module Go, năm entrypoint: `api`, `worker`, `ingest`, `agent`, `migrate`. Tất cả dùng chung một module Terraform `cell` cho mọi mô hình triển khai. Chi tiết ở [docs/architecture.md](docs/architecture.md) và các [ADR](docs/adr/README.md).

## Trạng thái

Phần code của Giai đoạn 0–6 đã xong và được kiểm ở local và CI. Giai đoạn 7 (sẵn sàng production) đã làm xong phần không cần AWS. **Chưa có cell nào chạy trên AWS.**

| Giai đoạn | Nội dung | Báo cáo |
|---|---|---|
| 0. Nền móng | Khung repo, cấu hình, RLS, OpenAPI, CI/CD, Terraform nền | [phase-0](docs/phase-0-report.md) |
| 1. Lát cắt đầu tiên | Collector CUR 2.0, transform FOCUS, mart, pipeline, Tổng quan và Cost Explorer | [phase-1](docs/phase-1-report.md) |
| 2. Bảo mật và đóng gói cell | SSO, phiên, RBAC, maker-checker, audit hash chain, WAF, Customer-Hosted | [phase-2](docs/phase-2-report.md) |
| 3. Ngân sách, anomaly, thông báo | Import Excel, quy tắc anomaly, outbox, kênh thông báo, break-glass | [phase-3](docs/phase-3-report.md) |
| 4. Telemetry và tối ưu | Cost Optimization Hub, bằng chứng CloudWatch, workflow owner, hành động | [phase-4](docs/phase-4-report.md) |
| 5. Trợ lý AI | Vòng lặp Converse, kiểm số, giới hạn, guardrail, bộ đánh giá | [phase-5](docs/phase-5-report.md) |
| 6. Báo cáo, chargeback, ticket | PDF/Excel, gói bằng chứng, khoá kỳ, restatement, journal, SLA | [phase-6](docs/phase-6-report.md) |
| 7. Sẵn sàng production | Load test, cache mart, kiểm toàn vẹn sau khôi phục, checklist NFR. Còn cần AWS: diễn tập DR, pentest, review chi phí | [phase-7](docs/phase-7-report.md), [checklist](docs/production-readiness.md) |

Số đo local (100 account × 13 tháng, 1,59 triệu dòng mart): một lượt ingest đầy đủ mất 98 giây. API đọc đạt p95 16 ms ở 100 request/giây khi đã có cache, và 371 ms khi chưa có cache.

## Công nghệ

| Phần | Lựa chọn |
|---|---|
| Backend | Go là ngôn ngữ backend duy nhất ([ADR-0009](docs/adr/0009-language-and-runtime.md)). CGO chỉ dùng trong `ingest` (DuckDB) |
| Database | PostgreSQL 18, pgx, sqlc, goose; Row Level Security cho mọi bảng của tenant |
| Dữ liệu | Parquet trên S3; transform SQL trên DuckDB nhúng ([ADR-0004](docs/adr/0004-ingest-and-lake-format.md)) |
| Hàng đợi | Job trên PostgreSQL (`FOR UPDATE SKIP LOCKED`) và Step Functions cho pipeline ([ADR-0003](docs/adr/0003-async-jobs-and-orchestration.md)) |
| AI | Amazon Bedrock Converse với tool use, viết trực tiếp bằng Go; chỉ in-Region khi chưa có phê duyệt ([ADR-0006](docs/adr/0006-llm-access.md)) |
| Báo cáo | excelize (Excel), maroto (PDF) với font Noto Sans nhúng sẵn ([ADR-0013](docs/adr/0013-reports-chargeback-tickets.md)) |
| Frontend | React 19, TypeScript, Vite; SPA tĩnh do API phục vụ, type sinh từ OpenAPI |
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
```

Mở `http://localhost:8080`. Ở chế độ `local`, mọi request là một người dùng phát triển có mọi quyền. Muốn thử maker-checker với hai người dùng thật (không cần IdP), xem phần break-glass trong [docs/development.md](docs/development.md).

Phát triển giao diện với hot reload: `cd web && npm ci && npm run dev`, rồi mở `http://localhost:5173`.

## Kiểm thử và chất lượng

```sh
make check              # gofmt, golangci-lint, unit test, build, sqlc diff, web, Terraform (golangci-lint chỉ chạy ở local)
make test-integration   # test với PostgreSQL thật trong Docker (testcontainers)
go run ./tools/loadtest -month 2026-11 -rate 20 -duration 60s   # load test (docs/runbooks/load-test.md)
```

CI chạy 11 job trên mỗi push và pull request:
- Go: gofmt, vet, unit test, build có và không có CGO, govulncheck;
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
| [adr/](docs/adr/README.md) | 13 quyết định kiến trúc |
| [roadmap.md](docs/roadmap.md) | Giai đoạn, effort, rủi ro |
| [open-decisions.md](docs/open-decisions.md) | Quyết định đã chốt và còn mở |
| [development.md](docs/development.md) | Môi trường, chạy local, kiểm thử, cấu hình `CT_*`, triển khai lần đầu |
| [production-readiness.md](docs/production-readiness.md) | Trạng thái từng NFR và bằng chứng |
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
- README có bản tiếng Anh (mặc định) và tiếng Việt; tài liệu trong `docs/` viết bằng tiếng Việt; code, comment, API, cấu hình, log và commit bằng tiếng Anh (D6).
- Mỗi quyết định kiến trúc là một ADR trong `docs/adr/`. Hạ tầng chỉ thay đổi qua Terraform.
- Số tài chính dùng `money.Decimal` và `NUMERIC`, không dùng số thực nhị phân ([ADR-0011](docs/adr/0011-financial-numbers.md)).

## Giấy phép

Repo chưa có giấy phép. Khi chưa có file `LICENSE`, mọi quyền được bảo lưu: mã nguồn công khai để xem, nhưng chưa được cấp quyền sử dụng, sửa đổi hay phân phối lại.
