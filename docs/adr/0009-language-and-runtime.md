# ADR-0009: Go là ngôn ngữ backend duy nhất

- Trạng thái: **Chấp nhận**
- Ngày: 2026-12-24
- Người quyết định: chủ sản phẩm (quyết định D1)

## Bối cảnh

Backend có năm nhóm việc:

- API và nghiệp vụ: workflow, RBAC, tính toán tài chính.
- Background worker.
- Thu thập dữ liệu từ AWS.
- Biến đổi dữ liệu lớn: CUR, VPC Flow Logs.
- Trợ lý AI gọi Amazon Bedrock.

Dùng nhiều ngôn ngữ backend đồng nghĩa với nhiều toolchain, nhiều bộ dependency và nhiều pipeline CI. Nguy cơ lớn hơn là cùng một nghiệp vụ bị viết hai lần ở hai ngôn ngữ. Đội cần một hệ sinh thái thống nhất để phát triển, kiểm thử và vận hành lâu dài.

Phần lớn tải là chờ I/O (Bedrock, API AWS, PostgreSQL). Phép biến đổi dữ liệu lớn được giao cho SQL và một engine phân tích chuyên dụng, không viết lại bằng code ứng dụng.

## Quyết định

1. **Go là ngôn ngữ duy nhất cho mọi thành phần backend**: API, business logic, xác thực và phân quyền, background worker, ingestion, data processing, AI agent, migration. Không dùng Python, Rust hay TypeScript cho backend.
2. **Frontend** dùng React + TypeScript + Vite (ADR-0007). **Hạ tầng** dùng Terraform (ADR-0010). **Database** dùng PostgreSQL.
3. **Modular monolith:**
   - Một Go module (`github.com/hungxqt/cost-telemetry`), các entrypoint `cmd/api`, `cmd/worker`, `cmd/ingest`, `cmd/agent`, `cmd/migrate`.
   - Các entrypoint dùng chung domain model, nghiệp vụ, cấu hình, phân quyền, truy cập DB và observability trong `internal/`.
   - Một entrypoint không mặc định trở thành một ECS service riêng. Cách đóng gói và chạy do ADR-0010 quyết định.
4. **Nguyên tắc viết code:**
   - Ưu tiên standard library.
   - Dependency injection tường minh qua tham số, không dùng biến toàn cục cho dependency.
   - Truyền `context.Context` xuyên suốt; mọi lời gọi ra ngoài có timeout và hủy được.
   - Concurrency có giới hạn.
   - Graceful shutdown khi nhận SIGTERM.
   - Chỉ tạo interface khi đã có ít nhất hai cách cài đặt, hoặc khi cần thay thế trong test.
5. **Số tài chính** không dùng `float32`/`float64`. Dùng kiểu decimal chính xác và PostgreSQL `NUMERIC` (ADR-0011).
6. **CGO:**
   - Mặc định `CGO_ENABLED=0` cho mọi binary.
   - Chỉ bật CGO cho workload thực sự cần thư viện native, hiện chỉ dự kiến DuckDB trong bước transformation của `cmd/ingest`.
   - Mã dùng CGO nằm trong `internal/transform`. Test kiến trúc chặn import DuckDB ở nơi khác.

## Lựa chọn thư viện

Phiên bản và ngày phát hành dưới đây được kiểm qua Go module proxy ngày 2026-12-24.

| Nhu cầu | Lựa chọn | Phiên bản | Đánh giá | Trạng thái |
|---|---|---|---|---|
| HTTP router | `net/http` `ServeMux` (Go 1.22+) | stdlib | Có định tuyến theo method và wildcard path; `r.Pattern` cho log và trace. Chi (v5.5.0, 2026-10) vẫn được duy trì nhưng không thêm tính năng cần thiết | **Dùng stdlib**, không dùng Chi |
| PostgreSQL driver | `jackc/pgx/v5` + `pgxpool` | v5.13.0 (2026-11) | Driver Go phổ biến nhất, hỗ trợ đầy đủ kiểu PostgreSQL, binary protocol, `sql.Scanner` | **Chọn** |
| SQL code generation | `sqlc` | v1.32.0 (2026-12) | Sinh code type-safe từ SQL, hợp với hướng "SQL là nơi định nghĩa phép tính". Binary sqlc cần CGO khi build từ source, nên chạy bằng container image hoặc release binary; code sinh ra không cần CGO | **Chọn** |
| Migration | `pressly/goose/v3`, Provider API + `embed.FS` + advisory lock | v3.30.2 (2026-11) | Migration nhúng trong binary `migrate`; khoá PostgreSQL chống chạy chồng | **Chọn** |
| Logging | `log/slog` | stdlib | JSON, gắn `request_id`, `trace_id`, `tenant_id` qua context | **Chọn** |
| Observability | OpenTelemetry Go (`otel`, `sdk`, `otlptracehttp`, `otelhttp`) | v1.48.0 / v0.73.0 (2026-12) | Chuẩn mở; exporter OTLP/HTTP đọc biến `OTEL_*` chuẩn; mặc định chỉ propagation, không cần endpoint | **Chọn** |
| AWS | AWS SDK for Go v2 (`config`, `sts`, `s3`, `costexplorer`, `bedrockruntime`…) | core v1.51.2 (2026-12) | Chính chủ, phát hành liên tục; mỗi dịch vụ là một module riêng nên chỉ kéo phần cần dùng | **Chọn**, thêm từ Giai đoạn 1 |
| Decimal | `shopspring/decimal`, bọc trong `internal/platform/money` | v1.6.0 (2026-10) | Độ chính xác tuỳ ý, được duy trì. Phép chia và làm tròn của lớp bọc luôn nhận scale và rounding mode tường minh, không dùng `DivisionPrecision` toàn cục. `cockroachdb/apd/v3` (v3.2.3, 2026-03) chặt chẽ hơn nhưng API nặng hơn. `govalues/decimal` (2025-01) giới hạn 19 chữ số, không đủ cho số tiền VND với 10 chữ số thập phân. Adapter `pgx-shopspring-decimal` không có bản phát hành từ 2022, nên không dùng; NUMERIC đi qua dạng text | **Chọn** |
| Parquet | `parquet-go/parquet-go` | v0.34.1 (2026-12) | Thuần Go, không CGO; đọc ghi theo row group, có streaming | **Chọn** cho ingestion, Giai đoạn 1 |
| Analytical engine | DuckDB qua `duckdb/duckdb-go/v2` | v2.20001.0 (2026-11) | Thư viện chính chủ, có sẵn thư viện tĩnh cho linux-amd64, linux-arm64, darwin, windows-amd64. **Cần CGO** và C toolchain lúc build | **Chọn có điều kiện**: chỉ trong `internal/transform`, chốt sau spike Giai đoạn 1 (ADR-0004) |
| Arrow | `apache/arrow-go/v18` | v18.9.0 (2026-11) | Đã là dependency của duckdb-go; dùng trực tiếp khi cần trao đổi dữ liệu cột với DuckDB | **Khi cần** |
| Vector | `pgvector/pgvector-go` | v0.4.1 (2026-07) | Kiểu `vector` cho pgx | **Chọn**, Giai đoạn 5 |
| Excel | `xuri/excelize/v2` | v2.11.1 (2026-11) | Thư viện Excel thuần Go phổ biến nhất | **Chọn**, Giai đoạn 3 |
| PDF | chưa chọn | — | `go-pdf/fpdf` không có bản phát hành từ 2023; `johnfercher/maroto/v2` (v2.4.4, 2026-10) được duy trì nhưng hạn chế về bố cục. Phương án khác: HTML → PDF bằng Chromium headless | **Mở**, quyết định trước Giai đoạn 6 |
| OIDC / SAML | `coreos/go-oidc/v3`; `crewjam/saml` | v3.22.0 / v0.6.5 (2026-12) | Đều được duy trì. SAML cần review bảo mật kỹ | **Đề xuất**, Giai đoạn 2 |
| Test | `testing` + `testcontainers-go` (module postgres) | v0.45.0 (2026-11) | Integration test chạy PostgreSQL thật với role giống production. Đặt sau build tag `integration`, nên unit test không cần Docker | **Chọn** |
| YAML trong test | `go.yaml.in/yaml/v3` | v3.0.6 (2026-10) | Bản được duy trì thay cho `gopkg.in/yaml.v3` (không cập nhật từ 2022). Chỉ dùng trong contract test | **Chọn** |
| Lint | `golangci-lint` v2 | v2.16.0 (2026-12) | Tổng hợp `staticcheck`, `gosec`, `errorlint`… | **Chọn** |
| Lỗ hổng thư viện | `govulncheck` | v1.11.0 (2026-12) | Chỉ báo lỗ hổng ở code thực sự được gọi | **Chọn** |
| AI agent framework | không dùng | — | Vòng lặp Converse + tool use tự viết, gọn và đủ cho nhu cầu (ADR-0006) | **Không dùng framework** |

## Hệ quả

- Một toolchain, một bộ dependency, một pipeline CI cho backend. Nghiệp vụ chỉ có một bản cài đặt.
- AI agent không dùng framework có sẵn, nên phải tự viết vòng lặp tool use, structured output, giới hạn vòng và theo dõi token. Phạm vi được giữ ở một vòng lặp đơn giản, không xây framework tổng quát.
- DuckDB kéo theo CGO cho `cmd/ingest`:
  - Image của ingest phải dùng base có glibc (distroless `cc`) và build trên Linux.
  - Lập trình viên Windows cần C toolchain (MinGW hoặc Zig) hoặc build trong container.
  - Các entrypoint còn lại vẫn build tĩnh.
- Một số thư viện chưa trưởng thành bằng hệ sinh thái khác, cụ thể là PDF và SAML. Các điểm này được ghi thành quyết định mở có thời hạn.

## Điều kiện xem xét lại

Chỉ cân nhắc thêm một ngôn ngữ backend khác khi có ít nhất một điều kiện sau. Mọi thay đổi phải có ADR riêng.

- Benchmark chứng minh Go không đáp ứng yêu cầu hiệu năng.
- Có dependency nghiệp vụ bắt buộc mà hệ sinh thái Go không hỗ trợ.
- Chi phí tự cài đặt và duy trì bằng Go cao hơn rõ rệt so với dùng một runtime chuyên biệt.
- Xuất hiện workload AI/ML chuyên sâu cần hệ sinh thái khác.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Go + Python cho AI và data engineering | Hai toolchain, nguy cơ nghiệp vụ bị viết hai lần; Bedrock Converse và DuckDB đều dùng được từ Go |
| Rust + Python | Tốc độ ra MVP chậm nhất; thư viện agent và Excel/PDF hạn chế; ba ngôn ngữ trong repo |
| TypeScript cho backend | Kiểu số và hệ sinh thái xử lý dữ liệu lớn kém hơn; không phù hợp định hướng của đội |
