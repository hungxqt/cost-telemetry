# Báo cáo Giai đoạn 7 (phần không cần AWS)

Ngày: 2026-12-26. Giai đoạn 7 cần một cell `stg` trên AWS cho các việc: diễn tập DR, pentest, review chi phí và diễn tập cài Customer-Hosted. Báo cáo này ghi phần đã làm được khi chưa có môi trường: load test và sửa lỗi hiệu năng, công cụ kiểm toàn vẹn cho diễn tập khôi phục, checklist NFR, phạm vi pentest và mô hình chi phí.

## 1. Tóm tắt

| Việc | Kết quả |
|---|---|
| Load test | Có công cụ `tools/loadtest`. Lần đo đầu (100 account × 13 tháng) **không đạt** NFR-PERF: p95 khoảng 9 giây ở 5 request/giây. Sau khi sửa: p95 5 ms ở 20 request/giây, 16 ms ở 100 request/giây; lần đọc lạnh p95 371 ms |
| Ingest | Một lượt đầy đủ cho 100 account × 13 tháng (1,9 triệu dòng CUR, 1,59 triệu dòng mart): 98 giây ở local; mục tiêu ≤ 30 phút |
| Diễn tập khôi phục local | `pg_dump` 5 giây, `pg_restore` 14 giây (DB 519 MB), `migrate verify-integrity` 3 giây; mọi kiểm tra đạt |
| Kiểm toàn vẹn | Lệnh mới `migrate verify-integrity`: RLS, chuỗi audit, mã băm mọi version chargeback, SHA-256 mọi file báo cáo, thời điểm audit cuối (RPO) |
| Tài liệu | Checklist NFR (`docs/production-readiness.md`), phạm vi pentest (`docs/pentest-scope.md`), mô hình chi phí (`docs/cost-model.md`), runbook load test |

Mọi số đo là ở local (Docker Desktop, PostgreSQL trong container, một task API). Số này không thay cho số đo trên RDS `db.t4g.medium`, vốn có 2 vCPU.

## 2. Load test

### 2.1 Phát hiện

Dữ liệu: tenant `load`, 100 account, 13 tháng, khoảng 120.000 dòng mart mỗi tháng. Tỷ trọng request theo màn Tổng quan và Cost Explorer (`tools/loadtest`, hàm `scenario`).

Lần đo đầu, ở 5 request/giây:
- p95 là 9.032 ms;
- ngay cả truy vấn nhỏ (anomaly, finding, báo cáo) cũng mất hàng giây, vì DB bận;
- một lần mở màn Tổng quan khi không tải mất khoảng 600 ms. Màn này chạy khoảng 8 truy vấn nối tiếp, mỗi truy vấn quét cả tháng.

### 2.2 Sửa

1. Các truy vấn của màn Tổng quan chạy song song.
2. Kết quả truy vấn mart được cache trong bộ nhớ của task API, theo khoá gồm tenant và phiên bản dữ liệu của tenant (ADR-0002, ghi chú Giai đoạn 7). Cache được dùng cho truy vấn ngữ nghĩa (Cost Explorer, và tool của trợ lý trong `cmd/agent`), giá trị chiều, tên account và cả màn Tổng quan. Mỗi lần pipeline nạp một kỳ, phiên bản đổi, nên không bao giờ trả số cũ quá 2 giây sau khi nạp.
3. Khi nhiều request cùng hỏi một khoá chưa có, chỉ một request tính, các request khác chờ kết quả đó.

### 2.3 Kết quả sau khi sửa

| Tốc độ | Thời gian | Request | Lỗi | p50 | p95 | p99 | Max |
|---|---|---|---|---|---|---|---|
| 2 rps, ngay sau khi khởi động API (lạnh) | 15 s | 30 | 0 | 2 ms | 371 ms | 986 ms | 986 ms |
| 20 rps | 60 s | 1.200 | 0 | 1 ms | 5 ms | 159 ms | 221 ms |
| 50 rps | 60 s | 2.979 | 0 | 1 ms | 35 ms | 228 ms | 455 ms |
| 100 rps | 30 s | 2.990 | 0 | 1 ms | 16 ms | 266 ms | 353 ms |

Màn chargeback của một kỳ không được cache, vì nó còn đọc adjustment, hoá đơn và ánh xạ: p95 179 ms ở 20 rps và 300 ms ở 50 rps.

### 2.4 Giới hạn

- Lần đọc lạnh đầu tiên của truy vấn 13 tháng theo account mất khoảng 1 giây. Nếu cần nhanh hơn, thêm bảng tổng hợp theo tháng (rollup) cho truy vấn `granularity = month`.
- Mỗi task API có cache riêng. Với 2 task, mỗi khoá được tính tối đa hai lần.
- Tốc độ mục tiêu của NFR-PERF chưa được chốt (đề xuất 20 rps mỗi cell, `docs/production-readiness.md`).

## 3. Diễn tập khôi phục (local)

1. `pg_dump -Fc` của DB local (519 MB, gồm tenant `load` và `demo`): 5 giây.
2. `pg_restore` sang một DB mới (`ct_restore`): 14 giây.
3. `migrate status` trên bản khôi phục: không có migration chờ.
4. `migrate verify-integrity` trên bản khôi phục, 3 giây. Tenant `demo`:
   - chuỗi audit 36 sự kiện hợp lệ;
   - 1 version chargeback khớp mã băm;
   - 3 file báo cáo khớp SHA-256.
5. Xoá bản khôi phục.

Đây là diễn tập quy trình và công cụ. RPO/RTO thật phải đo bằng PITR của RDS (`docs/runbooks/restore.md`).

## 4. Đã làm

| Hạng mục | Vị trí |
|---|---|
| Công cụ load test (tốc độ cố định, p50/p95/p99 theo endpoint, báo cáo JSON, thoát với mã 2 khi không đạt; cần `-yes` cho host khác localhost) | `tools/loadtest` |
| Cache kết quả mart theo phiên bản dữ liệu; màn Tổng quan song song | `internal/cost/cache.go`, `internal/cost/query.go` |
| `migrate verify-integrity` | `cmd/migrate`, `internal/chargeback`, `internal/report` |
| Test: cache (tính một lần, LRU, hết hạn, không cache lỗi); cache theo tenant và phiên bản (integration); phát hiện dòng version và file báo cáo bị sửa (integration) | `internal/cost`, `internal/chargeback`, `internal/report` |
| Tài liệu | `docs/production-readiness.md`, `docs/pentest-scope.md`, `docs/cost-model.md`, `docs/runbooks/load-test.md`, `docs/runbooks/restore.md`, ADR-0002 |

## 5. Còn lại (cần AWS hoặc khách)

| Việc | Cần |
|---|---|
| Load test trên `stg` (RDS, ALB, WAF) | Cell `stg`; mở tạm giới hạn tốc độ của WAF cho IP chạy test |
| Diễn tập PITR, đo RPO/RTO | Cell `stg` |
| Pentest và sửa lỗi | Đơn vị pentest; cell `stg` riêng (`docs/pentest-scope.md`) |
| Review chi phí theo cell | Một tháng chạy `stg`; bật cost allocation tag |
| Diễn tập cài Customer-Hosted | Account bị khoá Internet |
| Chốt các NFR có dấu (*) và tải mục tiêu | Khách |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit này.

| Kiểm tra | Kết quả |
|---|---|
| `gofmt`, `go vet` (thường và tag `integration`) | Không lỗi |
| Unit test Go | 25 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | 30 package đạt. Một lần chạy lại riêng `internal/db` bị timeout khi khởi động container lúc Docker đang tải nặng; chạy lại thì đạt (4,5 giây) |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO, gồm `tools/loadtest` |
| Trivy `fs` (HIGH, CRITICAL), denylist, `sqlc diff` | Đạt |
| Load test, diễn tập khôi phục | Như mục 2 và 3 |
