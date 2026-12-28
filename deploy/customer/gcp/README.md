# Kết nối một nguồn chi phí Google Cloud

Tài liệu cho khách và người vận hành cell. Một nguồn Google Cloud là **export FOCUS của Cloud Billing trong BigQuery** (dataset liên kết, bất biến). Cell chỉ đọc, không có service account key: cell đổi một token ngắn hạn do AWS ký lấy quyền của một service account chỉ đọc, qua Workload Identity Federation (ADR-0014).

> Trạng thái: template và luồng này **chưa được kiểm chứng trên Google Cloud thật**. Mã đã được kiểm thử với dữ liệu tổng hợp và HTTP giả lập; template đã qua `terraform validate` và test với provider giả lập. Các giả định cần kiểm chứng ghi ở cuối trang.

## Ai trả tiền gì

| Hạng mục | Ai trả |
|---|---|
| Export FOCUS (dataset liên kết) | Không tính phí lưu trữ |
| Truy vấn BigQuery của cell | Project `job_project_id` của khách. Mỗi truy vấn chạy dry run trước và bị giới hạn bằng `maximumBytesBilled` (mặc định của nguồn); truy vấn vượt giới hạn bị từ chối, không bị tính tiền |
| Cell, lake S3, PostgreSQL | Bên vận hành cell |

Dữ liệu cũ hơn 2 năm trong export FOCUS tự bị xoá phía Google. Export FOCUS **không có** cột cam kết (CUD nằm trong `x_Credits`), nên cell không tính coverage cam kết cho Google Cloud.

## 1. Khách bật export FOCUS

Trong Billing → Billing export → BigQuery export, bật FOCUS export cho billing account. Google tạo dataset `gcp_billing_immutable_<billing account>_<location>` và bảng `gcp_billing_export_focus_<billing account>`. Ghi lại project, dataset, bảng và location. Tuỳ chọn, ghi lại bảng của export chuẩn (standard usage cost) để cell đối chiếu cùng nguồn.

## 2. Người vận hành đăng ký nguồn

Tên pool provider và email service account đoán trước được, nên đăng ký nguồn trước khi khách chạy template:

```json
{
  "billing_account_id": "<XXXXXX-XXXXXX-XXXXXX>",
  "project_id": "<project của dataset>",
  "dataset_id": "<gcp_billing_immutable_...>",
  "table_id": "<gcp_billing_export_focus_...>",
  "job_project_id": "<project chạy truy vấn>",
  "location": "<US, EU hoặc region>",
  "wif_provider": "//iam.googleapis.com/projects/<số project của pool>/locations/global/workloadIdentityPools/cost-telemetry/providers/cost-telemetry-source",
  "service_account": "ct-cost-read@<pool project>.iam.gserviceaccount.com",
  "standard_export_table": "<project.dataset.table của export chuẩn, hoặc bỏ trống>"
}
```

```bash
ingest source add -tenant <tenant-id> -id <source-id> -kind gcp_focus -config gcp.json
```

Lệnh in ra `issuer`, `subject` và `audience` (`ct-src-<32 hex>`, riêng của nguồn). Quản trị viên tenant phải cho phép dữ liệu Google Cloud trong **Chính sách dữ liệu**, nếu không nguồn báo `policy_blocked`:

```bash
ingest policy set -tenant <tenant-id> -providers aws,gcp -reason "<lý do, được ghi audit>"
```

Nếu tenant giới hạn vị trí dữ liệu, `location` của dataset (viết thường, ví dụ `us`, `eu`) phải nằm trong danh sách cho phép.

## 3. Khách chạy template

`source.tfvars`:

```hcl
pool_project_id      = "<project chứa pool và service account>"
billing_project_id   = "<project của dataset>"
focus_dataset_id     = "<gcp_billing_immutable_...>"
job_project_id       = "<project chạy truy vấn>"
issuer               = "<issuer>"
subject              = "<subject>"
audience             = "<audience>"
recommender_projects = ["<project có VM cần đề xuất>"]
```

```bash
terraform init
terraform apply -var-file=source.tfvars
```

Template tạo:

- workload identity pool `cost-telemetry` và một OIDC provider chỉ chấp nhận issuer của cell, audience của nguồn và điều kiện `assertion.sub == "<subject>"`;
- service account `ct-cost-read`, mà chỉ subject đã liên kết mới được mạo danh (`roles/iam.workloadIdentityUser`);
- `roles/bigquery.dataViewer` trên dataset FOCUS (và dataset export chuẩn nếu có);
- `roles/bigquery.jobUser` trên `job_project_id`;
- tuỳ chọn `roles/recommender.viewer` và `roles/monitoring.viewer` trên `recommender_projects`.

Outputs `wif_provider` và `service_account` phải khớp với giá trị đã đăng ký ở bước 2.

### Quyền khi thiết lập và khi chạy

| Giai đoạn | Ai | Quyền |
|---|---|---|
| Thiết lập | Người của khách | Tạo workload identity pool, service account và IAM binding (ví dụ Workload Identity Pool Admin, Service Account Admin, Project IAM Admin, BigQuery Admin trên dataset) |
| Chạy | Cell | Chỉ các role đọc ở trên. Không ghi, không xoá, không đổi cấu hình |

## 4. Kiểm tra

**Kiểm tra kết nối** trên trang **Nguồn dữ liệu** (hoặc `ingest check-source`) chạy lần lượt: chính sách, token STS, mạo danh service account, dry run truy vấn. Sau đó chạy một lượt pipeline.

| Trạng thái | Nghĩa |
|---|---|
| `policy_blocked` | Chính sách dữ liệu chưa cho phép Google Cloud, hoặc location của dataset không được phép |
| `permission_denied` | Issuer, audience hoặc điều kiện subject của provider không khớp; thiếu quyền dataset hoặc job |
| `policy_blocked` với mã `query_cost_limit` | Dry run vượt `maximumBytesBilled`; truy vấn không chạy và không bị tính tiền |
| `no_data` | Export chưa có dữ liệu cho tháng |

Đối chiếu với export chuẩn là **cùng nguồn**: nó phát hiện lỗi nạp dữ liệu nhưng không bao giờ được tính là "đã đối soát". Google Cloud không có nguồn đối soát độc lập, và thiếu đối soát không phải lỗi nạp dữ liệu.

## 5. Ngắt kết nối

Người vận hành tắt nguồn; dữ liệu đã công bố vẫn giữ đến khi retention của tenant xoá. Khách xoá pool provider hoặc binding `workloadIdentityUser`: cell mất quyền ngay.

## Giả định chưa kiểm chứng trên Google Cloud thật

1. Google STS chấp nhận JWT RS256 từ IAM outbound identity federation của AWS với audience tuỳ chỉnh `ct-src-…`.
2. Claim `sub` của token là ARN của role tenant, đúng chuỗi mà điều kiện của provider so sánh.
3. Dataset liên kết của export FOCUS cho phép cấp `roles/bigquery.dataViewer` ở cấp dataset.
4. Tên cột của export FOCUS khớp với normalizer `gcp-focus-v1`; watermark dựa trên `x_ExportTime` phát hiện được dữ liệu sửa lại.
