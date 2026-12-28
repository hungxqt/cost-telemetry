# Runbook: load test

Mục tiêu: đo NFR-PERF ("p95 API đọc ≤ 500 ms") và thời gian một lượt ingest đầy đủ ("≤ 30 phút cho tenant ≤ 100 account"), và ghi kết quả. Công cụ: `tools/loadtest` (Go, không nằm trong image nào).

## 1. Dữ liệu

Dùng dữ liệu mẫu cỡ mục tiêu NFR: 100 account, 13 tháng.

```sh
docker compose run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id load -name Load
docker compose run --rm ingest-worker /usr/local/bin/ingest sample -out /data/exports/load-cur -accounts 100 -months 13
docker compose run --rm ingest-worker /usr/local/bin/ingest source add -tenant load -id payer \
  -export file:///data/exports/load-cur -tag-keys user_project,user_environment
docker compose run --rm ingest-worker /usr/local/bin/ingest run -tenant load   # ghi duration_ms của từng bước
```

Ở `stg`, dùng tenant thử có export mẫu với cùng tham số, hoặc export thật của khách nếu khách đồng ý.

## 2. Chạy

Với Docker Compose, API ở chế độ `local` của tenant `load`:

```sh
CT_LOCAL_TENANT=load docker compose up -d api
go run ./tools/loadtest -month <YYYY-MM> -rate 20 -duration 60s -out load-20rps.json
```

Ở một cell thật:
1. Đăng nhập bằng một tài khoản thử chỉ có quyền đọc (ví dụ `viewer`, hoặc break-glass có thời hạn).
2. Lấy giá trị cookie `ct_session` và đặt vào biến môi trường `CT_LOADTEST_SESSION`.
3. Chạy `go run ./tools/loadtest -base https://<cell-host-name> -yes -month <YYYY-MM> -rate <rps> -duration 10m`.

Công cụ gửi request với tốc độ cố định (open model) theo tỷ trọng của màn Tổng quan và Cost Explorer. Lệnh thoát với mã 2 khi một trong các điều kiện sau xảy ra:
- p95 vượt `-p95` (mặc định 500 ms);
- lỗi vượt `-max-error-permille` (mặc định 1%);
- có request bị bỏ vì mọi worker đều bận (`dropped`).

Lưu ý:
- WAF của cell giới hạn tốc độ theo IP. Khi chạy từ một máy, hãy xin mở tạm thời, hoặc chạy từ nhiều nguồn.
- Không chạy ở `prod` khi chưa báo trước.

## 3. Đọc kết quả

- Mỗi endpoint có p50, p95, p99 và max. `all` là toàn bộ request.
- Lần đọc đầu tiên sau mỗi lượt ingest là "lạnh": API tính lại từ mart. Các lần sau dùng cache theo phiên bản dữ liệu của tenant (`internal/cost/cache.go`). Hãy đo cả hai: chạy 15 giây ở 2 rps ngay sau khi khởi động lại API, rồi chạy dài ở tốc độ mục tiêu.
- Tốc độ mục tiêu (số người dùng đồng thời) chưa được chốt trong NFR-PERF; xem `docs/production-readiness.md`.

## 4. Ghi kết quả

| Ngày | Môi trường | Dữ liệu | Tốc độ | p95 (ms) | Lỗi | Ghi chú |
|---|---|---|---|---|---|---|
| 2026-12-26 | Docker Compose: 1 task API, PostgreSQL 18 trong container | 100 account, 13 tháng, 1,59 triệu dòng mart | 2 rps, API vừa khởi động (lạnh) | 371 | 0 | Chậm nhất: truy vấn theo account và tháng, 986 ms |
| 2026-12-26 | như trên | như trên | 20 rps, 60 s | 5 | 0 | Màn chargeback (không cache) p95 179 ms |
| 2026-12-26 | như trên | như trên | 50 rps, 60 s | 35 | 0 | |
| 2026-12-26 | như trên | như trên | 100 rps, 30 s | 16 | 0 | Không request nào bị bỏ |
