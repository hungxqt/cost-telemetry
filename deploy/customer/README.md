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
- `ce:GetCostAndUsage` để đối soát (tắt được, khi đó trang Tổng quan không có kết quả đối soát).

Trust policy chỉ cho phép đúng role ingest của cell, kèm `sts:ExternalId`. Tên role phải bắt đầu bằng `ct-cost-read`, vì role ingest của cell chỉ được assume các role có prefix này.

## 4. Kiểm tra

Chạy một lượt pipeline (nút **Lấy dữ liệu mới** hoặc `ingest run -tenant <tenant-id>`). Trang Tổng quan hiển thị độ mới dữ liệu và kết quả đối soát với Cost Explorer theo từng tháng (ngưỡng 0,5%).
