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
| `api` | `http://localhost:8080` (`/healthz`, `/readyz`, `/api/v1/version`) |
| `worker` | Chờ job (bộ xử lý job có từ Giai đoạn 1) |
| `jaeger` | Chỉ có khi chạy `docker compose --profile tracing up` và đặt `CT_TRACES_EXPORTER=otlp` trong `.env`. Xem trace ở `http://localhost:16686` |

Tạo tenant local:

```sh
docker compose run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id local -name "Local tenant"
```

Image PostgreSQL local nhúng sẵn script init, không bind-mount thư mục repo. Nhờ vậy Compose vẫn chạy khi Docker Desktop không chia sẻ thư mục chứa repo.

## 3. Kiểm thử

| Loại | Lệnh | Cần |
|---|---|---|
| Unit test Go | `go test ./...` | Không cần Docker |
| Integration test Go (PostgreSQL thật, role giống production, RLS) | `go test -tags=integration ./internal/db/...` | Docker |
| Lint Go | `golangci-lint run ./...` | |
| Kiểm code sqlc | Linux/macOS: `make sqlc-diff`; Windows: `scripts/sqlc.ps1 diff` | Docker |
| Sinh lại code sqlc | Linux/macOS: `make sqlc`; Windows: `scripts/sqlc.ps1 generate` | Docker |
| Web | `cd web && npm run gen:api && npm run lint && npm run typecheck && npm test && npm run build` | |
| Terraform | `terraform fmt -check -recursive infra`, rồi trong từng thư mục module/stack: `terraform init -backend=false`, `terraform validate`, `terraform test` | Không cần AWS (mock provider) |
| Denylist | `DENYLIST_FILE=<file> sh scripts/check-denylist.sh` hoặc `scripts/check-denylist.ps1 -Denylist <file>` | File từ cấm ngoài repo. Mỗi dòng một từ, khớp ở mọi vị trí. Tiền tố `w:` chỉ khớp nguyên từ: dùng cho từ ngắn để không khớp nhầm vào chuỗi hash trong lock file |

Trên Linux/macOS, `make check` chạy gần đủ các bước trên (trừ integration test và denylist).

### Test kiến trúc (`internal/archtest`)

- Chặn `float32`/`float64` trong `cmd/` và `internal/`. Ngoại lệ phải ghi vào `floatAllowed` kèm lý do (ADR-0011).
- Giới hạn import:
  - `shopspring/decimal` chỉ trong `internal/platform/money`;
  - DuckDB chỉ trong `internal/transform`;
  - `bedrockruntime` chỉ trong `internal/assistant`;
  - cấm package `log` (dùng `log/slog`).

### Hợp đồng API

`api/openapi/openapi.yaml` là nguồn gốc. `internal/httpapi/contract_test.go` bắt route Go và file OpenAPI phải khớp, gồm cả `x-ct-permission`. Sau khi sửa OpenAPI, chạy `npm run gen:api` trong `web/`.

## 4. Cấu hình

Mọi biến dùng prefix `CT_`. Giá trị thiếu hoặc sai được báo cùng lúc khi khởi động.

| Biến | Mặc định | Dùng bởi | Ý nghĩa |
|---|---|---|---|
| `CT_ENVIRONMENT` | bắt buộc | tất cả | `local`, `dev`, `stg`, `prod`. `stg` và `prod` áp baseline chặt |
| `CT_LOG_LEVEL` | `info` | tất cả | `debug`, `info`, `warn`, `error` |
| `CT_LOG_FORMAT` | `json` | tất cả | `json` hoặc `text` |
| `CT_TRACES_EXPORTER` | `none` | tất cả | `none` hoặc `otlp`. Khi `otlp`, endpoint lấy từ `OTEL_EXPORTER_OTLP_ENDPOINT` |
| `CT_DATABASE_URL` | bắt buộc | api, worker, ingest | URL PostgreSQL của role ứng dụng, không chứa mật khẩu |
| `CT_DATABASE_PASSWORD` | — | api, worker, ingest | Mật khẩu (ECS lấy từ Secrets Manager) |
| `CT_DATABASE_MAX_CONNS` | `10` | api, worker, ingest | 1–200 |
| `CT_MIGRATION_DATABASE_URL`, `CT_MIGRATION_DATABASE_PASSWORD`, `CT_MIGRATION_DATABASE_MAX_CONNS` | | migrate | Như trên, cho role owner |
| `CT_HTTP_ADDR` | `:8080` | api | |
| `CT_HTTP_READ_HEADER_TIMEOUT`, `CT_HTTP_READ_TIMEOUT`, `CT_HTTP_WRITE_TIMEOUT`, `CT_HTTP_IDLE_TIMEOUT`, `CT_HTTP_SHUTDOWN_TIMEOUT` | `5s`, `30s`, `60s`, `120s`, `20s` | api | |
| `CT_HTTP_MAX_BODY_BYTES` | `1048576` | api | |
| `CT_HTTP_HSTS` | `true` | api | Tắt khi chạy HTTP local |
| `CT_AWS_REGION` | — | | Region mặc định cho tích hợp AWS |
| `CT_AI_ENABLED` | `false` | agent | Tắt AI không ảnh hưởng chức năng FinOps cốt lõi |
| `CT_AI_REGION` | `CT_AWS_REGION` | agent | Region gọi Bedrock |
| `CT_AI_MODEL_ID`, `CT_AI_EMBEDDING_MODEL_ID` | — | agent | Model ID, inference profile hoặc ARN |
| `CT_AI_GUARDRAIL_ID`, `CT_AI_GUARDRAIL_VERSION` | — | agent | Bắt buộc ở `stg` và `prod` khi bật AI |
| `CT_AI_ALLOW_CROSS_REGION`, `CT_AI_CROSS_REGION_APPROVAL_REF` | `false`, — | agent | Cả hai phải có để dùng profile Geo hoặc Global (ADR-0006) |

## 5. Quy ước

- **Code:** tiếng Anh cho identifier, comment, log và thông báo lỗi. Tài liệu trong `docs/` bằng tiếng Việt.
- **Thiết kế:** dependency truyền qua tham số; không dùng biến toàn cục cho dependency. Mọi I/O nhận `context.Context`. Chỉ tạo interface khi có nhu cầu thực tế.
- **Migration:**
  - File mới trong `internal/db/migrations/`, đặt tên `NNNNN_<mô_tả>.sql`, luôn có phần `-- +goose Down`.
  - Bảng có `tenant_id` phải `ENABLE` + `FORCE ROW LEVEL SECURITY` và có policy; `migrate up` sẽ fail nếu thiếu.
  - Quyền cấp tường minh cho `ct_app_rw`.
  - Thay đổi phá vỡ tương thích chia thành hai lần phát hành (expand/contract).
- **Truy vấn:** viết trong `internal/db/queries/`, rồi sinh lại `internal/db/dbgen`. Truy vấn trên bảng tenant không nhận tham số `tenant_id`; chạy chúng trong `db.InTenant`.
