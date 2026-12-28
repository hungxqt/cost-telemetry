# ADR-0012: Cấu trúc monorepo và công cụ phát triển

- Trạng thái: Chấp nhận (2026-12-28)
- Ngày: 2026-12-24

## Bối cảnh

- Repo chứa Go (toàn bộ backend), TypeScript (frontend), Terraform, SQL migration và hợp đồng dùng chung (OpenAPI).
- Cần một cấu trúc giúp ranh giới module rõ ràng, CI đơn giản, và không trộn tên thương hiệu hay khách hàng vào mã nguồn.

## Quyết định

```text
go.mod, go.sum            một Go module: github.com/hungxqt/cost-telemetry
cmd/<entrypoint>/         api, worker, ingest, agent, migrate: chỉ wiring, không có nghiệp vụ
internal/
  platform/               nền tảng dùng chung: app, buildinfo, config, logging, telemetry, httpserver, money
  tenancy/                tenant ID và tenant context
  db/                     pgxpool, InTenant, migrate, kiểm RLS
    migrations/           migration SQL của goose (nhúng vào binary)
    queries/              truy vấn SQL cho sqlc
    dbgen/                code sinh bởi sqlc (không sửa tay)
  httpapi/                route, quyền, middleware, phản hồi lỗi
  assistant/              AI assistant: chính sách Region, tool, vòng lặp Converse, giới hạn
  transform/              DuckDB + SQL, nơi duy nhất được dùng CGO
  archtest/               test kiến trúc
api/openapi/              hợp đồng HTTP dùng chung Go ↔ TypeScript
web/                      SPA React + TypeScript + Vite
infra/modules/            module Terraform dùng lại
infra/stacks/             root stack: state-backend, ci-access, cell
build/docker/             Dockerfile của image backend
deploy/local/             tài nguyên cho Docker Compose
scripts/                  công cụ của repo (denylist, sqlc trong container)
spikes/<name>/            thử nghiệm có thời hạn; mỗi spike là một Go module riêng, module chính không import
docs/                     tài liệu tiếng Việt, ADR, runbook
```

### Quy ước

- **Module nghiệp vụ** đặt trong `internal/<domain>/` (ví dụ `cost`, `anomaly`, `workflow`) khi có nghiệp vụ thật.
  - Mỗi module tự chứa service và truy vấn của mình.
  - Module khác chỉ gọi qua hàm được export.
  - Không tạo trước thư mục rỗng.
- **`cmd/`** chỉ đọc cấu hình, dựng dependency và chạy. Mọi logic nằm trong `internal/`.
- **Ngôn ngữ** (D6):
  - Tên file, thư mục, identifier, comment trong code, log, migration, cấu hình và API dùng tiếng Anh.
  - Tài liệu trong `docs/` và runbook dùng tiếng Việt. README có bản tiếng Anh (mặc định) và tiếng Việt; `docs/architecture.en.md` là bản tóm tắt kiến trúc bằng tiếng Anh.
- **Hợp đồng HTTP:** `api/openapi/openapi.yaml` là nguồn gốc. Go route table phải khớp (contract test). TypeScript type được sinh từ file này.
  - Route table của Go viết tay, không dùng `oapi-codegen`; contract test giữ nó khớp với file OpenAPI.
- **Code sinh:** `internal/db/dbgen` (sqlc) và `web/src/api/schema.d.ts` (openapi-typescript) được commit. CI kiểm hai thư mục này khớp với nguồn.
- **Biến môi trường:** prefix `CT_`. Tài nguyên AWS dùng prefix `ct`. Biến `OTEL_*` theo chuẩn OpenTelemetry.

### Công cụ

| Việc | Công cụ | Ghi chú |
|---|---|---|
| Lint Go | golangci-lint v2 (`.golangci.yml`) | `gosec`, `errorlint`, `forbidigo` chặn `fmt.Print*` |
| Định dạng | `gofmt`, `goimports`, `terraform fmt`, `.editorconfig` | |
| SQL → Go | sqlc 1.32 | Chạy bằng image `sqlc/sqlc`; trên Windows dùng `scripts/sqlc.ps1` |
| Lỗ hổng | `govulncheck`, `npm audit`, Trivy | |
| Workflow | actionlint | |
| Task runner | `Makefile` (Linux, macOS, CI); lệnh PowerShell tương đương trong `docs/development.md` | Không thêm task runner riêng |

## Hệ quả

- Một lệnh `go test ./...` kiểm toàn bộ backend. Frontend và Terraform có lệnh riêng.
- Đổi module path (khi có GitHub organization) chỉ cần `go mod edit -module` và đổi import, có thể làm bằng công cụ.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Nhiều Go module (một module cho mỗi service) | Không cần thiết với modular monolith; phức tạp hoá việc quản lý version |
| Cấu trúc theo tầng (handlers/, services/, repositories/) cho toàn repo | Làm mờ ranh giới nghiệp vụ; khó tách module về sau |
