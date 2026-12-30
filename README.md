# Cost Telemetry

**English** · [Tiếng Việt](README.vi.md)

**A FinOps platform that reads cost data from AWS, Azure and Google Cloud: cost, anomalies, optimization, chargeback and reporting, with read-only access to the customer's accounts.** Cells run on AWS; a dedicated cell can also run in the customer's Azure subscription ([ADR-0015](docs/adr/0015-cloud-neutral-hosting-azure-cell.md), [runbook](docs/runbooks/azure-cell.md)) or Google Cloud project ([ADR-0016](docs/adr/0016-gcp-cell.md), [runbook](docs/runbooks/gcp-cell.md)). The multi-cloud design is in [docs/multicloud.md](docs/multicloud.md).

[![ci](https://github.com/hungxqt/cost-telemetry/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/hungxqt/cost-telemetry/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-18-4169E1?logo=postgresql&logoColor=white)
![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)
![Terraform](https://img.shields.io/badge/Terraform-IaC-844FBA?logo=terraform&logoColor=white)

---

## Contents

- [What it does](#what-it-does)
- [Screenshots](#screenshots)
- [Architecture](#architecture)
- [Key design decisions](#key-design-decisions)
- [Delivery phases](#delivery-phases)
- [Technology](#technology)
- [Run it locally](#run-it-locally)
- [Testing and quality](#testing-and-quality)
- [Repository layout](#repository-layout)
- [Documentation](#documentation)
- [Security](#security)
- [Contribution rules](#contribution-rules)
- [License](#license)

## What it does

| Area | Capabilities |
|---|---|
| **Collection** | AWS: CUR 2.0 through Data Exports with a read-only role and a separate ExternalId for each source, reconciled with Cost Explorer. Azure: Cost Management FOCUS exports in Blob Storage, read through a managed identity that trusts a short-lived token, optionally reconciled with the Query API. Google Cloud: the FOCUS export in BigQuery through Workload Identity Federation, with dry runs and a byte limit on every query. No stored secrets for any cloud. Up to 13 months of history |
| **Normalization** | Converts CUR and the FOCUS exports to one FOCUS model with versioned SQL on DuckDB. Every delivery is a snapshot with quality checks; overlapping sources are detected and never counted twice. Parquet lake with manifests; daily mart in PostgreSQL |
| **Analysis** | Overview and Cost Explorer (group and filter by cloud, account, service, service category, Region, tag); amounts are exact decimals, and different currencies are never added |
| **Budgets and anomalies** | Budget import from Excel, with versions and maker-checker approval. Custom anomaly rules combined with AWS Cost Anomaly Detection |
| **Optimization** | Recommendations from Cost Optimization Hub, Azure Advisor and Google Cloud Recommender, with CloudWatch, Azure Monitor or Cloud Monitoring evidence, without double-counting savings. Commitment coverage of AWS compute and database usage and Azure virtual machines. Owner questions, action approval, and a CSV hand-off to the customer's change process |
| **Chargeback** | Allocation by account or tag, invoice reconciliation, period close into immutable versions with content hashes, restatements, journals |
| **Reports** | Monthly reports and chargeback statements as Excel, PDF (with Vietnamese text) and a ZIP evidence pack with a SHA-256 manifest |
| **Tickets** | SLA by priority, a checklist before closing, result checks after D+1/D+7/D+30, rollback |
| **Notifications** | E-mail (SES or SMTP), HMAC-signed webhooks, Microsoft Teams, EventBridge |
| **AI assistant** (optional) | Questions and answers on Amazon Bedrock in the cell's Region. Every number in an answer must come from a tool result. Guardrail, question limits and a cost cap |
| **Administration and audit** | OIDC single sign-on, RBAC with 6 roles, maker-checker, time-limited break-glass access, an audit hash chain with an Object Lock copy |
| **Data governance** | A versioned, audited data policy per tenant: Azure and Google Cloud data is copied only once the tenant allows it, allowed data locations and processing Regions, retention of raw files and aggregates, and whether the assistant may process cost data. Optional currency conversion with immutable, versioned rate sets that keeps the original amounts |

The product **never changes customer resources**. All access to customer accounts is read-only.

## Screenshots

The data is synthetic: 100 accounts and 13 months of CUR 2.0 from `ingest sample`, with cost centers, an invoice and a closed period. The screenshots predate the Azure and Google Cloud sources.

| Overview | Cost Explorer |
|---|---|
| ![Overview: month-to-date cost, daily cost, top services and accounts](docs/images/en-overview.png) | ![Cost Explorer: monthly cost grouped by service](docs/images/en-explorer.png) |
| **Chargeback** | **Tickets** |
| ![Chargeback: cost centers, invoice reconciliation and an approved period version](docs/images/en-chargeback.png) | ![Tickets: SLA, checklist and timeline](docs/images/en-tickets.png) |

<details>
<summary>Dark theme</summary>

<img src="docs/images/en-overview-dark.png" alt="Overview in the dark theme">

</details>

<details>
<summary>Monthly report (PDF, page 1)</summary>

<img src="docs/images/en-report.png" width="560" alt="Monthly cost report PDF with chargeback, service and account breakdowns">

</details>

## Architecture

Each customer runs in its own **cell**: one VPC, one database and one data lake. A cell runs either in an account managed by the provider (Dedicated Cell) or in the customer's own account (Customer-Hosted Cell, which also works without Internet access through VPC endpoints). Tenant context and Row Level Security are built in from the start, so shared multi-tenant cells (Pooled Cell) can be added later without a rewrite.

```mermaid
flowchart LR
    user([Users]) -->|HTTPS| waf[WAF + ALB]
    waf --> api["api<br/>REST + SPA"]
    api --> pg[("PostgreSQL<br/>mart, workflow, audit<br/>RLS per tenant")]
    worker["worker<br/>jobs, notifications, reports"] --> pg
    sfn[Step Functions] --> ingest["ingest<br/>collect → transform (DuckDB)<br/>→ mart → reconcile → analyze"]
    ingest --> lake[("S3 lake<br/>bronze / gold")]
    ingest --> pg
    ingest -->|"AssumeRole + ExternalId<br/>read-only"| customer[("Customer AWS accounts<br/>CUR 2.0, Cost Explorer,<br/>Cost Optimization Hub, CloudWatch")]
    ingest -->|"short-lived token<br/>read-only"| azure[("Customer Azure<br/>FOCUS export, Advisor, Monitor")]
    ingest -->|"short-lived token<br/>read-only"| gcp[("Customer Google Cloud<br/>BigQuery FOCUS export,<br/>Recommender, Monitoring")]
    agent["agent (optional)<br/>Bedrock Converse + tools"] --> pg
    agent -->|in-Region| bedrock[Amazon Bedrock]
    worker --> notify([E-mail, webhooks, Teams, EventBridge])
    pg -.->|"hourly audit export"| worm[("S3 Object Lock")]
```

One repository, one Go module, five entrypoints: `api`, `worker`, `ingest`, `agent`, `migrate`. Cells on AWS use the Terraform module `cell` for every deployment model; dedicated cells on Azure use `cell-azure`, and on Google Cloud `cell-gcp`. Details are in the English [architecture overview](docs/architecture.en.md); the full design documents and [ADRs](docs/adr/README.md) are in Vietnamese.

## Key design decisions

- **One cell per customer, with Row Level Security anyway** ([ADR-0001](docs/adr/0001-cell-based-multi-tenancy.md)). Each customer gets its own network, database, lake and KMS key from one Terraform module, and every tenant table still carries `tenant_id` with RLS. The cost is more infrastructure per customer. In return, isolation does not depend on application code alone, and shared cells can be added later without a rewrite.
- **Precomputed marts behind a stateless API** ([ADR-0002](docs/adr/0002-stateless-api-precomputed-marts.md)). The pipeline writes daily marts into PostgreSQL. The API only reads them, through a cache keyed by the tenant's data version, so a new ingest run changes the key within seconds. A new screen needs a metric in the semantic layer first. Reads stay at p95 16 ms at 100 requests per second over 1.59 million mart rows.
- **PostgreSQL as the job queue** ([ADR-0003](docs/adr/0003-async-jobs-and-orchestration.md)). Workers claim jobs with `FOR UPDATE SKIP LOCKED` and leases, with retries and a dead state. Business events leave through an outbox written in the same transaction. Step Functions only orders the pipeline steps; the logic stays in Go and every step also runs from the command line. The throughput ceiling is lower than a dedicated broker's, and each cell has one service less to run and secure.
- **DuckDB in one place only** ([ADR-0004](docs/adr/0004-ingest-and-lake-format.md)). CUR 2.0 to FOCUS is versioned SQL on embedded DuckDB. Only `ingest` is built with CGO, and an architecture test blocks DuckDB imports anywhere else. The other binaries stay static, pure Go.
- **The AI assistant cannot invent numbers** ([ADR-0006](docs/adr/0006-llm-access.md)). A small hand-written Bedrock Converse loop runs in the cell's Region. Tools run in the asking user's tenant and permissions, read through the semantic layer, and every number in the final answer must match a tool result.
- **Exact decimals end to end** ([ADR-0011](docs/adr/0011-financial-numbers.md)). `money.Decimal` in Go, `NUMERIC(38,10)` in PostgreSQL, `DECIMAL(38,10)` in DuckDB, amounts as JSON strings. Every division and rounding names its scale and mode, and a test fails on `float32`/`float64` in business code.
- **Closed periods are immutable** ([ADR-0013](docs/adr/0013-reports-chargeback-tickets.md)). Closing a month writes an insert-only version with a SHA-256 content hash, approved by a second person. A correction is a restatement with a delta journal, never an edit, and report files keep their hashes in the audit chain.
- **Other clouds as data providers, AWS as the only host** ([ADR-0014](docs/adr/0014-multi-cloud-data-providers.md)). Azure and Google Cloud costs come from their FOCUS exports through capability-based adapters, so adding a provider means one adapter and one normalizer. There are no stored secrets: each source has its own token audience, and in shared cells each tenant's tasks run as that tenant's IAM role. A source that fails, overlaps another or is blocked by policy is isolated and reported with its own status; published data stays.

## Delivery phases

The work was delivered in eight phases. Each phase report covers scope, decisions and test results.

| Phase | Scope | Report |
|---|---|---|
| 0. Foundation | Repository skeleton, configuration, RLS, OpenAPI, CI/CD, base Terraform | [phase-0](docs/phase-0-report.md) |
| 1. First slice | CUR 2.0 collector, FOCUS transform, mart, pipeline, Overview and Cost Explorer | [phase-1](docs/phase-1-report.md) |
| 2. Security and cell packaging | SSO, sessions, RBAC, maker-checker, audit hash chain, WAF, Customer-Hosted | [phase-2](docs/phase-2-report.md) |
| 3. Budgets, anomalies, notifications | Excel import, anomaly rules, outbox, notification channels, break-glass | [phase-3](docs/phase-3-report.md) |
| 4. Telemetry and optimization | Cost Optimization Hub, CloudWatch evidence, owner workflow, actions | [phase-4](docs/phase-4-report.md) |
| 5. AI assistant | Converse loop, number verification, limits, guardrail, evaluation set | [phase-5](docs/phase-5-report.md) |
| 6. Reports, chargeback, tickets | PDF/Excel, evidence packs, period close, restatements, journals, SLA | [phase-6](docs/phase-6-report.md) |
| 7. Production readiness | Load test, mart cache, restore drill with integrity check, NFR verification, pentest scope, cost model | [phase-7](docs/phase-7-report.md), [NFR verification](docs/production-readiness.md) |
| Multi-cloud | Azure and Google Cloud sources, snapshots and overlap rules, per-provider analysis, data policy, currency conversion, tenant roles in Terraform, customer templates | [multicloud](docs/multicloud.md) |
| Azure hosting | Dedicated cell on Azure: Container Apps, PostgreSQL Flexible Server with Microsoft Entra authentication, Blob Storage, Key Vault, a managed identity per role ([ADR-0015](docs/adr/0015-cloud-neutral-hosting-azure-cell.md)) | [runbook](docs/runbooks/azure-cell.md) |
| Google Cloud hosting | Dedicated cell on Google Cloud: Cloud Run service, worker pool and jobs, Cloud SQL for PostgreSQL with IAM database authentication, Cloud Storage, Secret Manager, an HTTPS load balancer with Cloud Armor, a service account per role ([ADR-0016](docs/adr/0016-gcp-cell.md)) | [runbook](docs/runbooks/gcp-cell.md) |

Load test with 100 accounts × 13 months (1.9 million CUR rows, 1.59 million mart rows), one API task and PostgreSQL 18: a full ingest run takes 98 seconds, and API reads reach p95 16 ms at 100 requests per second with 0 errors (371 ms on a cold cache). Method and results are in [docs/runbooks/load-test.md](docs/runbooks/load-test.md).

## Technology

| Part | Choice |
|---|---|
| Backend | Go is the only backend language ([ADR-0009](docs/adr/0009-language-and-runtime.md)). CGO only in `ingest` (DuckDB) |
| Database | PostgreSQL 18, pgx, sqlc, goose; Row Level Security on every tenant table |
| Data | Parquet on S3; SQL transforms on embedded DuckDB ([ADR-0004](docs/adr/0004-ingest-and-lake-format.md)) |
| Queue | Jobs in PostgreSQL (`FOR UPDATE SKIP LOCKED`) and, for the pipeline, Step Functions on AWS, Container Apps Jobs on Azure or Cloud Run jobs on Google Cloud ([ADR-0003](docs/adr/0003-async-jobs-and-orchestration.md)) |
| AI | Amazon Bedrock Converse with tool use, written directly in Go; in-Region only unless approved ([ADR-0006](docs/adr/0006-llm-access.md)) |
| Reports | excelize (Excel) and maroto (PDF) with embedded Noto Sans fonts ([ADR-0013](docs/adr/0013-reports-chargeback-tickets.md)) |
| Frontend | React 19, TypeScript, Vite; a static SPA served by the API, with types generated from OpenAPI. Its own components and one stylesheet (no UI framework, no inline styles under the strict CSP), light and dark themes |
| Infrastructure | Terraform (modules `cell`, `cell-azure`, `cell-gcp`, `github-oidc`, `customer-read-role`, `state-backend`). AWS: ECS Fargate, RDS, S3, KMS, WAF. Azure: Container Apps, PostgreSQL Flexible Server, Blob Storage, Key Vault. Google Cloud: Cloud Run, Cloud SQL, Cloud Storage, Secret Manager, Cloud Armor. Customer templates: CloudFormation (AWS), Bicep (Azure), Terraform (Google Cloud) |
| Cloud data sources | AWS SDK for Go v2 for AWS. Azure and Google Cloud through small standard-library REST clients (no SDKs), with short-lived federated tokens from `sts:GetWebIdentityToken` ([ADR-0014](docs/adr/0014-multi-cloud-data-providers.md)) |
| CI/CD | GitHub Actions with OIDC, actions pinned by SHA, images pinned by digest |

## Run it locally

You need Docker, Go 1.27 and Node.js. No AWS, Azure or Google Cloud account is needed.

```sh
cp .env.example .env          # replace the <...> placeholders with local-only passwords
docker compose up --build     # postgres, migrate, api, worker, ingest-worker

# A demo tenant with 13 months of synthetic AWS, Azure and Google Cloud cost data
docker compose run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id demo -name Demo
docker compose run --rm ingest-worker /usr/local/bin/ingest sample -out /data/exports/sample-cur
docker compose run --rm ingest-worker /usr/local/bin/ingest source add -tenant demo -id sample \
  -export file:///data/exports/sample-cur -tag-keys user_project,user_environment
# Synthetic Azure (EUR) and Google Cloud (USD) FOCUS sources; also allows them in the tenant's data policy
docker compose run --rm ingest-worker /usr/local/bin/ingest seed-sources -tenant demo -dir /data/exports
docker compose run --rm ingest-worker /usr/local/bin/ingest run -tenant demo

# Demo workflow data: users, cost centers, a closed and approved period, a budget, tickets, reports
docker compose run --rm migrate /usr/local/bin/migrate seed-demo -tenant demo
```

On Linux and macOS, `make demo` runs all of the above. Open `http://localhost:8080`. In `local` mode, every request acts as one developer user with every permission. To try maker-checker with two real users (no identity provider needed), see the break-glass section of [docs/development.md](docs/development.md).

For UI development with hot reload: `cd web && npm ci && npm run dev`, then open `http://localhost:5173`.

## Testing and quality

```sh
make check              # gofmt, golangci-lint, unit tests, build, sqlc diff, web, Terraform
make test-integration   # tests against a real PostgreSQL in Docker (testcontainers)
go run ./tools/loadtest -month 2026-11 -rate 20 -duration 60s   # load test (docs/runbooks/load-test.md)
```

On Windows without a C compiler, `scripts/test-cgo.ps1 -Integration` runs the DuckDB tests (transform, pipeline) in a Go container.

CI runs 11 jobs on every push and pull request:
- Go: gofmt, vet, golangci-lint, unit tests, builds with and without CGO, govulncheck;
- integration tests on a real PostgreSQL;
- a check that sqlc-generated code is up to date;
- web: types match OpenAPI, lint, typecheck, tests, build, npm audit;
- Terraform: fmt, validate, tests with mocked AWS, Azure and Google providers, for the `cell`, `cell-azure` and `cell-gcp` modules and the Google Cloud customer template;
- builds of the `backend` and `ingest` images;
- the transform on linux/arm64;
- Trivy (vulnerabilities, secrets, misconfiguration);
- actionlint;
- the denylist check.

Some architecture rules run as tests: no `float32`/`float64` for money, limits on where DuckDB, Bedrock and the cloud clients may be imported, and routes must match the OpenAPI file.

## Repository layout

```text
cmd/                 entrypoints: api, worker, ingest, agent, migrate
internal/
  platform/          configuration, logging, tracing, HTTP server, money (decimal)
  db/                migrations (goose), queries and generated code (sqlc), RLS
  httpapi/           routes, permissions, security middleware
  identity/ oidcauth/ rbac/ audit/
  cur/ transform/ lake/ pipeline/ cost/ semantic/
  provider/          data providers: aws, azure, gcp adapters and capabilities
  federation/ sources/ governance/ fx/
  budget/ anomaly/ events/ notify/
  optimize/ chargeback/ report/ ticket/ assistant/
  archtest/          architecture tests
api/openapi/         HTTP contract shared by Go and TypeScript
web/                 SPA (React + TypeScript)
infra/modules/       cell, cell-azure, cell-gcp, github-oidc, customer-read-role, state-backend
infra/stacks/        state-backend, ci-access, cell, cell-azure, cell-gcp
deploy/customer/     customer templates: AWS CloudFormation, Azure Bicep, Google Cloud Terraform
tools/loadtest/      load test tool (not part of any image)
docs/                documentation in Vietnamese: requirements, architecture, ADRs, runbooks, reports
```

## Documentation

The [architecture overview](docs/architecture.en.md) is in English. The other documents in `docs/` are written in Vietnamese.

| Document | Content |
|---|---|
| [requirements.md](docs/requirements.md) | Goals, users, features F01–F20, non-functional requirements |
| [architecture.en.md](docs/architecture.en.md) | English overview: components, main flows, tenancy, data, security, operations, delivery |
| [architecture.md](docs/architecture.md) | The full architecture document |
| [adr/](docs/adr/README.md) | 16 architecture decision records |
| [multicloud.md](docs/multicloud.md) | Azure and Google Cloud: feature matrix, data model, identity, overlap rules, reconciliation, currencies, data policy, verification status |
| [roadmap.md](docs/roadmap.md) | Phases, effort, risks |
| [open-decisions.md](docs/open-decisions.md) | Settled and open decisions |
| [development.md](docs/development.md) | Environment, local runs, testing, `CT_*` configuration, first deployment |
| [production-readiness.md](docs/production-readiness.md) | How each non-functional requirement is verified, with evidence in the repo |
| [runbooks/](docs/runbooks) | SSO, notifications, break-glass, AI assistant, period close, tickets, load test, restore, Customer-Hosted install, Azure and Google Cloud cells, security incidents, Azure and Google Cloud sources |

## Security

- Baseline in [ADR-0008](docs/adr/0008-security-baseline.md):
  - TLS 1.3 at the ALB, WAF, a KMS key per cell, IAM authentication to RDS;
  - no ECS Exec, read-only containers, distroless images pinned by digest;
  - least-privilege IAM for each task;
  - on Azure: Microsoft Entra authentication to PostgreSQL, no shared keys or passwords, private endpoints, a managed identity per role, a write-once audit container ([ADR-0015](docs/adr/0015-cloud-neutral-hosting-azure-cell.md));
  - on Google Cloud: IAM database authentication to Cloud SQL over a private IP with the instance's own CA, no keys or passwords, Cloud Armor in front of an API that accepts load balancer traffic only, a service account per role, an audit bucket with a locked retention policy ([ADR-0016](docs/adr/0016-gcp-cell.md)).
- CSRF protection, a strict CSP, `Secure`/`HttpOnly`/`SameSite` cookies. Every route is denied by default.
- Webhooks go only to allow-listed hosts and never follow redirects.
- No stored secrets for Azure or Google Cloud: each source has its own token audience, tokens last five minutes, and in pooled cells each tenant's ingest tasks run as that tenant's IAM role. Azure and Google Cloud data is not copied until the tenant's data policy allows it. Threat model: [docs/multicloud.md](docs/multicloud.md#13-mô-hình-mối-đe-doạ).
- The audit log is append-only, hash-chained and copied to WORM storage; `migrate verify-integrity` re-checks it after a restore.
- Reporting vulnerabilities: see [SECURITY.md](SECURITY.md). Do not open public issues for vulnerabilities.

## Contribution rules

- Do not put brand names, customer names or related identifiers in any file or path. CI checks this against a denylist kept outside the repository (`scripts/check-denylist.*`).
- No real account IDs, Regions, domain names or secrets in the repository. Example files use `<...>` placeholders.
- The README is in English (default) and Vietnamese; `docs/architecture.en.md` is in English and the other documents in `docs/` are in Vietnamese; code, comments, APIs, configuration, logs and commits are in English (D6).
- Every architecture decision is an ADR in `docs/adr/`. Infrastructure changes only through Terraform.
- Money uses `money.Decimal` and `NUMERIC`, never binary floating point ([ADR-0011](docs/adr/0011-financial-numbers.md)).

## License

[MIT](LICENSE). The Noto Sans fonts embedded in `internal/report/fonts` are under the SIL Open Font License 1.1 ([OFL.txt](internal/report/fonts/OFL.txt)).
