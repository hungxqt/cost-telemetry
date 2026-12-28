# Runbook: nguồn Azure và Google Cloud

Dành cho người vận hành cell. Thiết kế: [ADR-0014](../adr/0014-multi-cloud-data-providers.md), [docs/multicloud.md](../multicloud.md). Hướng dẫn cho khách: [Azure](../../deploy/customer/azure/README.md), [Google Cloud](../../deploy/customer/gcp/README.md).

> Luồng này chưa được chạy trên Azure hoặc Google Cloud thật. Lần đầu bật ở một cell, làm theo mục 1 trong sandbox và ghi lại kết quả vào ADR-0014.

## 1. Bật federation cho một cell

1. Bật IAM outbound identity federation cho tài khoản AWS của cell (một lần cho mỗi tài khoản) và ghi lại issuer URL của tài khoản.
2. Trong tfvars của stack cell:

   ```hcl
   federation = {
     enabled   = true
     issuer    = "<issuer URL>"
     isolation = "tenant_role"           # bắt buộc cho cell pooled ngoài dev
     tenants   = ["acme", "globex"]      # mọi tenant của cell, kể cả tenant chỉ có AWS
   }
   ```

   Cell dedicated hoặc customer-hosted có thể dùng `isolation = "shared"`.
3. `terraform plan` rồi `apply` qua pipeline deploy. Kiểm tra output `tenant_ingest_role_arns` và `federation_subject_template`.
4. Với `tenant_role`, role đọc AWS của khách (`deploy/customer`) phải tin cậy role của tenant thay vì role ingest chung: cập nhật `CellIngestRoleArn` của khách bằng ARN trong `tenant_ingest_role_arns` trước khi áp dụng, nếu không các nguồn AWS sẽ báo `permission_denied`.
5. Thêm tenant mới vào cell pooled: thêm vào `federation.tenants` và apply **trước** khi tạo lịch chạy cho tenant (Terraform từ chối tenant có lịch mà không có role).

## 2. Thêm nguồn

```bash
ingest policy set -tenant <tenant> -providers aws,azure,gcp -reason "<ai duyệt, vì sao>"
ingest source add -tenant <tenant> -id <source-id> -kind azure_focus -config azure.json
ingest source add -tenant <tenant> -id <source-id> -kind gcp_focus  -config gcp.json
```

Lệnh `source add` in issuer, subject và audience cho khách. Gửi qua kênh thường dùng; các giá trị này không bí mật nhưng phải chính xác.

## 3. Kiểm tra và xử lý lỗi

```bash
ingest check-source -tenant <tenant> -id <source-id>   # hoặc nút "Kiểm tra kết nối"
ingest source health -tenant <tenant>
```

| Trạng thái, mã | Nguyên nhân thường gặp | Xử lý |
|---|---|---|
| `policy_blocked`, `transfer_not_allowed` | Chính sách chưa cho phép provider | Tenant admin cho phép (có lý do); không vượt qua bằng cách khác |
| `policy_blocked`, `source_location_unknown` | Tenant giới hạn vị trí, nguồn Azure không khai báo `storage_region` | Tạo lại nguồn với `storage_region` |
| `policy_blocked`, `processing_region_not_allowed` | Region của cell không có trong `processing_regions` | Chuyển tenant sang cell đúng region; không sửa chính sách thay tenant |
| `policy_blocked`, `query_cost_limit` | Dry run BigQuery vượt `max_bytes_billed` | Kiểm tra bảng có bị đổi; tăng giới hạn của nguồn chỉ khi khách đồng ý trả |
| `permission_denied` (Azure, `AADSTS70021`) | Federated credential chưa lan truyền hoặc không khớp issuer, subject, audience | Đợi vài phút; so ba giá trị với output `source add` |
| `permission_denied` (Google) | Provider sai issuer, audience hoặc điều kiện subject; thiếu `workloadIdentityUser` | So với output `source add`; xem mẫu Terraform của khách |
| `not_configured`, `federation_off` | `CT_FEDERATION_ENABLED` tắt | Bật ở mục 1 |
| `schema_unsupported` | Phiên bản export mới chưa có normalizer | Dữ liệu cũ vẫn giữ; thêm normalizer rồi nạp lại |
| `overlap_conflict` | Hai nguồn cùng một ô billing | Chọn nguồn có thẩm quyền: `ingest source authority ...` |
| `stale` | Không có lần thành công trong thời gian mong đợi | Kiểm tra lịch chạy và export phía khách |

Lỗi của một nguồn không làm dừng nguồn khác; lượt chạy kết thúc `partial`. Lượt chạy chỉ `failed` khi mọi nguồn lỗi vì lý do có thể thử lại.

## 4. Nạp lại và sửa dữ liệu

```bash
ingest source reload -tenant <tenant> -id <source-id> -period 2027-03 -reason "<vì sao>"
```

Nạp lại tạo snapshot mới; snapshot đã công bố chỉ bị thay trong một transaction khi snapshot mới qua mọi kiểm tra chất lượng.

## 5. Chính sách dữ liệu và retention

- Xem: `ingest policy get -tenant <tenant>` (gồm lượt retention gần nhất).
- Retention chạy trong bước `analyze` của mỗi lượt. Lỗi retention là cảnh báo của lượt chạy (`retention: ...`), không làm lượt chạy thất bại; lượt sau thử lại.
- Rút ngắn `aggregate_retention_months` xoá dữ liệu cũ ở lượt chạy kế tiếp và không hoàn tác được. Xác nhận với tenant và ghi lý do.
- Tắt `ai_processing`: câu hỏi mới bị từ chối ngay (`ai_processing_not_allowed`); câu trả lời đang chờ cũng bị từ chối mà không gọi mô hình.

## 6. Ngắt kết nối một khách

1. Tắt nguồn (`PATCH /api/v1/sources/{id}` với `enabled=false`, hoặc trên trang Nguồn dữ liệu).
2. Khách xoá federated credential hoặc pool provider phía họ.
3. Nếu tenant rời đi: bỏ provider khỏi `allowed_providers`, chờ retention hoặc làm theo quy trình offboarding của tenant.

## 7. Giám sát

| Tín hiệu | Ở đâu |
|---|---|
| Sức khoẻ từng nguồn, dữ liệu đến ngày, đối soát | Trang Nguồn dữ liệu, `GET /api/v1/providers` |
| Sự kiện `ingest.source_unhealthy` | Kênh thông báo của tenant |
| `bytes_processed`, `bytes_billed` của BigQuery | Log `bigquery delivery read` của task ingest |
| Kết quả retention | `GET /api/v1/governance/policy`, bảng `retention_runs` |
