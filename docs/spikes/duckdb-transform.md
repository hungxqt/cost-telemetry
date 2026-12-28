# Spike: cách chạy phép biến đổi dữ liệu (D11, ADR-0004)

- Ngày đo: 2026-12-25
- Mã nguồn và cách chạy lại: [`spikes/duckdb-transform`](../../spikes/duckdb-transform/README.md)
- Kết quả gốc (JSON): [`spikes/duckdb-transform/results`](../../spikes/duckdb-transform/results)

## 1. Câu hỏi

ADR-0004 để mở cách chạy transformation:

- **(a) DuckDB nhúng** trong `cmd/ingest` (CGO, distroless `cc`). DuckDB đọc Parquet nguồn, ghi bảng gold dạng Parquet kèm manifest, rồi Go chép mart đã gộp vào PostgreSQL.
- **(b) SQL trên PostgreSQL.** Go đọc Parquet bằng parquet-go, `COPY` vào bảng staging, rồi PostgreSQL dựng mart. Không cần CGO.

Tiêu chí: thời gian chạy, RAM tối đa, kích thước image, độ phức tạp build trên CI và trên Windows.

## 2. Cách đo

**Dữ liệu giả**, sinh tất định theo seed:

| Bộ dữ liệu | Mô tả | Số dòng | Parquet nguồn |
|---|---|---|---|
| `cur-daily` | CUR 2.0 theo ngày, có resource ID: 50 account × 400 tài nguyên, 1 tháng | 709.454 | 46 MB, 1 file |
| `cur-hourly` | CUR 2.0 theo giờ, có resource ID: 50 account × 200 tài nguyên, 1 tháng | 8.754.226 | 527 MB, 9 file |
| `flow` | VPC Flow Logs 1 ngày, 50 account × 100 ENI | 20.000.000 | 1.015 MB, 10 file |

Dữ liệu CUR có khoảng 50 cột với đúng tên và kiểu của CUR 2.0, gồm hai cột map (`product`, `resource_tags`). Có đủ các loại dòng chính: Usage, SavingsPlanCoveredUsage/Negation/RecurringFee, DiscountedUsage, RIFee, Tax, Credit.

**Phép biến đổi**, giống nhau ở hai phương án:
- CUR → bảng FOCUS rút gọn: `ChargeCategory`, BilledCost, EffectiveCost (tính theo Savings Plan và RI), ListCost. Sau đó gộp thành mart theo ngày × account × dịch vụ × Region × loại phí × tag `project`.
- Flow Logs → mart theo giờ × ENI × chiều × loại lưu lượng (private/Internet), chỉ tính dòng `ACCEPT`.
- Tiền chuyển từ `double` của nguồn sang `DECIMAL(38,10)` qua dạng chuỗi ngắn nhất (shortest round-trip), để hai engine làm tròn như nhau.

**Môi trường:**
- Docker Desktop trên Windows: VM linux/amd64, 4 vCPU, 16 GB RAM.
- Container `bench` giới hạn 2 CPU, 4 GB RAM. DuckDB `threads = 2`, `memory_limit = 3GB`.
- PostgreSQL 18.7 giới hạn 2 CPU, 8 GB RAM (`shared_buffers = 2GB`, `work_mem = 64MB`, bảng `UNLOGGED`). Mỗi lượt dùng một container mới.
- DuckDB v2.0.1 qua `duckdb-go/v2` v2.20001.0; parquet-go v0.34.1; pgx v5.13.0.

**Kiểm đúng:** mỗi lượt ghi mart vào cùng một bảng PostgreSQL. Bench tính số dòng, tổng từng cột tiền và MD5 của toàn bộ mart đã sắp xếp.

## 3. Kết quả

### 3.1 Độ đúng

Ở cả ba bộ dữ liệu, hai phương án cho **mart giống hệt nhau**: cùng số dòng, cùng tổng tiền đến 10 chữ số thập phân, cùng MD5.

| Bộ dữ liệu | Dòng mart | MD5 (cả hai phương án) |
|---|---|---|
| `cur-daily` | 292.514 | `4e4379fb0040069e552f4fd70f748a66` |
| `cur-hourly` | 189.646 | `39c97beeae0dc67b8717e40b08205fac` |
| `flow` | 480.000 | `8a0339a402f727bd4442212189b7e104` |

### 3.2 Thời gian và tài nguyên

CPU là tổng CPU-giây của process `bench` và của PostgreSQL.

| Bộ dữ liệu | Phương án | Thời gian | Nhanh hơn | CPU | RAM `bench` (RSS) | RAM PostgreSQL (đỉnh cgroup) | Dữ liệu trung gian |
|---|---|---|---|---|---|---|---|
| `cur-daily` | (a) DuckDB | **15,9 s** | 2,5× | 24 s | 367 MB | 327 MB | Gold Parquet 14 MB |
| | (b) PostgreSQL | 39,7 s | | 56 s | 124 MB | 1.336 MB | Staging 804 MB trong DB |
| `cur-hourly` | (a) DuckDB | **79,3 s** | 4,0× | 154 s | 503 MB | 262 MB | Gold Parquet 149 MB |
| | (b) PostgreSQL | 320,7 s | | 526 s | 198 MB | 2.509 MB | Staging 9.911 MB trong DB |
| `flow` | (a) DuckDB | **17,4 s** | 17× | 27 s | 508 MB | 422 MB | Gold Parquet 5 MB |
| | (b) PostgreSQL | 299,1 s | | 535 s | 124 MB | 2.031 MB | Staging 5.390 MB trong DB |

Thời gian từng bước:

| Lượt | Bước | Thời gian |
|---|---|---|
| `cur-hourly` (a) | Đọc CUR, dựng FOCUS, ghi gold Parquet | 75,0 s |
| | Manifest + `CURRENT` | 0,2 s |
| | Gộp mart, `COPY` vào PostgreSQL | 4,0 s |
| `cur-hourly` (b) | Go đọc Parquet, `COPY` vào staging | 145,0 s |
| | Dựng FOCUS (`CREATE TABLE AS`) | 95,5 s |
| | Gộp mart | 80,0 s |
| `flow` (b) | Go đọc Parquet, `COPY` vào staging | 135,9 s |
| | Gộp mart | 163,2 s |

**Lần chạy đầu bị lỗi:** lượt `flow` (b) hết đĩa (`No space left on device` khi PostgreSQL ghi file tạm). Lý do: các lượt trước để lại volume dữ liệu của PostgreSQL, trong đó có 10,6 GB của lượt `cur-hourly` (b). Sau khi dọn volume và sửa `run.ps1` (`docker rm -v`), lượt này được chạy lại riêng; số liệu ở trên là của lần chạy lại.

### 3.3 Build và đóng gói

| Tiêu chí | Kết quả |
|---|---|
| Kích thước binary | `bench` (có DuckDB, pgx, parquet-go): 88,7 MB trên amd64, 82,9 MB trên arm64. `gen` (thuần Go, parquet-go): 11,5 MB. Image amd64 trên distroless `cc`: 186 MB |
| Build lần đầu, cache trống (kéo image Go, tải module, link DuckDB) | 623 s |
| Build lại sau khi sửa code Go, cache còn | 30 s, gồm link lại DuckDB |
| Cross-build linux/arm64 trên máy amd64 (`gcc-aarch64-linux-gnu`) | Thành công, 712 s khi cache trống (cài cross toolchain, tải thư viện arm64, link) |
| Chạy image arm64 qua giả lập QEMU (chỉ kiểm chạy được, không đo hiệu năng) | Thành công: DuckDB v2.0.1 chạy được, mart giống hệt bản amd64 (cùng MD5 trên bộ dữ liệu nhỏ) |
| Windows, không có C toolchain | `duckdb-go` không build được, kể cả với `CGO_ENABLED=0` ("build constraints exclude all Go files in libduckdb/windows-amd64"). Cần gcc của MSYS2 (`mingw-w64-ucrt-x86_64-gcc`) theo README của `duckdb-go` |
| Extension | Bản build tĩnh có sẵn `parquet`, `json`, `icu`, `core_functions`, `tpch`, `tpcds`, `autocomplete`. Đã tắt `autoinstall_known_extensions` và `autoload_known_extensions`, nên DuckDB không tải gì từ Internet. Điều này cần cho Customer-Hosted Cell không có Internet |
| Thư viện native tải về | Mỗi nền tảng khoảng 110–167 MB (`go.duckdb.org/libduckdb/*`). `go mod download` không có tham số sẽ tải cả 5 nền tảng (khoảng 720 MB) |

## 4. Đánh giá

**(a) DuckDB nhúng có lợi rõ ở mọi bộ dữ liệu:**
- Nhanh hơn 2,5–17 lần, và tổng CPU thấp hơn 2,3–20 lần.
- RAM bị chặn bởi `memory_limit`; RSS đỉnh khoảng 0,5 GB với giới hạn 3 GB.
- Không dùng đĩa hay CPU của RDS cho phép biến đổi. PostgreSQL chỉ nhận mart đã gộp: bước gộp và chép mart của `cur-hourly` mất 4 giây cho 190 nghìn dòng.
- Gold Parquet nhỏ (5–149 MB) và dùng lại được cho các bước sau mà không phải đọc lại nguồn.

**(b) SQL trên PostgreSQL có ba vấn đề:**
- **Staging chiếm đĩa DB gấp 5–19 lần dữ liệu nguồn** (9,9 GB cho 527 MB CUR theo giờ; 5,4 GB cho 1 GB Flow Logs). Phần này phải nằm trên RDS dùng chung với API, nên kéo theo dung lượng, IOPS và vacuum.
- **Phép biến đổi cạnh tranh tài nguyên với API.** Trong lượt `flow`, PostgreSQL dùng 371 CPU-giây trên giới hạn 2 CPU.
- **Thời gian tăng nhanh hơn DuckDB khi dữ liệu lớn hơn:** chậm hơn 2,5 lần ở bộ nhỏ nhất, 17 lần ở Flow Logs. Riêng bước nạp (Go đọc Parquet rồi `COPY`) đã chậm hơn toàn bộ phương án (a).

**Chi phí của (a):**
- CGO chỉ trong `cmd/ingest`. Image riêng trên distroless `cc`; các entrypoint khác vẫn build tĩnh.
- Máy Windows cần MSYS2 gcc, hoặc build và test phần DuckDB trong Docker.
- Build lâu hơn và thư viện native lớn.

## 5. Khuyến nghị

**Chọn (a): DuckDB nhúng trong `cmd/ingest`.** Giữ (b) làm phương án dự phòng như ADR-0004 đã ghi.

Cách đưa vào module chính:

1. Code dùng DuckDB chỉ nằm trong `internal/transform` (test kiến trúc đã chặn import ở nơi khác).
   - File import DuckDB có `//go:build cgo`.
   - Bản `!cgo` trả lỗi rõ ràng: "built without DuckDB".
   - Từ Go 1.20, máy không có C compiler tự tắt cgo. Vì vậy `go build ./...`, `go vet`, `go test` và golangci-lint vẫn chạy trên Windows không có gcc; chỉ test của `internal/transform` cần CGO.
2. CI Linux build và test `internal/transform` với `CGO_ENABLED=1`, trên cả amd64 và arm64 (cross-build như spike).
3. Image `ingest` riêng trên `gcr.io/distroless/cc-debian13:nonroot`. Image hiện tại (static) giữ cho `api`, `worker`, `agent`, `migrate`. Bỏ `go mod download` không tham số trong Dockerfile để không tải thư viện native của nền tảng khác.
4. DuckDB không đọc S3 trực tiếp. Go dùng AWS SDK (role của task) tải file nguồn vào ephemeral storage của Fargate, DuckDB đọc file cục bộ, rồi Go tải gold lên S3 và đổi `CURRENT`. Như vậy không cần extension `httpfs`, không phải đưa credential vào DuckDB, và không cần Internet. Ephemeral storage được đặt theo kích thước nguồn của tenant (tối đa 200 GiB).
5. Luôn đặt `memory_limit`, `threads`, `temp_directory` theo CPU và RAM của task, và tắt tự tải extension.
6. Quy tắc chuyển `double` → `DECIMAL(38,10)` qua dạng chuỗi ngắn nhất được ghi vào ADR-0011, và có golden test.

## 6. Giới hạn của spike và cách kiểm

| Điểm | Lý do | Kiểm khi nào |
|---|---|---|
| Thời gian trên Graviton (linux/arm64) | CI job `transform (linux/arm64)` kiểm kết quả trên runner arm64 nhưng không đo thời gian; giả lập QEMU không cho số có nghĩa | Chạy `run.ps1` (hoặc task Fargate arm64) trong cell `dev` |
| Dữ liệu thật | Phân bố giá trị, số khoá tag, độ dài chuỗi khác dữ liệu giả | Lượt ingest đầu tiên với tenant thật; đối chiếu Cost Explorer (≤ 0,5%) |
| Quy mô lớn hơn (hàng chục đến hàng trăm triệu dòng CUR mỗi tháng) | Chưa có D5 | Khi có D5: chạy lại `gen` với số account và tài nguyên tương ứng |
| Thời gian tải từ S3 và ghi lên S3 | Spike đọc từ đĩa cục bộ | Collector CUR ở Giai đoạn 1 |
