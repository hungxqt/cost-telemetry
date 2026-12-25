# ADR-0004: Ingestion bằng Go, transformation bằng SQL trên DuckDB, lake Parquet + manifest

- Trạng thái: Chấp nhận (D11, 2026-12-25: DuckDB nhúng trong `cmd/ingest`)
- Ngày: 2026-12-24

## Bối cảnh

- Nguồn dữ liệu gồm: Data Exports (CUR 2.0, FOCUS), Cost Explorer, CloudWatch, VPC Flow Logs, Compute Optimizer, Cost Optimization Hub, Bedrock invocation logs và file upload.
- Khối lượng mỗi tenant từ vài MB tới vài chục GB mỗi tháng.
- Backend chỉ dùng Go (ADR-0009). Phép biến đổi dữ liệu lớn phải giao cho SQL và một engine phân tích; không viết lại query engine bằng Go.

## Quyết định

1. **Go điều phối và thu thập:**
   - Gọi API AWS bằng AWS SDK for Go v2, assume role chỉ đọc có ExternalId.
   - Validation, streaming, batching và xử lý lỗi theo từng nguồn.
   - Ghi Parquet thuần Go bằng `parquet-go`, không cần CGO.
2. **Transformation bằng SQL trên DuckDB:**
   - Chuẩn hoá về FOCUS, gộp Flow Logs, dựng bảng gold.
   - File SQL có version nằm trong `internal/transform/sql/`. Go chỉ nạp, chạy và kiểm kết quả.
   - DuckDB được gọi qua `duckdb/duckdb-go/v2`, cần CGO. Mã dùng DuckDB chỉ nằm trong `internal/transform`, và test kiến trúc chặn import ở nơi khác.
   - Chỉ `cmd/ingest` được build với `CGO_ENABLED=1`. Image của ingest dùng base có glibc (`distroless/cc`).
3. **Runtime:** container trên ECS Fargate, ưu tiên Spot, gọi từ Step Functions (ADR-0003). CPU và RAM đặt theo kích thước nguồn của tenant.
4. **Lake:**
   - Parquet có nén.
   - Mỗi lượt ghi vào `gold/runs/<run_id>/` kèm `manifest.json` (bảng, số dòng, checksum, schema version). Sau đó mới đổi con trỏ `gold/CURRENT`, nên người đọc không bao giờ thấy dữ liệu ghi dở.
   - `silver` ghi incremental theo partition, có watermark riêng cho từng nguồn.
5. **Bảng chuẩn** theo FOCUS (bản mới nhất mà nguồn AWS hỗ trợ), có kiểm conformance. Cột mở rộng dùng prefix riêng.
6. **Cách chạy DuckDB**, theo [spike ngày 2026-12-25](../spikes/duckdb-transform.md). Spike so sánh hai phương án:
   - **(a)** DuckDB nhúng trong `cmd/ingest`, CGO, distroless `cc`.
   - **(b)** Go chỉ ghi Parquet, phép gộp chạy bằng SQL trên PostgreSQL.

   Kết quả trên 1 tháng CUR theo tài nguyên (0,7 và 8,8 triệu dòng) và 1 ngày Flow Logs (20 triệu dòng) của 50 account: hai phương án cho mart giống hệt nhau. (a) nhanh hơn 2,5–17 lần, RSS đỉnh khoảng 0,5 GB, và không cần staging trong DB. (b) cần staging gấp 5–19 lần dữ liệu nguồn ngay trên RDS.

   **Khuyến nghị (a)**, kèm các quy tắc:
   - File import DuckDB có `//go:build cgo`; bản `!cgo` trả lỗi rõ ràng. Nhờ vậy module vẫn build, vet, test và lint được trên máy không có C compiler.
   - DuckDB chỉ đọc và ghi file cục bộ trên ephemeral storage của task. Go dùng AWS SDK để tải nguồn từ S3 và đẩy gold lên S3. Không dùng extension `httpfs`; không đưa credential vào DuckDB.
   - Luôn đặt `memory_limit`, `threads`, `temp_directory`, và tắt `autoinstall_known_extensions` / `autoload_known_extensions`.
   - CI build và test `internal/transform` với CGO trên amd64 và arm64.

   Thời gian trên Graviton thật được đo lại trong cell `dev`.
7. **Xem lại Apache Iceberg (S3 Tables)** khi gặp một trong các điều kiện:
   - Một bảng silver vượt khoảng 1 TB.
   - Cần time travel ở cấp bảng cho restatement.
   - Có nhiều engine cùng ghi.

## Hệ quả

- Chỉ một binary cần CGO. API, worker, agent và migrate vẫn build tĩnh.
- Máy Windows muốn chạy test của `internal/transform` cần gcc của MSYS2, hoặc chạy test đó trong Docker.
- Binary `ingest` lớn hơn khoảng 75 MB vì thư viện DuckDB. Thư viện native của mỗi nền tảng là 110–167 MB, nên Dockerfile không được chạy `go mod download` không tham số.
- Thứ tự ghi (dữ liệu → manifest → con trỏ) là một contract có test. Người đọc chỉ tin dữ liệu có trong manifest.
- Khi chuyển sang Iceberg, chỉ đổi lớp đọc và ghi lake. Mart và API không đổi.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Tự viết phép gộp bằng Go thuần | Viết lại một analytical engine; dễ sai và chậm hơn SQL trên engine chuyên dụng |
| AWS Glue (Spark) | Khởi động chậm, chi phí tối thiểu theo DPU, khó chạy local; không phải Go |
| Lambda | Giới hạn 15 phút và RAM |
| Iceberg ngay từ đầu | Thêm độ phức tạp; công cụ ghi từ Go chưa được kiểm chứng |

## Ghi chú triển khai (Giai đoạn 1)

- **Collector** (`internal/cur`, `internal/pipeline`): đọc `metadata/BILLING_PERIOD=YYYY-MM/<export>-Manifest.json` của Data Exports. `executionId` khác watermark thì kỳ đó được chép vào bronze. Chỉ chấp nhận file Parquet nằm trong đúng export và đúng kỳ, nên manifest không thể trỏ collector tới object khác.
- **Bronze:** `tenants/<tenant>/bronze/<source>/cur2/billing_period=YYYY-MM/<execution_id>/<file>`.
- **Gold:** `gold/runs/<run_id>/{focus_cost,mart_cost_daily}/source=<source>/billing_period=YYYY-MM/part-00000.parquet`. Manifest của run liệt kê mọi file gold, kể cả file mang sang từ run trước cho các kỳ không đổi. `CURRENT` chỉ đổi sau khi manifest đã ghi, và từ chối nếu `CURRENT` đã đổi từ lúc run bắt đầu.
- **Silver** chưa có: CUR 2.0 đã là dữ liệu chuẩn hoá theo kỳ, nên bronze đi thẳng vào gold. Silver thêm khi có nguồn cần ghép (Flow Logs, telemetry).
- **FOCUS:** tập con v1 theo FOCUS 1.2 (`BilledCost`, `EffectiveCost`, `ListCost`, `ChargeCategory`, `CommitmentDiscountId/Type`, …) cộng cột `x_`. Chưa có kiểm conformance tự động.
- **Cột bắt buộc:** transform từ chối export thiếu cột tiền hoặc cột phân bổ Savings Plans/RI (`transform.RequiredColumns`); cột mô tả thiếu thì thay bằng NULL có kiểu.
- **DuckDB bị khoá:** `enable_external_access = false`, `allowed_directories` = thư mục làm việc, tắt tự cài và tự nạp extension, `lock_configuration = true`, `TimeZone = UTC`.
- **Build:** file import DuckDB có `//go:build cgo`; bản không CGO trả `transform.ErrUnavailable`. Image `ingest` riêng trên `distroless/cc`.
