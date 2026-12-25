# Cost Telemetry

> Tên làm việc. Đổi khi có tên sản phẩm chính thức (`docs/open-decisions.md`, D4).

Nền tảng FinOps cho AWS:

- Thu thập chi phí và telemetry bằng quyền chỉ đọc.
- Chuẩn hoá dữ liệu theo FOCUS.
- Phân tích, phát hiện bất thường và đề xuất tối ưu có bằng chứng.
- Đưa hành động qua quy trình duyệt.
- Có trợ lý AI (tuỳ chọn) giải thích số liệu.

Sản phẩm triển khai theo **cell**: mỗi khách một cell riêng, trong account do nhà cung cấp quản lý hoặc trong account của chính khách. Kiến trúc vẫn sẵn sàng cho mô hình nhiều tenant dùng chung.

## Trạng thái

**Giai đoạn 0 (nền móng):** gần hoàn tất. Báo cáo ở [docs/phase-0-report.md](docs/phase-0-report.md).

## Công nghệ

| Phần | Lựa chọn |
|---|---|
| Backend | Go (một module, nhiều entrypoint: `api`, `worker`, `ingest`, `agent`, `migrate`) |
| Database | PostgreSQL 18 với pgx, sqlc, goose; Row Level Security theo tenant |
| Dữ liệu | Parquet trên S3; transformation bằng SQL trên DuckDB (chờ spike) |
| AI | Amazon Bedrock Converse + tool use, viết trực tiếp bằng Go; chỉ in-Region nếu không có phê duyệt |
| Frontend | React + TypeScript + Vite (SPA tĩnh) |
| Hạ tầng | Terraform; GitHub Actions với OIDC |

## Tài liệu

| Tài liệu | Nội dung |
|---|---|
| [docs/requirements.md](docs/requirements.md) | Mục tiêu, người dùng, chức năng, yêu cầu phi chức năng |
| [docs/architecture.md](docs/architecture.md) | Nguyên tắc, sơ đồ, entrypoint, luồng chính, đa tenant, bảo mật, vận hành |
| [docs/adr/](docs/adr/README.md) | Các quyết định kiến trúc |
| [docs/roadmap.md](docs/roadmap.md) | Giai đoạn, effort, đường găng, rủi ro |
| [docs/open-decisions.md](docs/open-decisions.md) | Quyết định đã chốt, thông tin còn thiếu, quyết định còn mở |
| [docs/development.md](docs/development.md) | Cài đặt môi trường, chạy local, kiểm thử, cấu hình |

## Bắt đầu nhanh

```sh
cp .env.example .env            # đặt mật khẩu chỉ dùng local
docker compose up --build       # postgres, migrate, api, worker
curl http://localhost:8080/api/v1/version

go test ./...                   # unit test, không cần Docker hay AWS
cd web && npm ci && npm run dev # SPA ở http://localhost:5173
```

Chi tiết và lệnh tương đương trên Windows ở [docs/development.md](docs/development.md).

## Cấu trúc repo

```text
cmd/              entrypoint: api, worker, ingest, agent, migrate
internal/         nền tảng, tenancy, db (migrations, queries, dbgen), httpapi, assistant, archtest
api/openapi/      hợp đồng HTTP dùng chung Go và TypeScript
web/              SPA
infra/modules/    module Terraform: cell, github-oidc, state-backend
infra/stacks/     root stack: state-backend, ci-access, cell
build/docker/     Dockerfile image backend
deploy/local/     tài nguyên Docker Compose
scripts/          kiểm denylist, sqlc trong container
docs/             tài liệu tiếng Việt
```

## Quy tắc chung

- **Không đưa tên thương hiệu, tên khách hàng hay định danh liên quan** vào code, tài liệu, cấu hình, test fixture hoặc đường dẫn.
  - `scripts/check-denylist.sh` (hoặc `.ps1`) kiểm mọi file và đường dẫn.
  - Danh sách từ cấm nằm **ngoài repo**: file `.denylist` ở máy (đã gitignore), hoặc secret `CT_DENYLIST` trên CI.
- Không có account ID, Region, tên miền hay secret thật trong repo. File mẫu dùng placeholder `<…>`.
- Mỗi quyết định kiến trúc là một ADR trong `docs/adr/`.
- Hạ tầng chỉ thay đổi qua Terraform.
- Số tài chính không dùng `float32`/`float64` (ADR-0011). CI chặn ở tầng mã nguồn.
