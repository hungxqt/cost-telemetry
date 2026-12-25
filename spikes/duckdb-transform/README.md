# Spike: cách chạy phép biến đổi dữ liệu (ADR-0004, D11)

Spike có thời hạn để chọn giữa hai cách chạy transformation:

- **(a) `duckdb`:** DuckDB nhúng trong Go (CGO) đọc Parquet nguồn, ghi bảng gold dạng Parquet kèm `manifest.json` và `gold/CURRENT`, rồi Go chép mart đã gộp vào PostgreSQL bằng `COPY`.
- **(b) `postgres`:** Go đọc Parquet nguồn bằng parquet-go, `COPY` vào bảng staging trong PostgreSQL, rồi SQL trong PostgreSQL dựng cùng mart đó.

Kết quả và khuyến nghị: [`docs/spikes/duckdb-transform.md`](../../docs/spikes/duckdb-transform.md).

## Thành phần

| Đường dẫn | Nội dung |
|---|---|
| `dataset/` | Sinh dữ liệu giả theo tên cột và kiểu Parquet của CUR 2.0 (khoảng 50 cột) và VPC Flow Logs. Tất định theo seed, không có định danh thật |
| `cmd/gen` | Ghi dữ liệu giả thành nhiều file Parquet (Snappy), giống Data Exports |
| `cmd/bench` | Chạy một phương án từ đầu đến cuối, in một dòng JSON: thời gian từng bước, RSS, CPU, dung lượng gold hoặc staging, và checksum của mart |
| `sql/duckdb/`, `sql/postgres/` | Cùng một logic viết cho hai engine |
| `run.ps1` | Chạy mọi tổ hợp trong Docker, mỗi lượt một container PostgreSQL mới có giới hạn CPU và RAM |
| `results/` | Kết quả JSON của lần đo được dùng trong báo cáo |

Spike là một Go module riêng. Module chính không import được code ở đây, và `go build ./...` ở thư mục gốc không build nó.

## Chạy lại

Cần Docker có ít nhất 4 CPU, 12 GB RAM và khoảng 25 GB đĩa trống.

```powershell
cd spikes/duckdb-transform
./run.ps1 -Build -Generate          # build image, sinh dữ liệu, chạy cả 6 tổ hợp
./run.ps1 -Datasets flow -Modes postgres
```

Mặc định:
- container `bench` có 2 CPU và 4 GB RAM;
- PostgreSQL 18 có 2 CPU và 8 GB RAM;
- DuckDB dùng `threads = 2` và `memory_limit = 3GB`.

Có thể đổi bằng tham số của `run.ps1` và cờ của `bench`.

Dữ liệu nằm trong named volume `ct-spike-data`. Xoá khi không cần nữa:

```powershell
docker volume rm ct-spike-data
docker network rm ct-spike
```

## Giới hạn

- Dữ liệu là dữ liệu giả. Phân bố giá trị, độ dài chuỗi và số khoá tag khác dữ liệu thật, nên chỉ so sánh hai phương án với nhau, không dùng số tuyệt đối để định cỡ.
- Phép ánh xạ FOCUS ở đây là bản rút gọn để đo. Bản dùng thật phải theo đặc tả FOCUS và được kiểm conformance.
