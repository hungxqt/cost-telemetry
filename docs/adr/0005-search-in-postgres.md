# ADR-0005: Hybrid search bằng PostgreSQL full-text + pgvector

- Trạng thái: Đề xuất (công nghệ đã chốt qua D1; ngưỡng chất lượng chờ spike)
- Ngày: 2026-12-24

## Bối cảnh

- Trợ lý AI cần tìm văn bản: sự kiện, anomaly, finding đã quyết định, ghi nhớ của tenant, mô tả chỉ số, danh mục tài nguyên.
- Dữ liệu này có nguồn gốc trong PostgreSQL. Khối lượng mỗi tenant cỡ vài nghìn tới vài trăm nghìn đoạn văn bản.
- Nội dung chủ yếu là tiếng Việt và tiếng Anh.

## Quyết định

1. Chỉ mục nằm trong PostgreSQL:
   - cột `tsvector` (config `simple` + `unaccent`) cho tìm từ khoá;
   - `pg_trgm` cho tìm gần đúng;
   - `pgvector` cho tìm theo nghĩa.
2. **Embedding** do Go tạo bằng Bedrock Runtime (`InvokeModel` với model embedding được phép theo chính sách AI, ADR-0006), theo job trên hàng đợi (ADR-0003). Khi AI tắt, chỉ còn tìm từ khoá.
3. **Hybrid:** chạy song song truy vấn từ khoá và truy vấn vector, rồi trộn bằng reciprocal rank fusion trong Go.
4. Bảng chỉ mục có `tenant_id` và RLS như mọi bảng tenant. Tool tìm kiếm của trợ lý chạy trong transaction của tenant.
5. **Điều kiện chấp nhận (spike 1 tuần, Giai đoạn 5):**
   - Trên bộ ít nhất 100 câu hỏi thật có đáp án, recall@10 ≥ 0,85.
   - p95 ≤ 200 ms ở 500.000 đoạn văn bản.
   Không đạt thì dùng Amazon OpenSearch Service trong VPC, có analyzer ICU, mỗi tenant một index. Quyết định khi đó được ghi thành ADR mới.

## Hệ quả

- Bớt một dịch vụ phải vận hành trong mỗi cell. Cách ly tenant dùng chung cơ chế RLS.
- Tải tìm kiếm dùng chung DB với workflow. Cần theo dõi, và có thể tách sang read replica.
- Với tiếng Việt, config `simple` tách từ theo khoảng trắng, nên độ chính xác cụm từ thấp hơn analyzer chuyên dụng. Embedding bù phần ngữ nghĩa. Spike sẽ đo phần này.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| OpenSearch Service | Thêm cluster và chi phí cố định cho mỗi cell; cách ly tenant ở tầng ứng dụng. Giữ làm dự phòng |
| OpenSearch Serverless | Chi phí tối thiểu cao với khối lượng nhỏ |
| Bedrock Knowledge Bases | Ít kiểm soát lọc theo tenant và cách xếp hạng nguồn trích dẫn |
