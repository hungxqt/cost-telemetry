# ADR-0002: API không giữ trạng thái; màn hình đọc mart tính sẵn

- Trạng thái: Đề xuất
- Ngày: 2026-12-24

## Bối cảnh

- Dữ liệu chi phí thay đổi theo lượt ingest, từ mỗi giờ tới mỗi ngày, nhưng được đọc rất nhiều lần.
- Nếu tính toán lúc nhận request, độ trễ sẽ không ổn định. Nếu mỗi instance API giữ một bản sao dữ liệu, lượng tải và RAM sẽ tăng theo số instance.
- API được build với `CGO_ENABLED=0` (ADR-0009), nên không nhúng DuckDB.

## Quyết định

1. Pipeline tính mọi số liệu mà các màn hình cố định cần, rồi ghi vào bảng `mart_*` trong PostgreSQL bằng SQL. Mỗi lượt ghi trong một transaction và có khoá `(tenant_id, run_id, …)`.
2. API chỉ đọc mart của lượt hiện hành và không lưu dữ liệu phân tích trên đĩa cục bộ, nhờ vậy scale ngang được.
3. Cost Explorer trong MVP truy vấn **mart ở độ chi tiết ngày** trong PostgreSQL, với tập chiều cố định (account, dịch vụ, Region, usage type, tag đã chuẩn hoá). Bảng được phân vùng theo tháng và có index theo các chiều lọc chính.
4. Truy vấn tự do trên dữ liệu chi tiết (dòng CUR, Flow Logs) chỉ thêm khi có nhu cầu đo được. Lựa chọn khi đó:
   - Amazon Athena gọi từ Go qua AWS SDK, không cần CGO.
   - Một entrypoint truy vấn riêng dùng DuckDB, có CGO và chỉ đọc lake.
   Quyết định được ghi trong một ADR mới.
5. Một **semantic layer** viết bằng Go định nghĩa chỉ số (tên, công thức SQL, chiều, đơn vị). Pipeline dựng mart, API, báo cáo và tool của trợ lý AI đều dùng chung lớp này.
6. Response GET có ETag để client dùng lại kết quả khi số chưa đổi.

## Hệ quả

- Màn hình mới cần khai báo chỉ số trong semantic layer và mart tương ứng trước khi có API.
- Pipeline lâu hơn một chút vì phải dựng mart. Đổi lại, độ trễ đọc ổn định và API không cần CGO.
- Contract test khoá hình dạng response theo OpenAPI. Golden test khoá giá trị trên bộ dữ liệu mẫu.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Mỗi instance API tải lake về và truy vấn cục bộ | RAM và đĩa tăng theo tenant × instance; khó scale; cần CGO trong API |
| Mọi truy vấn qua Athena | Độ trễ tính bằng giây; chi phí theo lượng dữ liệu quét |
| Kho OLAP riêng (Redshift, ClickHouse) | Thêm thành phần lớn và chi phí cố định cho mỗi cell |
