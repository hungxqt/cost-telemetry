# Onboarding một nguồn chi phí của khách

Tài liệu cho khách và người vận hành cell. Mỗi nguồn là một Data Export CUR 2.0 trong account của khách (thường là payer account).

## 1. Khách tạo Data Export

Trong Billing and Cost Management → Data Exports, tạo export với các thiết lập:

| Thiết lập | Giá trị |
|---|---|
| Loại | Standard data export, bảng **CUR 2.0** |
| Cột | Mọi cột (mặc định). Hệ thống từ chối export thiếu cột tiền hoặc cột phân bổ cam kết; danh sách ở `transform.RequiredColumns` |
| Include resource IDs | Bật |
| Time granularity | Hourly hoặc Daily |
| Định dạng | **Parquet** (CSV không được hỗ trợ) |
| Cập nhật | Overwrite (hoặc Create new; cả hai đều đọc được) |
| Bucket | Bucket của khách; ghi lại bucket và prefix |

Data Exports cần khoảng 24 giờ cho lần giao đầu tiên. Lần giao chứa đủ 13 tháng chỉ khi khách yêu cầu backfill với AWS Support.

## 2. Người vận hành đăng ký nguồn

```bash
ingest source add -tenant <tenant-id> -id <source-id> -name "<tên hiển thị>" \
  -export s3://<bucket>/<prefix>/<export-name> -region <region-của-bucket> \
  -role-arn arn:aws:iam::<account-khách>:role/ct-cost-read \
  -tag-keys user_project,user_team
```

Lệnh in ra **ExternalId** của nguồn. Gửi ExternalId và `ingest_task_role_arn` (output của stack cell) cho khách qua kênh an toàn.

## 3. Khách tạo role chỉ đọc

Chọn một trong hai:

- CloudFormation: `cost-read-role.cfn.yaml`, với `CellIngestRoleArn`, `ExternalId`, `ExportBucket`, `ExportPrefix`.
- Terraform: module `infra/modules/customer-read-role`.

Role chỉ có:
- `s3:ListBucket` và `s3:GetObject` trong prefix của export;
- `kms:Decrypt` qua S3 nếu bucket dùng KMS key riêng;
- `ce:GetCostAndUsage` để đối soát và `ce:GetAnomalies` để đọc AWS Cost Anomaly Detection (tắt được bằng `AllowCostExplorer`);
- `cost-optimization-hub:ListRecommendations` và `GetRecommendation` để đọc đề xuất tối ưu, gồm cả Compute Optimizer (tắt được bằng `AllowCostOptimizationHub`). Cost Optimization Hub phải được bật ở cấp organization, và role nên nằm ở management account hoặc account delegated administrator của hub, để thấy đề xuất của mọi account.

Trust policy chỉ cho phép đúng role ingest của cell, kèm `sts:ExternalId`. Tên role phải bắt đầu bằng `ct-cost-read`, vì role ingest của cell chỉ được assume các role có prefix này.

## 4. Kiểm tra

Chạy một lượt pipeline (nút **Lấy dữ liệu mới** hoặc `ingest run -tenant <tenant-id>`). Trang Tổng quan hiển thị độ mới dữ liệu và kết quả đối soát với Cost Explorer theo từng tháng (ngưỡng 0,5%).

## 5. Bằng chứng sử dụng cho đề xuất tối ưu (tuỳ chọn)

Để mỗi đề xuất (dừng, đổi cỡ, xoá) có bằng chứng từ CloudWatch, khách triển khai `telemetry-read-role.cfn.yaml` vào **mọi workload account** bằng một StackSet service-managed, với cùng `CellIngestRoleArn` và `ExternalId` của nguồn. Role chỉ có `cloudwatch:GetMetricData`; tên mặc định `ct-cost-read-telemetry`.

Người vận hành khai báo tên role cho nguồn:

```bash
ingest source telemetry -tenant <tenant-id> -id <source-id> -role-name ct-cost-read-telemetry
```

Với Optimization Playbooks (ADR-0017), đặt thêm `AllowResourceInspection=true`: role có thêm các quyền `Describe*` trên EBS, EC2, Auto Scaling, load balancer và RDS để dựng plan và xác minh thay đổi. Role vẫn chỉ đọc.

Mỗi lượt pipeline đọc tối đa 200 tài nguyên có tiết kiệm lớn nhất, mỗi tài nguyên một lần mỗi ngày, 2 metric theo ngày trong 14 ngày (khoảng vài nghìn metric mỗi tháng; xem giá `GetMetricData`). Thiếu role ở một account thì các đề xuất của account đó ở trạng thái `unverified` và lượt chạy có cảnh báo.

## 6. Nguồn Azure và Google Cloud

- Azure: [azure/README.md](azure/README.md) (Bicep: managed identity, federated credential, Storage Blob Data Reader trên container).
- Google Cloud: [gcp/README.md](gcp/README.md) (Terraform: workload identity pool, service account chỉ đọc, BigQuery Data Viewer và Job User).

Trong cell có `federation.isolation = "tenant_role"`, task ingest của mỗi tenant chạy bằng role riêng (output `tenant_ingest_role_arns` của cell). Khi đó `CellIngestRoleArn` của role đọc AWS phải là role của tenant, không phải role ingest chung.

## 7. Managed remediation (tuỳ chọn, opt-in)

Mọi template ở các mục trên chỉ cấp quyền đọc. Thư mục [remediation/](remediation/README.md) là phần duy nhất cho phép cell kích hoạt thay đổi, và chỉ cần khi khách chọn chế độ Managed của Optimization Playbooks: trigger role, role thực thi, automation và kill switch đều do khách sở hữu trong account của mình. Đọc [remediation/README.md](remediation/README.md) và `docs/optimization-playbooks/operating-model.md` trước khi triển khai.
