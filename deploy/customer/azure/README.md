# Kết nối một nguồn chi phí Azure

Tài liệu cho khách và người vận hành cell. Một nguồn Azure là một **export FOCUS của Cost Management** ghi vào Blob Storage của khách. Cell chỉ đọc; không có client secret, không có key: cell đăng nhập bằng token ngắn hạn mà chỉ federated credential của nguồn chấp nhận (ADR-0014).

> Trạng thái: template và luồng này **chưa được kiểm chứng trên Azure thật**. Mã đã được kiểm thử với dữ liệu tổng hợp và HTTP giả lập. Các giả định cần kiểm chứng ghi ở cuối trang.

## Ai trả tiền gì

| Hạng mục | Ai trả |
|---|---|
| Export Cost Management | Miễn phí |
| Blob Storage chứa export, giao dịch đọc của cell | Khách (thường rất nhỏ) |
| Egress từ Azure khi cell đọc file | Khách (data transfer out của Azure) |
| Cell, lake S3, PostgreSQL | Bên vận hành cell |

## 1. Khách tạo export FOCUS

Trong Cost Management → Exports, tạo export:

| Thiết lập | Giá trị |
|---|---|
| Loại | **Cost and usage details (FOCUS)** |
| Phiên bản dataset | `1.0` hoặc `1.0r2` (`1.2-preview` cũng đọc được; phiên bản khác bị từ chối với `schema_unsupported`) |
| Scope | Billing account, billing profile, invoice section, enrollment, department, enrollment account, customer, subscription hoặc resource group. **Management group không hỗ trợ FOCUS.** |
| Tần suất | Daily (month-to-date) |
| Định dạng | Parquet, CSV hoặc CSV gzip |
| File partitioning | Bật (cell đọc `manifest.json` của mỗi lần chạy) |
| Overwrite | Bật hoặc tắt đều được; cell lấy lần chạy hoàn tất mới nhất của mỗi tháng |
| Storage | Storage account và container của khách; ghi lại account, container, đường dẫn gốc và tên export |

Mỗi billing scope chỉ nên có một nguồn. Nếu khách có cả export cấp billing profile và cấp subscription, cell phát hiện phần chồng lấn và không bao giờ cộng hai lần (xem `docs/multicloud.md`).

## 2. Khách tạo managed identity (lần triển khai thứ nhất)

```bash
az deployment group create -g <resource-group-của-storage-account> -f cost-read.bicep \
  -p storageAccountName=<account> containerName=<container>
```

Lần này template tạo managed identity `ct-cost-read` và role **Storage Blob Data Reader** chỉ trên container của export. Chưa có federated credential nên chưa ai đăng nhập được. Khách gửi các output `entraTenantId`, `clientId` và `storageRegion` cho người vận hành.

## 3. Người vận hành đăng ký nguồn

Tạo file `azure.json` (không chứa bí mật):

```json
{
  "entra_tenant_id": "<entraTenantId>",
  "client_id": "<clientId>",
  "storage_account": "<account>",
  "container": "<container>",
  "root_path": "<thư mục gốc của export>",
  "export_name": "<tên export>",
  "billing_scope": "/providers/Microsoft.Billing/billingAccounts/<id>/billingProfiles/<id>",
  "scope_type": "billing_profile",
  "storage_region": "<storageRegion>",
  "reconcile": false
}
```

```bash
ingest source add -tenant <tenant-id> -id <source-id> -kind azure_focus -config azure.json
```

Hoặc dùng trang **Nguồn dữ liệu → Thêm nguồn**. Lệnh in ra ba giá trị mà khách phải tin cậy: `issuer`, `subject`, `audience`. Audience (`ct-src-<32 hex>`) là riêng của nguồn này; issuer và subject là của cell và tenant.

Trước lượt chạy đầu tiên, quản trị viên tenant phải cho phép dữ liệu Azure trong **Chính sách dữ liệu**. Mặc định chỉ dữ liệu AWS được chép vào cell, và nguồn Azure báo `policy_blocked`:

```bash
ingest policy set -tenant <tenant-id> -providers aws,azure -reason "<lý do, được ghi audit>"
```

## 4. Khách thêm federated credential (lần triển khai thứ hai)

```bash
az deployment group create -g <resource-group-của-storage-account> -f cost-read.bicep \
  -p storageAccountName=<account> containerName=<container> \
     issuer=<issuer> subject=<subject> audience=<audience>
```

Federated credential khớp **chính xác** issuer, subject và audience của nguồn. Nó cần vài phút để có hiệu lực; trong thời gian đó cell báo `AADSTS70021` và thử lại.

Tuỳ chọn, cho mỗi subscription cần đề xuất tối ưu, metrics hoặc đối soát:

```bash
az deployment sub create -l <region> -f subscription-roles.bicep -p principalId=<principalId>
```

| Tham số | Role | Dùng cho |
|---|---|---|
| `advisor` (mặc định bật) | Reader | Azure Advisor, nhóm Cost |
| `metrics` (mặc định bật) | Monitoring Reader | CPU của VM, để kiểm chứng đề xuất rightsizing |
| `costQuery` (mặc định tắt) | Cost Management Reader | Đối soát bằng Query API khi export ở scope subscription |

Ở scope billing account, billing profile hoặc enrollment, Azure RBAC không áp dụng. Để đối soát bằng Query API ở các scope đó, khách gán cho identity một role đọc billing trong Cost Management + Billing, rồi bật `reconcile` của nguồn.

### Quyền khi thiết lập và khi chạy

| Giai đoạn | Ai | Quyền |
|---|---|---|
| Thiết lập | Người của khách | Tạo managed identity, federated credential và role assignment trong resource group (ví dụ Owner, hoặc User Access Administrator cùng Managed Identity Contributor) |
| Chạy | Cell | Chỉ các role đọc ở trên. Không ghi, không xoá, không đổi cấu hình |

## 5. Kiểm tra

Trên trang **Nguồn dữ liệu**, chọn **Kiểm tra kết nối** (hoặc `ingest check-source -tenant <tenant-id> -id <source-id>`). Mỗi bước có trạng thái riêng: chính sách, adapter, token, liệt kê manifest. Sau đó chạy một lượt pipeline.

| Trạng thái | Nghĩa |
|---|---|
| `policy_blocked` | Chính sách dữ liệu của tenant chưa cho phép Azure, hoặc vị trí hay region bị giới hạn |
| `permission_denied` | Federated credential không khớp, thiếu Storage Blob Data Reader, hoặc sai container |
| `not_configured` | Cell chưa bật federation (`CT_FEDERATION_ENABLED`) |
| `no_data` | Chưa có lần chạy export hoàn tất |
| `schema_unsupported` | Export dùng phiên bản dataset chưa có normalizer; dữ liệu đã công bố vẫn giữ |

## 6. Ngắt kết nối

Người vận hành tắt nguồn; dữ liệu đã công bố vẫn giữ đến khi retention của tenant xoá. Khách xoá federated credential hoặc managed identity: cell mất quyền ngay, không có bí mật nào cần thu hồi.

## Giả định chưa kiểm chứng trên Azure thật

1. Entra chấp nhận JWT RS256 từ IAM outbound identity federation của AWS làm client assertion, với audience tuỳ chỉnh `ct-src-…` và subject là ARN của role tenant.
2. Manifest của export FOCUS có các trường mà cell đọc (`manifestVersion` `2024-04-01`, thông tin lần chạy, danh sách blob).
3. Tên cột của các phiên bản `1.0`, `1.0r2` và `1.2-preview` khớp với normalizer.
4. Query API `2025-03-01` trả ActualCost theo tháng khớp với tổng của export trong ngưỡng 0,5%.
5. Template Bicep chưa được biên dịch bằng `az bicep build` trong môi trường phát triển này.
