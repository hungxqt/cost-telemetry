# ADR-0004: Ingestion bằng Go, transformation bằng SQL trên DuckDB, lake Parquet + manifest

- Trạng thái: Đề xuất (cách chạy DuckDB chờ spike Giai đoạn 1)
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
6. **Spike Giai đoạn 1 (1 tuần)** để chốt cách chạy DuckDB:
   - **(a)** DuckDB nhúng trong `cmd/ingest`, CGO, distroless `cc`.
   - **(b)** Go chỉ ghi Parquet, phép gộp chạy bằng SQL trên PostgreSQL. Không cần CGO, nhưng chậm hơn với dữ liệu lớn.
   Tiêu chí đo trên linux/arm64 với 1 tháng CUR theo tài nguyên và 1 ngày Flow Logs của khoảng 50 account:
   - thời gian chạy;
   - RAM tối đa;
   - kích thước image;
   - độ phức tạp build trên CI và trên máy Windows.
7. **Xem lại Apache Iceberg (S3 Tables)** khi gặp một trong các điều kiện:
   - Một bảng silver vượt khoảng 1 TB.
   - Cần time travel ở cấp bảng cho restatement.
   - Có nhiều engine cùng ghi.

## Hệ quả

- Chỉ một binary cần CGO. API, worker, agent và migrate vẫn build tĩnh.
- Thứ tự ghi (dữ liệu → manifest → con trỏ) là một contract có test. Người đọc chỉ tin dữ liệu có trong manifest.
- Khi chuyển sang Iceberg, chỉ đổi lớp đọc và ghi lake. Mart và API không đổi.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Tự viết phép gộp bằng Go thuần | Viết lại một analytical engine; dễ sai và chậm hơn SQL trên engine chuyên dụng |
| AWS Glue (Spark) | Khởi động chậm, chi phí tối thiểu theo DPU, khó chạy local; không phải Go |
| Lambda | Giới hạn 15 phút và RAM |
| Iceberg ngay từ đầu | Thêm độ phức tạp; công cụ ghi từ Go chưa được kiểm chứng |
