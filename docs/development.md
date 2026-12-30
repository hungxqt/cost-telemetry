# Hướng dẫn phát triển

## 1. Công cụ cần có

| Công cụ | Phiên bản | Ghi chú |
|---|---|---|
| Go | 1.27.5 | Theo `go.mod`; bản vá thấp hơn bị govulncheck chặn vì lỗ hổng stdlib |
| Node.js | 24 | Theo `web/.nvmrc` |
| Docker | Docker Desktop hoặc Docker Engine có Compose v2 | Cho Docker Compose, integration test và sqlc |
| Terraform | 1.17.x | Chỉ cần khi sửa `infra/` |
| golangci-lint | v2.16.0 | Tuỳ chọn ở máy; CI luôn chạy |

**Không cần AWS credentials** để build, chạy unit test, integration test hay Docker Compose.

Trên Windows, có thể tải Terraform, golangci-lint và actionlint vào `.tools/` (đã gitignore). Khi tải, kiểm SHA-256 với file checksum của bản phát hành.

## 2. Chạy local bằng Docker Compose

```sh
cp .env.example .env          # thay các placeholder <...> bằng mật khẩu chỉ dùng local
docker compose up --build
```

| Service | Vai trò |
|---|---|
| `postgres` | PostgreSQL 18 + pgvector. Script init tạo role `ct_owner` (owner, chạy migration), `ct_app_rw` (nhóm DML) và `ct_app` (login của ứng dụng), giống production |
| `migrate` | `migrate up`: áp migration rồi kiểm RLS; thoát khi xong |
| `api` | `http://localhost:8080`. Compose bật `CT_AUTH_MODE=local`: mọi request là "local-developer" của tenant `CT_LOCAL_TENANT` (mặc định `demo`) với mọi quyền. Chế độ này bị từ chối ngoài `CT_ENVIRONMENT=local` |
| `worker` | Hàng đợi job. Local không có Step Functions nên worker không xử lý `ingest.start` |
| `ingest-worker` | Image `ingest` (CGO, DuckDB) chạy `ingest work`: nhận job `ingest.start` (nút "Lấy dữ liệu mới") và chạy cả pipeline trong một process. Lake và export mẫu nằm trong volume `ingestdata` (`/data/lake`, `/data/exports`) |
| `jaeger` | Chỉ có khi chạy `docker compose --profile tracing up` và đặt `CT_TRACES_EXPORTER=otlp` trong `.env`. Xem trace ở `http://localhost:16686` |

Chạy pipeline với dữ liệu mẫu (13 tháng CUR 2.0 giả, không có dữ liệu thật):

```sh
docker compose run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id demo -name Demo
docker compose run --rm ingest-worker /usr/local/bin/ingest sample -out /data/exports/sample-cur
docker compose run --rm ingest-worker /usr/local/bin/ingest source add -tenant demo -id sample \
  -export file:///data/exports/sample-cur -tag-keys user_project,user_environment
docker compose run --rm ingest-worker /usr/local/bin/ingest seed-sources -tenant demo -dir /data/exports
docker compose run --rm ingest-worker /usr/local/bin/ingest run -tenant demo
docker compose run --rm migrate /usr/local/bin/migrate seed-demo -tenant demo
```

`seed-sources` (chỉ ở `local`) ghi export FOCUS tổng hợp của Azure (billing profile, hai subscription, EUR) và Google Cloud (billing account, hai project, USD) cho 13 tháng, thêm hai nguồn `azure-demo` và `gcp-demo`, và cho phép Azure, Google Cloud trong chính sách dữ liệu của tenant (thay đổi có audit). Tuỳ chọn `-overlap` thêm một export cấp subscription chồng lên billing profile để thử phát hiện chồng lấn. Sau lượt `ingest run`, trang Tổng quan có bộ lọc theo cloud và tiền tệ (USD và EUR không bao giờ cộng), trang **Nguồn dữ liệu** có sức khoẻ, snapshot, coverage và chính sách của từng nguồn. Để thử quy đổi tiền tệ, tạo một bộ tỷ giá ở tab **Tỷ giá** (ví dụ `EUR USD 1.0825`): thẻ quy đổi hiện trên trang Tổng quan.

`seed-demo` (chỉ ở `local` và `dev`) thêm dữ liệu workflow cho kỳ của tháng trước, qua đúng các service của API nên mọi bước đều có audit và maker-checker:

- bốn người dùng `@example.com`: hai `tenant_admin` (một người duyệt vai trò `approver` cho người kia tạo), một chuyên viên FinOps kiêm vận hành, một `approver`;
- bốn cost center, ánh xạ phần lớn account (phần còn lại ở "Chưa phân bổ"), hoá đơn khớp với mart và một điều chỉnh;
- kỳ được khoá và approver duyệt; ngân sách ba tháng được import, gửi duyệt và duyệt;
- ba ticket và hai yêu cầu báo cáo tháng (worker sinh file).

Chạy lại lệnh không thay đổi gì. Trên Linux và macOS, `make demo` chạy toàn bộ các bước trên.

Sau đó mở SPA: `cd web && npm run dev`, rồi vào `http://localhost:5173` (Vite chuyển `/api` sang `localhost:8080`).

Chế độ đăng nhập của API (`CT_AUTH_MODE`):

| Giá trị | Dùng khi |
|---|---|
| `local` | Compose. Một principal cố định có mọi quyền nhưng không phải người dùng thật, nên các thao tác quản trị (tạo người dùng, duyệt) trả `user_required` |
| `oidc` | Mọi môi trường AWS. Cần `CT_AUTH_REDIRECT_URL` và cấu hình SSO của tenant (`docs/runbooks/sso.md`). Ở local có thể đặt `CT_AUTH_COOKIE_SECURE=false` |
| `none` | Từ chối mọi route không public |

Image backend nhúng SPA, nên `http://localhost:8080/` cũng mở được giao diện (bản build, không hot reload).

Thử ngân sách, duyệt và thông báo ở local (Giai đoạn 3). Các thao tác này cần người dùng thật, nên chạy API với `CT_AUTH_MODE=oidc` (đặt trong `.env`) và đăng nhập bằng break-glass, không cần IdP:

```sh
docker compose run --rm migrate /usr/local/bin/migrate breakglass-issue -tenant demo \
  -email analyst@example.com -roles finops_analyst,tenant_admin
docker compose run --rm migrate /usr/local/bin/migrate breakglass-issue -tenant demo \
  -email finance@example.com -roles approver
```

Ở `local`, lệnh in mật khẩu và `totp_uri`; thêm URI vào ứng dụng TOTP rồi đăng nhập ở `http://localhost:8080/#/breakglass`. Người thứ nhất import ngân sách và gửi duyệt; người thứ hai duyệt. Worker ghi e-mail vào log (`CT_NOTIFY_EMAIL_TRANSPORT=log`); để thử webhook, đặt `CT_NOTIFY_WEBHOOK_HOSTS` là host của server nhận. Anomaly theo quy tắc chạy ở bước `analyze` của mỗi lượt `ingest run`.

Thử chargeback, báo cáo và ticket ở local (Giai đoạn 6), cũng với hai người dùng break-glass ở trên: người thứ nhất (`finops_analyst`) tạo cost center và gửi khoá kỳ ở `#/chargeback`; người thứ hai (`approver`) duyệt ở `#/admin`. Báo cáo ở `#/reports` được worker sinh trong vài giây. Ticket ở `#/tickets`; SLA và theo dõi kết quả do worker kiểm (`docs/runbooks/tickets.md`). Không có biến cấu hình mới: lịch báo cáo, chiều phân bổ và SLA là setting của tenant.

Đọc export thật của khách từ máy local: thay `file://` bằng `s3://<bucket>/<prefix>/<export-name>`, thêm `-role-arn` và `-region`, và cấp credential AWS cho container `ingest-worker` (ví dụ biến `AWS_PROFILE` và mount `~/.aws` chỉ đọc). Lake vẫn là thư mục local.

Image PostgreSQL local nhúng sẵn script init, không bind-mount thư mục repo. Nhờ vậy Compose vẫn chạy khi Docker Desktop không chia sẻ thư mục chứa repo.

## 3. Kiểm thử

| Loại | Lệnh | Cần |
|---|---|---|
| Unit test Go | `go test ./...` | Không cần Docker |
| Integration test Go (PostgreSQL thật, role giống production, RLS, hàng đợi job, pipeline) | `go test -tags=integration ./...` | Docker. Test pipeline cần CGO, nên tự bỏ qua trên máy không có C compiler |
| Test DuckDB (CGO) | Linux/macOS có gcc: `CGO_ENABLED=1 go test ./internal/transform/...`. Windows không có gcc: `docker build -f build/docker/ingest.Dockerfile --target test .` | Docker hoặc gcc |
| Lint Go | `golangci-lint run ./...` | |
| Kiểm code sqlc | Linux/macOS: `make sqlc-diff`; Windows: `scripts/sqlc.ps1 diff` | Docker |
| Sinh lại code sqlc | Linux/macOS: `make sqlc`; Windows: `scripts/sqlc.ps1 generate` | Docker |
| Web | `cd web && npm run gen:api && npm run lint && npm run typecheck && npm test && npm run build` | |
| Terraform | `terraform fmt -check -recursive infra deploy/customer/gcp`, rồi trong từng thư mục module/stack và `deploy/customer/gcp`: `terraform init -backend=false`, `terraform validate`, `terraform test` | Không cần AWS hay Google Cloud (mock provider) |
| Denylist | `DENYLIST_FILE=<file> sh scripts/check-denylist.sh` hoặc `scripts/check-denylist.ps1 -Denylist <file>` | File từ cấm ngoài repo. Mỗi dòng một từ, khớp ở mọi vị trí. Tiền tố `w:` chỉ khớp nguyên từ: dùng cho từ ngắn để không khớp nhầm vào chuỗi hash trong lock file |

Trên Linux/macOS, `make check` chạy gần đủ các bước trên (trừ integration test và denylist).

### Test kiến trúc (`internal/archtest`)

- Chặn `float32`/`float64` trong `cmd/` và `internal/`. Ngoại lệ phải ghi vào `floatAllowed` kèm lý do (ADR-0011).
- Giới hạn import:
  - `shopspring/decimal` chỉ trong `internal/platform/money`;
  - DuckDB chỉ trong `internal/transform`; `internal/transform` chỉ được `cmd/ingest` và `internal/pipeline` dùng; `internal/pipeline` chỉ được `cmd/ingest` và `cmd/worker` dùng (API đi qua `internal/ingestctl`, nên không link DuckDB);
  - `internal/devdata` (dữ liệu giả) chỉ trong `cmd/ingest`;
  - `bedrockruntime` chỉ trong `internal/assistant`;
  - cấm package `log` (dùng `log/slog`).
- Optimization Playbooks (ADR-0017):
  - `internal/playbook` chỉ import thư viện chuẩn và `internal/platform/money` (`TestPlaybookPackageIsPure`);
  - `internal/remediation` không import adapter của provider nào; nó vào account khách chỉ qua interface `Inspector` và `Executor` (`TestRemediationReachesCustomersOnlyThroughInterfaces`);
  - template phía khách khớp tên automation và tham số của thư viện, và danh sách action của trigger role, role thực thi và role đọc đúng bằng danh sách cho phép (`templates_test.go`).
- Sau khi sửa `internal/playbook/library.go` hoặc cấu trúc JSON của `Definition`, mã băm vàng trong `playbook_test.go` (`goldenHashes`) phải được ghim lại, và phiên bản của playbook đã đổi phải tăng.

### Hợp đồng API

`api/openapi/openapi.yaml` là nguồn gốc. `internal/httpapi/contract_test.go` bắt route Go và file OpenAPI phải khớp, gồm cả `x-ct-permission`. Sau khi sửa OpenAPI, chạy `npm run gen:api` trong `web/`.

## 4. Cấu hình

Mọi biến dùng prefix `CT_`. Giá trị thiếu hoặc sai được báo cùng lúc khi khởi động.

| Biến | Mặc định | Dùng bởi | Ý nghĩa |
|---|---|---|---|
| `CT_ENVIRONMENT` | bắt buộc | tất cả | `local`, `dev`, `stg`, `prod`. `stg` và `prod` áp baseline chặt |
| `CT_CLOUD` | `aws` | tất cả | Cloud hosting của cell: `aws`, `azure` (ADR-0015) hoặc `gcp` (ADR-0016). `azure` và `gcp` bắt buộc `CT_CELL_DEDICATED=true` ngoài `local`, và từ chối `CT_FEDERATION_ENABLED`, `CT_AI_ENABLED`, `CT_EVENT_BUS_ARN`, e-mail qua `ses`. Với `gcp`, token của service account lấy từ metadata server của Cloud Run |
| `CT_AZURE_CLIENT_ID`, `CT_AZURE_TENANT_ID` | — | tất cả (Azure) | Client ID của user-assigned managed identity của process và tenant Entra của cell. Token lấy từ `IDENTITY_ENDPOINT` của Container Apps |
| `CT_LOG_LEVEL` | `info` | tất cả | `debug`, `info`, `warn`, `error` |
| `CT_LOG_FORMAT` | `json` | tất cả | `json` hoặc `text` |
| `CT_TRACES_EXPORTER` | `none` | tất cả | `none` hoặc `otlp`. Khi `otlp`, endpoint lấy từ `OTEL_EXPORTER_OTLP_ENDPOINT` |
| `CT_DATABASE_URL` | bắt buộc | api, worker, ingest | URL PostgreSQL của role ứng dụng, không chứa mật khẩu |
| `CT_DATABASE_PASSWORD` | — | api, worker, ingest | Mật khẩu (ECS lấy từ Secrets Manager) |
| `CT_DATABASE_AUTH` | `password` | api, worker, ingest | `password`, `rds_iam` (token IAM của RDS; `CT_DATABASE_IAM_AUTH=true` cũ tương đương) hoặc `entra` (token Microsoft Entra của `CT_AZURE_CLIENT_ID`), hoặc `cloudsql_iam` (token Google scope `sqlservice.login`; user trong URL là login IAM `<account>@<project>.iam`). Với `rds_iam`, `entra` và `cloudsql_iam`, URL phải dùng TLS và không có mật khẩu. Biến tương ứng cho migrate và bootstrap là `CT_MIGRATION_DATABASE_AUTH`, `CT_BOOTSTRAP_DATABASE_AUTH` |
| `CT_DATABASE_MAX_CONNS` | `10` | api, worker, ingest | 1–200 |
| `CT_DATABASE_TLS_CA`, `CT_DATABASE_TLS_CA_PEM` | `none` | api, worker, ingest | `none` (theo `sslmode` của URL), `rds` (verify-full với CA RDS có sẵn trong image) hoặc `pem` (verify-ca với các CA PEM trong `*_TLS_CA_PEM`; Cloud SQL dùng CA riêng của instance). Biến tương ứng có tiền tố `CT_MIGRATION_DATABASE` và `CT_BOOTSTRAP_DATABASE` |
| `CT_MIGRATION_DATABASE_ROLE` | — | migrate | Role nhóm (`ct_[a-z0-9_]+`) mà phiên chạy `SET ROLE` sau khi kết nối; cell GCP dùng `ct_owner` để migration tạo object thuộc `ct_owner` |
| `CT_MIGRATION_DATABASE_URL`, `CT_MIGRATION_DATABASE_PASSWORD`, `CT_MIGRATION_DATABASE_MAX_CONNS` | | migrate | Như trên, cho role owner |
| `CT_HTTP_ADDR` | `:8080` | api | |
| `CT_HTTP_READ_HEADER_TIMEOUT`, `CT_HTTP_READ_TIMEOUT`, `CT_HTTP_WRITE_TIMEOUT`, `CT_HTTP_IDLE_TIMEOUT`, `CT_HTTP_SHUTDOWN_TIMEOUT` | `5s`, `30s`, `60s`, `120s`, `20s` | api | |
| `CT_HTTP_MAX_BODY_BYTES` | `1048576` | api | |
| `CT_HTTP_HSTS` | `true` | api | Tắt khi chạy HTTP local |
| `CT_AWS_REGION` | — | | Region mặc định cho tích hợp AWS |
| `CT_AI_ENABLED` | `false` | api, agent | Tắt AI không ảnh hưởng chức năng FinOps cốt lõi; API khi đó trả `enabled: false` và không nhận câu hỏi |
| `CT_AI_REGION` | `CT_AWS_REGION` | api, agent | Region gọi Bedrock |
| `CT_AI_MODEL_ID`, `CT_AI_EMBEDDING_MODEL_ID` | — | api, agent | Model ID, inference profile hoặc ARN. Embedding chưa dùng ở Giai đoạn 5 |
| `CT_AI_GUARDRAIL_ID`, `CT_AI_GUARDRAIL_VERSION` | — | api, agent | Bắt buộc ở `stg` và `prod` khi bật AI |
| `CT_AI_ALLOW_CROSS_REGION`, `CT_AI_CROSS_REGION_APPROVAL_REF` | `false`, — | api, agent | Cả hai phải có để dùng profile Geo hoặc Global (ADR-0006) |
| `CT_AI_PRICE_INPUT_PER_MTOK`, `CT_AI_PRICE_OUTPUT_PER_MTOK` | — | api, agent | Giá mỗi triệu token vào và ra (số thập phân, ví dụ `3.00`), lấy từ bảng giá Bedrock của Region. Thiếu thì không ước tính chi phí |
| `CT_AI_USER_DAILY_QUESTIONS` | `50` | api | Số câu hỏi mỗi người mỗi ngày UTC (1–10000) |
| `CT_AI_TENANT_MONTHLY_BUDGET` | — | api | Trần chi phí AI ước tính mỗi tenant mỗi tháng; cần cả hai giá token |
| `CT_AI_MAX_TOOL_ROUNDS` | `6` | agent | Số vòng gọi tool tối đa cho một câu hỏi (1–20) |
| `CT_AUTH_BREAKGLASS` | `true` | api | Nhận đăng nhập break-glass khi `CT_AUTH_MODE=oidc`; chưa ai đăng nhập được khi chưa có `migrate breakglass-issue` |
| `CT_NOTIFY_EMAIL_TRANSPORT` | `none` | api, worker | `none`, `ses`, `smtp`; `log` chỉ ở local |
| `CT_NOTIFY_EMAIL_FROM` | — | api, worker | Địa chỉ gửi; bắt buộc khi có transport |
| `CT_NOTIFY_SES_CONFIGURATION_SET` | — | worker | Tuỳ chọn, với `ses` |
| `CT_NOTIFY_SMTP_ADDR`, `CT_NOTIFY_SMTP_USERNAME`, `CT_NOTIFY_SMTP_PASSWORD_REF` | — | worker | Với `smtp`: `host:port`; mật khẩu là `env:<VAR>`, `aws-sm:<ARN>`, `azure-kv:https://<vault>.vault.azure.net/secrets/<tên>` hoặc `gcp-sm:projects/<project>/secrets/<tên>/versions/latest` (hoặc số version) |
| `CT_NOTIFY_WEBHOOK_HOSTS` | — | api, worker | Host được phép cho webhook và Teams: tên chính xác hoặc `*.<suffix>`, cách nhau bằng dấu phẩy |
| `CT_PUBLIC_URL` | — | worker | URL của SPA, dùng cho liên kết trong thông báo |
| `CT_EVENT_BUS_ARN` | — | worker | Khi có, mọi sự kiện cũng được phát lên EventBridge bus này |
| `CT_EVENTS_DISPATCH_INTERVAL` | `1m` | worker | Chu kỳ quét outbox của mỗi tenant |
| `CT_FEDERATION_ENABLED` | `false` | api, ingest | Bật token ngắn hạn (`sts:GetWebIdentityToken`) cho nguồn Azure và Google Cloud. Tắt thì các nguồn đó báo `not_configured` (nguồn `file://` vẫn chạy ở local) |
| `CT_FEDERATION_ISSUER` | — | api, ingest | Issuer URL https của outbound identity federation của tài khoản cell; hiển thị cho khách |
| `CT_FEDERATION_ISOLATION` | `tenant_role` | api, ingest | `tenant_role` (task chạy bằng role của tenant) hoặc `shared`; `shared` chỉ được ở `local`, `dev` hoặc khi `CT_CELL_DEDICATED=true` |
| `CT_FEDERATION_TENANT_ROLE`, `CT_FEDERATION_SUBJECT` | — | api, ingest | Tên role tenant và ARN subject của token, đều có `{tenant}` khi `tenant_role` |
| `CT_FEDERATION_REMEDIATION_ROLE` | — | ingest | Tên role remediation của tenant, có `{tenant}` khi `tenant_role`. Khi có, guard cấp token cho cả task chạy bằng role này (ADR-0017) |
| `CT_REMEDIATION_MODE` | `off` | api, worker, ingest | Optimization Playbooks: `off` (không có route, job hay quyền nào hoạt động), `assisted` hoặc `managed`. Ba tiến trình phải cùng giá trị. `managed` bị từ chối khi `CT_CLOUD` khác `aws`. Tenant chỉ đạt mức này sau khi chính sách thực thi của tenant cho phép |
| `CT_FEDERATION_STS_REGION` | — | ingest | Region của endpoint STS; bắt buộc vì API không có ở endpoint global |
| `CT_CELL_DEDICATED` | `false` | api, ingest | Cell chỉ phục vụ một tenant (dedicated hoặc customer-hosted) |
| `CT_PIPELINE_STARTER` | `none` | worker | `none` (local: `ingest work` nhận `ingest.start`), `stepfunctions` (AWS, cần `CT_PIPELINE_STATE_MACHINE_ARN`) hoặc `containerapps` (Azure: ghi job `pipeline.execute` rồi start job `CT_PIPELINE_JOB_ID`, ARM resource ID của job ingest, không ghi đè template), hoặc `cloudrun` (GCP: như `containerapps`, `CT_PIPELINE_JOB_ID` là `projects/<p>/locations/<region>/jobs/<job>`, chạy `:run` không ghi đè) |
| `CT_LAKE_URI` | bắt buộc | ingest | `s3://<bucket>`, `azblob://<account>/<container>`, `gs://<bucket>` hoặc `file:///<thư mục>` (chỉ local) |
| `CT_AUDIT_ARCHIVE_URI` | — | worker | Kho ghi một lần của archive audit: bucket Object Lock `s3://`, container có immutability policy `azblob://`, bucket có retention policy `gs://`, hoặc `file://` ở local |

Chính sách dữ liệu, retention và bộ tỷ giá là dữ liệu của tenant (API và `ingest policy`), không phải biến cấu hình. Ở local, `ingest seed-sources` tạo nguồn Azure và Google Cloud tổng hợp và cho phép chúng trong chính sách của tenant demo.

## 5. Quy ước

- **Code:** tiếng Anh cho identifier, comment, log và thông báo lỗi. Tài liệu trong `docs/` bằng tiếng Việt.
- **Thiết kế:** dependency truyền qua tham số; không dùng biến toàn cục cho dependency. Mọi I/O nhận `context.Context`. Chỉ tạo interface khi có nhu cầu thực tế.
- **Migration:**
  - File mới trong `internal/db/migrations/`, đặt tên `NNNNN_<mô_tả>.sql`, luôn có phần `-- +goose Down`.
  - Bảng có `tenant_id` phải `ENABLE` + `FORCE ROW LEVEL SECURITY` và có policy; `migrate up` sẽ fail nếu thiếu.
  - Quyền cấp tường minh cho `ct_app_rw`.
  - Thay đổi phá vỡ tương thích chia thành hai lần phát hành (expand/contract).
- **Truy vấn:** viết trong `internal/db/queries/`, rồi sinh lại `internal/db/dbgen`. Truy vấn trên bảng tenant không nhận tham số `tenant_id`; chạy chúng trong `db.InTenant`.

## 6. Triển khai một cell (lần đầu)

Trình tự:

1. Stack `state-backend`, rồi `ci-access` (role OIDC) cho account đích. Hai output `state_bucket` và `state_kms_key_arn` của `state-backend` là cấu hình backend (`bucket`, `kms_key_id`) của mọi stack khác, là biến `state_bucket_name` và `state_kms_key_arn` của `ci-access`, và là biến `CT_STATE_BUCKET`, `CT_STATE_KMS_KEY_ARN` của GitHub environment cho workflow `deploy`.
2. Tạo hai repository ECR trước, vì service cần image tồn tại khi khởi động:
   `terraform -chdir=infra/stacks/cell apply -target=module.cell.aws_ecr_repository.backend -target=module.cell.aws_ecr_repository.ingest`
3. Chạy workflow `release` (build hai image), rồi `deploy` với hai digest. `deploy` chép image vào ECR của cell theo digest, `terraform apply`, chạy task `bootstrap` (tạo role DB, IAM auth), task `migrate`, rồi chờ service ổn định.
4. Tạo tenant: chạy task `migrate` với lệnh `bootstrap-tenant -id <tenant> -name <tên>`, rồi `configure-sso` và `bootstrap-admin` (`docs/runbooks/sso.md`).
5. Onboarding nguồn: `deploy/customer/README.md`.

Cell dedicated trên Azure (ADR-0015) có trình tự riêng ở [docs/runbooks/azure-cell.md](runbooks/azure-cell.md).
