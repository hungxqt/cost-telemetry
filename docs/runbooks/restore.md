# Runbook: diễn tập khôi phục (mỗi quý)

Mục tiêu: chứng minh RPO ≤ 15 phút và RTO ≤ 4 giờ (NFR-REC, đề xuất) bằng số đo thật, và ghi kết quả.

Công cụ kiểm sau khôi phục đã được thử với một lần khôi phục bằng `pg_dump`/`pg_restore` (xem `docs/phase-7-report.md`).

## 1. Phạm vi

| Thành phần | Cách khôi phục | Nguồn |
|---|---|---|
| PostgreSQL (mart, người dùng, audit, job) | RDS point-in-time restore sang instance mới | Backup tự động, giữ `db_backup_retention_days` (14) ngày |
| Lake (bronze, gold) | S3 versioning; dựng lại gold bằng một lượt pipeline | Bucket lake |
| Audit | Bản xuất JSON Lines trong bucket Object Lock | Bucket audit |
| Cấu hình | Terraform state + repo | Stack `state-backend` |

## 2. Diễn tập DB (ở `stg`)

1. Ghi lại thời điểm bắt đầu `T0` và chọn thời điểm khôi phục `T_restore` = hiện tại − 10 phút.
2. Khôi phục:
   ```bash
   aws rds restore-db-instance-to-point-in-time \
     --source-db-instance-identifier ct-<cell>-stg \
     --target-db-instance-identifier ct-<cell>-stg-restore \
     --restore-time <T_restore> \
     --db-subnet-group-name ct-<cell>-stg --vpc-security-group-ids <sg của db> \
     --db-parameter-group-name <tham số của cell> --enable-iam-database-authentication \
     --no-publicly-accessible
   aws rds wait db-instance-available --db-instance-identifier ct-<cell>-stg-restore
   ```
3. Kiểm tra trên bản khôi phục (task `migrate` trỏ vào endpoint mới, ghi đè `CT_MIGRATION_DATABASE_URL`):
   - `migrate status`: không có migration chờ;
   - `migrate verify-integrity`: in kết quả JSON cho từng tenant và thoát với mã khác 0 nếu có lỗi. Lệnh kiểm:
     - RLS;
     - chuỗi audit;
     - mã băm nội dung của mọi version chargeback;
     - SHA-256 của mọi file báo cáo;
     - thời điểm của sự kiện audit cuối cùng (`latest_audit_event`, dùng cho RPO);
   - so `audit.last_hash` với bản xuất mới nhất trong bucket audit.
4. Đo:
   - **RPO** = `T_restore` − thời điểm của giao dịch cuối cùng có trong bản khôi phục (`latest_audit_event` của `migrate verify-integrity`).
   - **RTO** = thời điểm bản khôi phục sẵn sàng phục vụ (bước 3 xong) − `T0`.
5. Diễn tập chuyển ứng dụng (tuỳ chọn ở `stg`): đổi endpoint DB trong Terraform (đổi tên instance) hoặc tạm thời trỏ task definition vào endpoint mới, chạy smoke test, rồi trả lại.
6. Xoá bản khôi phục:
   ```bash
   aws rds delete-db-instance --db-instance-identifier ct-<cell>-stg-restore --skip-final-snapshot
   ```

## 3. Lake

- Một file gold bị ghi nhầm: lấy phiên bản trước bằng S3 versioning, hoặc trỏ `gold/CURRENT` về run trước (manifest của run trước vẫn còn).
- Mất lake hoàn toàn: xoá watermark (`ct.source_partitions`) của tenant rồi chạy một lượt pipeline; bronze và gold được dựng lại từ export của khách (tối đa 13 tháng mà khách còn giữ).

## 4. Ghi kết quả

Thêm một dòng vào bảng dưới sau mỗi lần diễn tập.

| Ngày | Môi trường | RPO đo được | RTO đo được | Ghi chú |
|---|---|---|---|---|
| 2026-12-26 | Docker Compose | — | Dump 5 s, restore 14 s, kiểm 3 s | `pg_dump`/`pg_restore` của DB 519 MB, rồi `migrate verify-integrity` |
