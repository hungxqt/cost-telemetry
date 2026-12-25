# Báo cáo Giai đoạn 0

Ngày: 2026-12-25. Phạm vi: các hạng mục Giai đoạn 0 không bị chặn bởi quyết định còn mở. Chưa có commit, remote, push hay tài nguyên AWS nào được tạo.

## 1. Đã triển khai

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Cấu trúc repo | Monorepo theo ADR-0012 | Toàn repo |
| Go module và skeleton | Module `github.com/hungxqt/cost-telemetry` (ban đầu là `costtelemetry`), 5 entrypoint: `api`, `worker`, `ingest`, `agent`, `migrate`. Mỗi entrypoint có graceful shutdown theo SIGTERM | `cmd/` |
| Cấu hình | Đọc biến `CT_*` qua hàm lookup tường minh; báo mọi lỗi cùng lúc; phân biệt `local/dev/stg/prod` | `internal/platform/config` |
| Logging | `slog` JSON hoặc text, gắn `service`, `environment`, `version`, `request_id`, `trace_id`, `span_id` | `internal/platform/logging` |
| Observability | OpenTelemetry: mặc định chỉ propagation, OTLP/HTTP khi bật; `otelhttp` cho API | `internal/platform/telemetry`, `internal/httpapi` |
| HTTP API | `net/http` `ServeMux`; route khai báo quyền, mặc định từ chối; request ID; recover panic; access log theo route pattern; header bảo mật; giới hạn body; lỗi RFC 9457; `/healthz`, `/readyz`, `/api/v1/version` | `internal/httpapi`, `internal/platform/httpserver` |
| Hợp đồng API | OpenAPI 3.1 có `x-ct-permission`; contract test với route Go; type TypeScript sinh tự động | `api/openapi`, `web/src/api` |
| Database | pgxpool; `InTenant` đặt tenant theo transaction; role `ct_app_rw` chỉ DML; migration goose nhúng trong binary, có advisory lock; `migrate up/status/verify/down-to/bootstrap-tenant`; kiểm RLS sau mỗi lần migrate | `internal/db`, `cmd/migrate` |
| Schema nền | `ct.tenants` (control plane), `ct.tenant_settings` (RLS), hàm `ct.current_tenant_id()` | `internal/db/migrations/00001_baseline.sql` |
| sqlc | Cấu hình, truy vấn mẫu, code sinh; ánh xạ `numeric` → `money.Decimal`, `timestamptz` → `time.Time`, `jsonb` → `json.RawMessage` | `sqlc.yaml`, `internal/db/queries`, `internal/db/dbgen` |
| Số tài chính | `money.Decimal`: phép chia và làm tròn với scale và mode tường minh; JSON dạng chuỗi; từ chối `float64` khi scan | `internal/platform/money` |
| Chính sách AI | Phân loại model in-Region, cross-Region, không xác định; bắt buộc phê duyệt cho cross-Region; bắt buộc Guardrails ở `stg`/`prod`; AI tắt là cấu hình hợp lệ | `internal/assistant/policy.go`, `cmd/agent` |
| Test kiến trúc | Chặn `float32`/`float64`; giới hạn import decimal, DuckDB, `bedrockruntime`; cấm package `log` | `internal/archtest` |
| Frontend | React 19 + TypeScript 5.9 + Vite 8; i18n vi/en tối giản; client có type từ OpenAPI; ESLint; Vitest | `web/` |
| Docker | Một image cho mọi binary không CGO (distroless static, non-root, đa kiến trúc); PostgreSQL 18 + pgvector local, chạy non-root | `build/docker`, `deploy/local` |
| Docker Compose | `postgres`, `migrate`, `api`, `worker`, `jaeger` (profile `tracing`); role giống production; không cần AWS | `docker-compose.yml`, `.env.example` |
| Terraform | Module `cell` (KMS, S3 lake và audit Object Lock, ECR, log group); `github-oidc` (role plan/deploy tách biệt); `state-backend` (KMS CMK). Root stack `cell`, `ci-access`, `state-backend` với file mẫu dùng placeholder | `infra/` |
| CI/CD | `ci.yml` (denylist, Go, integration, sqlc, web, Terraform, container, Trivy, actionlint); `release.yml` (build một lần, đẩy digest); `deploy.yml` (plan → duyệt → apply → promote digest). Action pin theo SHA | `.github/workflows` |
| Công cụ | golangci-lint v2, `.editorconfig`, `Makefile`, Dependabot, `scripts/check-denylist.{sh,ps1}` (có chế độ `w:` khớp nguyên từ), `scripts/sqlc.ps1` | Gốc repo, `scripts/` |
| Tài liệu | Requirements, architecture, roadmap, open decisions, development guide, 12 ADR | `docs/` |

## 2. Kết quả kiểm thử (máy local, Windows)

| Kiểm tra | Kết quả |
|---|---|
| `go build ./...` với `CGO_ENABLED=0` | Đạt |
| `go vet ./...` (kể cả tag `integration`) | Đạt |
| `go test ./...` | Đạt: 8 package có test |
| `go test -tags=integration ./internal/db/...` (Testcontainers, PostgreSQL 18) | Đạt 4/4: migration chạy lại được và đảo ngược được; RLS cách ly tenant (đọc, ghi chéo, không có context, role app không tắt được RLS, tenant không rò sang connection khác); kiểm RLS phát hiện bảng thiếu bảo vệ; NUMERIC 38 chữ số đi qua pgx không mất chính xác |
| golangci-lint v2.16.0 | Đạt: 0 issue |
| sqlc 1.32.0 `diff` | Đạt: code sinh khớp nguồn |
| Web: lint, typecheck, test (2), build, `npm audit --omit=dev` | Đạt; 0 lỗ hổng |
| Terraform 1.17.3: `fmt`, `validate` cho 3 module và 3 stack; `terraform test` | Đạt: 9/9 test (cell 5, github-oidc 3, state-backend 1) |
| actionlint 1.7.12 | Đạt |
| Docker Compose: build, `migrate up`, `/readyz`, `/api/v1/version`, 404 dạng problem, `bootstrap-tenant`, `migrate status` | Đạt; PostgreSQL chạy bằng user `postgres` |
| Trivy (lỗ hổng, secret, misconfig; HIGH và CRITICAL) | Đạt sau khi xử lý 3 phát hiện ở §3 |
| Denylist (danh sách tạm đặt ngoài repo, đã xoá sau khi chạy) | Sạch |

## 3. Vấn đề đã xử lý trong quá trình kiểm thử

| Vấn đề | Cách xử lý |
|---|---|
| Trivy: `golang.org/x/net` v0.63.0 có CVE mức HIGH | Nâng lên v0.64.0 |
| Trivy: bucket state dùng khoá AWS-managed | Thêm KMS CMK có xoay vòng cho bucket state |
| Trivy: Dockerfile PostgreSQL local chạy root | Thêm `USER postgres`; đã kiểm Compose chạy được |
| Denylist: từ ngắn khớp nhầm vào chuỗi hash trong `go.sum` và `package-lock.json` | Thêm cú pháp `w:term` (khớp nguyên từ) cho cả hai script |
| Log của `migrate` có hai khoá `version` | Đổi thành `schema_version` |
| `vite.config.ts` cần type của Node | Dùng `loadEnv` của Vite, không thêm `@types/node` |

## 4. Vấn đề còn tồn tại

| Vấn đề | Ảnh hưởng | Hướng xử lý |
|---|---|---|
| Lần chạy CI đầu tiên trên GitHub: `go` lỗi vì `go 1.27` khiến `setup-go` cài 1.27.4, govulncheck báo 6 lỗ hổng stdlib | Đã sửa | `go.mod` yêu cầu `go 1.27.5` |
| Job `denylist` lỗi vì chưa có secret `CT_DENYLIST` | CI chưa xanh | Chủ repository đặt secret bằng `gh secret set CT_DENYLIST` |
| `release.yml` và `deploy.yml` cần GitHub environment, biến, role và registry chưa tồn tại. Bước migrate và rollout ECS trong `deploy.yml` mới là chỗ giữ chỗ. `release.yml` đang bị tắt trên GitHub để không lỗi ở mỗi lần push | Chưa deploy được | Giai đoạn 1, sau khi có thông tin D7; bật lại bằng `gh workflow enable release.yml` |
| Dependabot đề xuất TypeScript 7, nhưng typescript-eslint và openapi-typescript chưa hỗ trợ TypeScript 6 trở lên | Không nâng được TypeScript | `dependabot.yml` bỏ qua `typescript >=6`; gỡ quy tắc khi cả hai thư viện hỗ trợ |
| `web/node_modules` có package Go của thư viện bên thứ ba, bị `./...` quét | Chỉ ảnh hưởng máy local | `go.mod` có `ignore ./web/node_modules` |
| Module `cell` chưa có mạng, RDS, ECS, ALB, WAF, VPC endpoint | Chưa dựng được cell chạy ứng dụng | Giai đoạn 1 |
| Ánh xạ sqlc `numeric` → `money.Decimal` chưa được kiểm, vì chưa có cột `numeric` | Có thể cần chỉnh khoá `db_type` | Bảng tiền đầu tiên ở Giai đoạn 1 |
| Go module path `costtelemetry` là tạm thời | Đã xử lý | Đổi thành `github.com/hungxqt/cost-telemetry` ở đầu Giai đoạn 1 |
| Chưa có xác thực người dùng: mọi route không public đều bị từ chối | Đúng thiết kế default deny | Giai đoạn 2 (SSO) |
| `worker` chưa có hàng đợi job; `ingest` chỉ có `check`; `agent` chỉ kiểm chính sách | Đúng phạm vi skeleton | Giai đoạn 1 và 5 |
| Docker Desktop trên máy này không chia sẻ thư mục repo, nên lệnh bind-mount trong `Makefile` (sqlc) không chạy được ở đây | Chỉ ảnh hưởng máy local | `scripts/sqlc.ps1` dùng `docker cp`; Compose không bind-mount |
| Lần đầu chạy integration test trên Windows chậm (kéo image, Ryuk) | Thời gian phát triển | CI chạy trên Linux |
| Chưa có `CODEOWNERS` và kênh báo cáo lỗ hổng | Quy trình review và bảo mật | Khi có GitHub organization |
| Tài liệu mẫu và test fixture dùng account ID ví dụ `111122223333` của AWS (chỉ trong test mock), placeholder `<…>` trong file cấu hình mẫu | Không có giá trị thật nào | Không cần xử lý |

## 5. Quyết định cần xác nhận trước Giai đoạn 1

1. **D10, phạm vi MVP.** Khuyến nghị ở `docs/open-decisions.md` §4.
2. **D7, thông tin provisioning tối thiểu cho Giai đoạn 1:**
   - GitHub organization và tên repository;
   - AWS account cho `dev` (và việc `dev` có chung account với `stg` hay không);
   - xác nhận Region `ap-southeast-1`;
   - quy tắc tổ chức bắt buộc (SCP, permissions boundary, tag policy).
3. **ADR-0003 đổi hàng đợi job từ SQS sang PostgreSQL.** Lý do là phù hợp Dedicated Cell, mạng hạn chế và chạy local không cần AWS. Đây là thay đổi thực chất so với bản đề xuất trước, cần bạn đồng ý.
4. **D5, quy mô dự kiến.** Không chặn việc viết code, nhưng cần để định cỡ RDS, task ingest và tiêu chí của spike DuckDB.

Các mục NFR-AVL, NFR-REC, NFR-RES và NFR-AUD cần khách xác nhận trước khi dựng `stg`/`prod`, không chặn Giai đoạn 1 ở `dev`. D3 (model AI) không chặn MVP, nhưng nên kiểm lại ở đầu Giai đoạn 1.
