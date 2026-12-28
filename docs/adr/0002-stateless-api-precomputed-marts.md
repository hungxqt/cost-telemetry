# ADR-0002: API không giữ trạng thái; màn hình đọc mart tính sẵn

- Trạng thái: Chấp nhận (2026-12-28)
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

## Ghi chú triển khai (Giai đoạn 1)

- **Khoá và cách thay mart:** mart `ct.mart_cost_daily` có `run_id` để truy vết, nhưng được thay theo **(source, billing period)** trong một transaction (xoá kỳ cũ, chèn kỳ mới, cập nhật watermark của nguồn). Người đọc luôn thấy hoặc kỳ cũ hoặc kỳ mới, không có trạng thái lẫn. Cách này cho phép lượt chạy chỉ xử lý các kỳ thay đổi, thay vì dựng lại 13 tháng mỗi lần.
- **Chưa phân vùng:** bảng chưa phân vùng theo tháng; có index `(tenant_id, usage_date)` và `(tenant_id, source_id, billing_period)`. Phân vùng được thêm khi đo trên dữ liệu thật thấy cần (rủi ro "mart chậm" ở roadmap).
- **Chiều tag:** chỉ các tag key cấu hình ở tenant setting `cost.allocation_tag_keys` được đưa vào cột `allocation_tags jsonb`.
- **Semantic layer v1:** `internal/semantic` định nghĩa 3 metric (`billed_cost`, `effective_cost`, `list_cost`) và 9 chiều cột, cộng chiều `tag:<key>`. Mọi tên đều tra trong bảng cố định; giá trị lọc và tag key đi dưới dạng tham số SQL.
- **ETag:** GET overview, catalog và dimension values có ETag mạnh và trả `304` khi khớp `If-None-Match`.
- **COPY và RLS:** PostgreSQL không cho `COPY FROM` vào bảng có RLS, nên loader chép vào bảng tạm rồi `INSERT ... SELECT` qua policy.

## Ghi chú triển khai (Giai đoạn 7)

- Load test với 100 account × 13 tháng (1,59 triệu dòng mart) cho thấy mỗi lần mở màn Tổng quan chạy khoảng 8 truy vấn, mỗi truy vấn quét khoảng 120.000 dòng của tháng. Trước khi sửa, DB bão hoà ngay ở 5 request/giây: p95 khoảng 9 giây, và một lần mở màn Tổng quan khi không tải mất khoảng 0,6 giây.
- Sửa:
  - các truy vấn của màn Tổng quan chạy song song;
  - kết quả truy vấn mart (truy vấn ngữ nghĩa, giá trị chiều, tên account, cả màn Tổng quan) được giữ trong bộ nhớ của từng task API (`internal/cost/cache.go`, tối đa 1.024 mục, 15 phút).
- Khoá cache gồm tenant và **phiên bản dữ liệu** của tenant. Phiên bản lấy từ `ct.source_partitions` (đổi trong cùng transaction với mỗi lần nạp mart), `ct.ingest_runs` và `ct.cost_reconciliation`. Phiên bản được đọc lại tối đa 2 giây một lần, nên số mới hiện ra trong vòng 2 giây sau khi pipeline nạp xong.
- API vẫn không giữ trạng thái: mất cache (khởi động lại, task khác) chỉ làm request đầu tiên chậm hơn. Mỗi khoá chỉ được tính một lần khi nhiều request đến cùng lúc.
- Kết quả sau khi sửa: p95 5 ms ở 20 request/giây và 16 ms ở 100 request/giây (local); lần đọc lạnh p95 371 ms. Chi tiết ở `docs/phase-7-report.md`.
