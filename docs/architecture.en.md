# Architecture overview

An English summary of how Cost Telemetry is built. The design documents in this folder, [architecture.md](architecture.md) and the [ADRs](adr/README.md), are written in Vietnamese and give the full reasoning.

## 1. Principles

1. **Single-tenant first, multi-tenant ready.** Each customer gets its own cell. Tenant context and Row Level Security exist from the first migration, so shared cells can be added without rewriting the data layer ([ADR-0001](adr/0001-cell-based-multi-tenancy.md)).
2. **One backend language.** Go for the whole backend: a modular monolith with several entrypoints ([ADR-0009](adr/0009-language-and-runtime.md)).
3. **Compute ahead, read fast.** The pipeline computes the figures into marts; the API only reads them and keeps no state ([ADR-0002](adr/0002-stateless-api-precomputed-marts.md)).
4. **Long work runs asynchronously.** Jobs live in PostgreSQL; Step Functions orders the pipeline steps ([ADR-0003](adr/0003-async-jobs-and-orchestration.md)).
5. **SQL for large transformations.** Go orchestrates; versioned SQL on embedded DuckDB transforms CUR into FOCUS ([ADR-0004](adr/0004-ingest-and-lake-format.md)).
6. **Code computes, the model explains.** Financial calculations and state changes happen in Go or SQL, with exact decimals ([ADR-0006](adr/0006-llm-access.md), [ADR-0011](adr/0011-financial-numbers.md)).
7. **Secure by default, everything as code, works in restricted networks** ([ADR-0008](adr/0008-security-baseline.md), [ADR-0010](adr/0010-iac-and-delivery.md)).
8. **Read-only by default; changing infrastructure is a controlled delegation.** A cell never holds a role that can change a customer resource. Managed remediation only starts automation the customer owns, after a person approved that exact change ([ADR-0017](adr/0017-optimization-playbooks.md)).

## 2. Context

```mermaid
flowchart LR
  user["Tenant users<br/>(FinOps, owners, Finance, operations)"]
  op["Platform operators"]
  idp["Customer identity provider<br/>(OIDC)"]
  sys["Cost Telemetry<br/>(one cell)"]
  aws["Customer AWS accounts<br/>(payer, workloads)"]
  bedrock["Amazon Bedrock<br/>(the cell's Region)"]
  chan["Notification channels<br/>(e-mail, Teams, webhooks, EventBridge)"]

  user -->|HTTPS| sys
  op -->|Terraform, CLI| sys
  sys -->|federated sign-in| idp
  sys -->|read-only AssumeRole + ExternalId| aws
  sys -->|"read-only, short-lived token"| others["Customer Azure and Google Cloud<br/>(FOCUS exports)"]
  sys -->|Converse, optional| bedrock
  sys -->|events| chan
```

## 3. Components of a cell

```mermaid
flowchart LR
  ALB["ALB HTTPS + WAF"]
  subgraph CELL["Cell: private VPC, VPC endpoints, no NAT required"]
    API["api<br/>REST API + SPA"]
    WK["worker<br/>jobs, outbox, notifications, reports"]
    AG["agent (optional)<br/>Bedrock Converse + tools"]
    MIG["migrate<br/>one-off task per deploy"]
    SCH["EventBridge Scheduler"]
    SF["Step Functions<br/>pipeline per tenant"]
    ING["ingest<br/>collect · transform · mart · reconcile · analyze"]
    LAKE[("S3 lake<br/>bronze / gold")]
    PG[("RDS PostgreSQL Multi-AZ<br/>marts · workflow · jobs · audit<br/>RLS per tenant")]
    BUS["EventBridge bus"]
    WORM[("S3 Object Lock<br/>audit archive")]
    CWL["CloudWatch Logs"]
    SNS["SNS alarms"]
  end
  ALB --> API --> PG
  WK --> PG
  AG --> PG
  MIG --> PG
  SCH --> SF --> ING
  ING --> LAKE
  ING --> PG
  WK -->|PutEvents| BUS
  WK -->|hourly export| WORM
  API -.-> CWL
  WK -.-> CWL
  ING -.-> CWL
  CWL -->|metric filters on alarm logs| SNS
```

The API serves the single-page app from the same origin in every deployment model, under a strict Content Security Policy ([ADR-0007](adr/0007-frontend-static-spa.md)).

## 4. Entrypoints

| Entrypoint | Role | CGO |
|---|---|---|
| `cmd/api` | HTTP API, sign-in, RBAC, mart reads, write commands, SPA | No |
| `cmd/worker` | Jobs: audit export, outbox dispatch, notification delivery, reports, ticket SLA and follow-ups, cleanup | No |
| `cmd/agent` | AI assistant answers; runs only when the assistant is enabled | No |
| `cmd/ingest` | Collect CUR 2.0, transform with DuckDB, build marts, reconcile, analyze | Yes (DuckDB) |
| `cmd/migrate` | Migrations (goose), RLS checks, tenant bootstrap, break-glass credentials, integrity verification | No |

The four entrypoints without CGO ship in one distroless image; each task definition picks its binary, so a release has one backend digest to promote. `cmd/ingest` has its own image on a glibc base. An architecture test keeps DuckDB imports inside `internal/transform`.

## 5. Main flows

### 5.1 Onboarding a cost source
1. Operators apply the `cell` Terraform stack, run `migrate up` and bootstrap the customer's tenant.
2. An administrator adds the source with `ingest source add`, which generates the ExternalId for that source.
3. The customer deploys the read-only role from `deploy/customer` (CloudFormation), trusting only the cell's ingest role with that ExternalId.

### 5.2 Ingest pipeline
EventBridge Scheduler starts the state machine for each tenant. The steps run in order, each with retries and a timeout:
- **collect:** assume the customer role, copy new CUR 2.0 files from Data Exports into `bronze`;
- **transform:** run versioned SQL on DuckDB, write `gold/runs/<run_id>/` with a `manifest.json`, then move `gold/CURRENT`, so readers never see a partial run;
- **mart:** load the daily marts into PostgreSQL in one transaction per run, inside the tenant context;
- **reconcile:** compare the mart with Cost Explorer (0.5% tolerance);
- **analyze:** run anomaly rules, read AWS Cost Anomaly Detection, check budget thresholds and emit events through the outbox.

Azure and Google Cloud sources go through the same steps (section 11). Each source is isolated: one that fails, overlaps another or is blocked by the tenant's data policy is recorded in its health, and the run continues with the others and ends as `partial`.

Every step also runs from the command line, so local development uses Docker Compose without Step Functions.

### 5.3 Reading a screen
1. The API authenticates the session and checks the route's permission (deny by default).
2. It opens a transaction in the session's tenant and reads the mart through RLS. A per-task cache keyed by the tenant's data version serves repeated reads.
3. It returns JSON with amounts as decimal strings and an ETag.

### 5.4 AI assistant
1. The API runs deterministic input checks and the usage limits (questions per user per day, cost per tenant per month), stores the question with a pending answer and enqueues a job, then answers `202`.
2. `cmd/agent` runs the Converse loop. Tools run in the job's tenant with the asking user's permissions and read through the semantic layer. The loop stops at the final answer or at its round, token or time limit.
3. Go validates the answer schema and checks every number in it against the tool results before storing it with its citations. The model is called in the cell's Region only, unless a cross-Region use is approved in writing.

### 5.5 Workflow, audit and notifications
A write command updates state, appends an audit event and writes an outbox event in one transaction. Changes that need a second person (granting `tenant_admin` or `approver`, budget versions, optimization actions, period versions) go through maker-checker approval. The worker delivers outbox events to the tenant's channels with retries and, when enabled, to the cell's EventBridge bus. Audit events form a hash chain and are copied every hour to an Object Lock bucket; `migrate verify-integrity` re-checks the chain after a restore.

### 5.6 Period close
Closing a billing period writes an immutable version: its lines go to a table the application role can only read and insert, together with a SHA-256 content hash. Corrections are restatements with delta journals. Reports (Excel, PDF and a ZIP evidence pack with a SHA-256 manifest) are stored with their hashes, and the hashes enter the audit chain ([ADR-0013](adr/0013-reports-chargeback-tickets.md)).

## 6. Tenancy and deployment models

| Model | Isolation |
|---|---|
| Dedicated Cell | An account managed by the provider; its own KMS key, network and database; RLS stays on |
| Customer-Hosted Cell | The same cell in the customer's account; images are copied to the cell's ECR; works without Internet access through VPC endpoints |
| Pooled Cell | Shared cell for several tenants: RLS in the database, per-tenant S3 prefixes, KMS per cell |

- A request takes its tenant from the session; a job takes it from the job row. The tenant never comes from free input or from model output.
- `db.InTenant` sets `ct.tenant_id` for one transaction only. A connection without a tenant sees no rows.
- `migrate up` refuses to finish if a table with `tenant_id` lacks forced RLS.

## 7. Data

```text
s3://<lake-bucket>/tenants/<tenant_id>/
  bronze/<source_id>/cur2/billing_period=YYYY-MM/<execution_id>/   files as received
  gold/runs/<run_id>/<table>/source=<source_id>/billing_period=YYYY-MM/
  gold/runs/<run_id>/manifest.json                                 tables, row counts, checksums
  gold/CURRENT                                                     the active run
```

- PostgreSQL schema `ct`: control-plane tables are read-only for the application; tenant tables use RLS; marts are keyed by `(tenant_id, run_id, …)`; amounts are `NUMERIC(38,10)`.
- SQL migrations are the source of truth. sqlc generates type-safe Go; a contract test keeps routes and the OpenAPI file in step.

## 8. Security

- TLS at the ALB, WAF with AWS managed rules and a per-IP rate limit, strict security headers and CSP.
- OIDC sign-in per tenant (authorization code with PKCE and a nonce), RBAC with six roles, maker-checker, time-limited break-glass access with TOTP.
- A KMS key per cell, TLS to the database, secrets in Secrets Manager.
- Distroless non-root images pinned by digest, read-only containers, no ECS Exec, separate database roles for DML and DDL.
- By default the product never changes customer resources and all access to customer accounts is read-only. A cell never holds a role that can change a customer resource. With managed remediation, which the deployment must enable and the customer must opt in to, a separate remediation role may start pinned versions of automation in the customer's account; every other role of the cell is denied the customer's trigger role (section 12).

Details are in [ADR-0008](adr/0008-security-baseline.md) and [SECURITY.md](../SECURITY.md).

## 9. Observability and operations

- **Logs:** JSON (`slog`) with service, environment, version, request, trace and tenant IDs. Access logs record the route pattern, not the raw path.
- **Traces:** OpenTelemetry, exported over OTLP/HTTP when enabled (Jaeger in local development).
- **Health:** `/healthz` for the process, `/readyz` for the database.
- **Alarms:** events that need a person are logged with an `alarm` field; CloudWatch metric filters count them and alarms notify an encrypted SNS topic. A dashboard shows the health of each cell.
- **Runbooks** (Vietnamese) in [runbooks/](runbooks): SSO, notifications, break-glass, AI assistant, period close, tickets, load test, restore, Customer-Hosted install, security incidents.

## 10. Environments and delivery

- Environments `dev`, `stg` and `prod`, each with its own Terraform state per cell.
- `release.yml` builds the backend and ingest images once per commit on `main`. `deploy.yml` promotes the same digests: plan with a read-only role, then apply with the deploy role (manual approval for `prod`): promote images → `terraform apply` → database roles → migrations → wait until the services are stable.
- CI uses GitHub OIDC, actions pinned by commit SHA and images pinned by digest.
- Migrations follow expand/contract, so a rollback is the previous digest.

## 11. Multi-cloud data providers

Cells run on AWS; a dedicated cell can also run on Azure ([ADR-0015](adr/0015-cloud-neutral-hosting-azure-cell.md)) or Google Cloud ([ADR-0016](adr/0016-gcp-cell.md)). Azure and Google Cloud are **data providers**: the cell reads their cost data. The deployment model (dedicated, pooled, customer-hosted) is independent of both. The decision is [ADR-0014](adr/0014-multi-cloud-data-providers.md); the details are in [multicloud.md](multicloud.md) (Vietnamese).

| | AWS | Azure | Google Cloud |
|---|---|---|---|
| Cost data | CUR 2.0 (Parquet, S3) | Cost Management FOCUS export (Parquet, CSV, CSV gzip; Blob Storage) | Cloud Billing FOCUS export (BigQuery) |
| Access | AssumeRole + ExternalId | Managed identity with a federated credential | Workload Identity Federation, service account impersonation |
| Reconciliation | Cost Explorer (independent) | Cost Management Query API (independent, optional) | Standard export: same-origin cross-check only, never "reconciled" |
| Recommendations, metrics | Cost Optimization Hub, CloudWatch | Advisor, Azure Monitor | Recommender, Cloud Monitoring |
| Commitment coverage | Compute and database | Virtual machines | Not supported (no commitment columns in the export) |

- **Adapters by capability.** `internal/provider` describes each provider, its export schemas and what it supports; the API and the UI show `supported`, `unsupported`, `not_configured`, `permission_denied`, `no_data`, `stale`, `partial` or `failed` instead of a zero.
- **No stored secrets.** The ingest task asks AWS STS for a 300-second RS256 token (`sts:GetWebIdentityToken`) with the source's own audience `ct-src-<128-bit id>`. In pooled cells every task runs as its tenant's IAM role, passed by Step Functions, and `federation.Guard` refuses to request a token for another tenant.
- **Integrity.** Every delivery becomes a snapshot with quality checks. Each billing scope cell (provider, billing account, sub account, period, currency) is published by one source only; an overlap is a `conflict` until an authority rule names the source. A period is replaced in one transaction.
- **Currencies.** Amounts in different currencies are never added. Conversion is optional, with immutable, versioned rate sets supplied by the tenant; the original amounts stay.
- **Data policy.** Per tenant, versioned and audited: which providers' data may be copied into the cell (AWS only by default), allowed data locations and processing Regions, raw and aggregate retention, and AI processing. Blocked sources are never read.

## 12. Optimization Playbooks

Optimization Playbooks turn a recommendation into a controlled change ([ADR-0017](adr/0017-optimization-playbooks.md); the detailed design, in Vietnamese, is in [optimization-playbooks/](optimization-playbooks)). The feature is off by default.

- **Three modes.** Read-only (default), Assisted (a plan checked against the live resource, a hand-off document for the customer's change process, verification afterwards) and Managed (the cell starts automation that the customer owns). The effective mode is the lower of the deployment's `CT_REMEDIATION_MODE` and the tenant's execution policy. Managed is available on cells hosted on AWS only, where the task that starts automation has its own IAM role.
- **Three objects.** The Action keeps its business lifecycle and maker-checker approval. A Plan is an immutable snapshot of the playbook version, parameters, target and concrete change; the approval is bound to the plan's hash and expires. An Execution has its own state machine and touches the Action at two points only: a successful apply marks it implemented, a successful rollback marks it rolled back.
- **Three gates before a managed change.** The API checks permission, policy and approval; the engine checks again against facts it has just read from the resource; the customer's automation checks its own kill switch, approval tag and resource state.
- **No direct write access, ever.** The customer's trigger role can only start pinned document versions. The change is made by the customer's automation with the customer's execution role. Managed remediation is still an indirect change to the customer's infrastructure and is described as such.
- **No automatic retry of a change.** Provider calls carry an idempotency token; an unclear outcome becomes `unknown` and only a person resolves it. The product never deletes data, volumes or snapshots and never buys commitments.

Code: `internal/playbook` (pure definitions, checks, policy, state machine), `internal/remediation` (service and engine), `internal/provider/{aws,azure,gcp}` (inspectors and executors), `infra/modules/cell/remediation.tf`, `deploy/customer/remediation`. Operations: [runbooks/optimization-playbooks.md](runbooks/optimization-playbooks.md).
