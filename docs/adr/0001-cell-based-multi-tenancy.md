# ADR-0001: Single-tenant first, multi-tenant ready, triển khai theo cell

- Trạng thái: Đề xuất (phần mô hình triển khai đã được chốt qua quyết định D2)
- Ngày: 2026-12-24

## Bối cảnh

- Khách hàng mục tiêu là ngân hàng và doanh nghiệp có yêu cầu tuân thủ. Họ thường đòi cách ly vật lý, hoặc yêu cầu dữ liệu không rời AWS account của mình.
- Sản phẩm vẫn cần mở được sang mô hình SaaS dùng chung về sau. Không được fork mã nguồn theo từng khách.
- Đội nhỏ, nên chỉ nên xây trước những gì khách đầu tiên cần.

## Quyết định

### Mô hình triển khai

**Cell** là đơn vị triển khai: một bộ hạ tầng đầy đủ (mạng, DB, lake, compute, khoá KMS) sinh từ một module Terraform dùng chung. Có ba mô hình:

| Mô hình | Ưu tiên | Mô tả |
|---|---|---|
| **Dedicated Cell** | **Giai đoạn đầu, production** | Một khách một cell, trong AWS account riêng do nhà cung cấp quản lý |
| **Customer-Hosted Cell** | **Giai đoạn đầu** | Một khách một cell, trong AWS account của chính khách |
| Pooled Cell (SaaS) | Sau | Nhiều tenant dùng chung một cell |

### Nguyên tắc bắt buộc

- Một codebase và một bộ Terraform module cho mọi mô hình. Không fork theo khách.
- Không hardcode tenant, AWS account, Region hay environment. Mọi giá trị này là input.
- Tách dữ liệu, IAM, storage, khoá mã hoá và mạng theo cell. Mỗi cell có KMS CMK riêng.
- Customer-Hosted Cell không phụ thuộc bắt buộc vào hạ tầng của nhà cung cấp. Image được sao chép vào ECR của cell, telemetry ở lại account khách, và không cần gọi về hệ thống của nhà cung cấp.
- Cell chạy được trong môi trường hạn chế Internet: dùng VPC endpoint cho dịch vụ AWS, không cần NAT Gateway, không gọi dịch vụ bên ngoài AWS ở runtime.
- Tính năng bật/tắt được ở hai cấp: theo deployment (biến môi trường `CT_*`, Terraform) và theo tenant (bảng `ct.tenant_settings`).

### Tenant context có từ đầu

Dù mỗi Dedicated Cell chỉ có một tenant, mã nguồn vẫn mang tenant context ngay từ đầu. Nhờ vậy chuyển sang Pooled Cell không phải sửa lại tầng dữ liệu.

- Mọi bảng dữ liệu của tenant có cột `tenant_id` và PostgreSQL RLS `ENABLE` + `FORCE`, policy theo `ct.current_tenant_id()`.
- Ứng dụng kết nối bằng role `ct_app_rw`, role này chỉ có quyền DML. Migration dùng role owner trong job riêng.
- Tenant được đặt cho từng transaction (`set_config('ct.tenant_id', …, true)`), nên không rò sang lượt dùng sau của connection trong pool.
- `migrate up` kiểm sau mỗi lần chạy rằng mọi bảng có `tenant_id` đều bật và ép RLS và có policy. Ngoại lệ duy nhất là các bảng control plane được liệt kê tường minh.
- S3 tách theo prefix `tenants/<tenant_id>/`. Ở Pooled Cell, quyền vào prefix được giới hạn bằng IAM ABAC (session tag `tenant_id`).

### Control plane

- Control plane gồm tenant registry, danh tính, onboarding và đo usage. Nó được tách khỏi data plane **về mặt logic**: package riêng, bảng riêng (`ct.tenants`), role DB chỉ cho phép ứng dụng đọc.
- Chưa xây control plane thành hệ thống độc lập. Với Dedicated Cell, tenant được tạo khi khởi tạo cell bằng `migrate bootstrap-tenant`.
- Tách control plane thành dịch vụ riêng khi thực sự cần quản lý nhiều cell tập trung hoặc khi bắt đầu Pooled Cell.

## Hệ quả

- Khách đòi cách ly chỉ cần một cell mới, không cần fork code.
- Mọi truy vấn và mọi job phải mang tenant context. Test tự động chứng minh tenant A không đọc hay ghi được dữ liệu của tenant B (`internal/db/db_integration_test.go`).
- Chi phí cố định của mỗi cell (DB Multi-AZ, endpoint, WAF) do một khách chịu. Phần này phải nằm trong mô hình giá.
- Nâng cấp phiên bản phải làm trên nhiều cell, nên quy trình phát hành phải tự động và lặp lại được (ADR-0010).

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| SaaS dùng chung ngay từ đầu | Khách tuân thủ đầu tiên cần cách ly; xây control plane đầy đủ quá sớm |
| Bản cài riêng theo khách, không có tenant context | Không mở được sang SaaS nếu không viết lại tầng dữ liệu |
| Schema riêng cho mỗi tenant | Migration nhân theo số tenant; chưa cần |
