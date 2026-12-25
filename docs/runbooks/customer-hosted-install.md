# Runbook: cài Customer-Hosted Cell trong mạng hạn chế

Cell chạy trong account của khách, không có đường ra Internet (`egress = "none"`). Chưa diễn tập: cần một account bị khoá Internet (tiêu chí Giai đoạn 2).

## 1. Điều kiện

| Yêu cầu | Ghi chú |
|---|---|
| Account AWS của khách và một role cài đặt | Quyền tạo VPC, RDS, ECS, ALB, WAF, KMS, S3, IAM role có path `/ct/…`, Step Functions, Scheduler, CloudWatch |
| Region | Mặc định `ap-southeast-1` (NFR-RES) |
| Chứng chỉ ACM và tên miền nội bộ | Cho ALB internal |
| Dải CIDR không trùng mạng của khách | `vpc_cidr` |
| IdP OIDC của khách, truy cập được từ subnet private | API gọi discovery, JWKS và token endpoint của IdP. Nếu IdP ở ngoài Internet, cần proxy hoặc đường riêng; đây là ngoại lệ duy nhất ra ngoài |
| Data Export CUR 2.0 trong cùng Region | Đọc qua S3 gateway endpoint |

## 2. Những gì khác với Dedicated Cell

- Không NAT, không Internet gateway cho task. AWS API đi qua VPC endpoint: ECR (api, dkr), CloudWatch Logs, STS, Secrets Manager, KMS, Step Functions; S3 qua gateway endpoint.
- **Không có đối soát Cost Explorer**: Cost Explorer không có VPC endpoint. Run vẫn thành công; trang Tổng quan ghi "chưa có kết quả đối soát".
- SPA do API phục vụ, nên không cần CloudFront hay dịch vụ toàn cầu nào (NFR-RES).

## 3. Sao chép image

Image được build một lần ở registry của nhà cung cấp. Sao chép theo **digest** vào ECR của cell, từ một máy có cả hai đường mạng:

```bash
crane copy <registry-nhà-cung-cấp>/backend@sha256:<digest> <account>.dkr.ecr.<region>.amazonaws.com/ct/<cell>/<env>/backend:<digest-không-có-sha256:>
crane copy <registry-nhà-cung-cấp>/ingest@sha256:<digest>  <account>.dkr.ecr.<region>.amazonaws.com/ct/<cell>/<env>/ingest:<…>
crane digest <đích>   # phải trùng digest nguồn
```

Nếu không có máy nối cả hai bên: `crane pull --format=oci` ra file tar, chuyển file theo quy trình của khách, rồi `crane push`. Kiểm digest sau khi push.

## 4. Cài đặt

1. Stack `state-backend` trong account khách.
2. Tạo hai repository ECR trước (`terraform apply -target=module.cell.aws_ecr_repository.backend -target=module.cell.aws_ecr_repository.ingest`), rồi sao chép image (mục 3).
3. `terraform apply` stack `cell` với:
   ```hcl
   deployment_model = "customer_hosted"
   runtime = {
     egress                = "none"
     alb_internet_facing   = false
     allowed_ingress_cidrs = ["<mạng người dùng>"]
   }
   ```
4. Chạy task `bootstrap` rồi `migrate` (như bước "Database roles and migrations" của `deploy.yml`).
5. Tạo tenant, cấu hình SSO và quản trị đầu tiên: `docs/runbooks/sso.md`.
6. Onboarding nguồn: `deploy/customer/README.md`. Role đọc nằm trong chính account đó, nên trust policy trỏ tới role ingest cùng account.

## 5. Nghiệm thu

| Kiểm tra | Cách làm |
|---|---|
| Không có đường ra Internet | Route table private không có `0.0.0.0/0`; security group chỉ cho HTTPS tới CIDR của VPC và prefix list S3 |
| Task khởi động được | `aws ecs describe-services`: api và worker ổn định |
| Đăng nhập | Theo `docs/runbooks/sso.md` §4 |
| Pipeline | Nút "Lấy dữ liệu mới"; run `succeeded`, có dữ liệu theo ngày |
| Audit | Bản xuất xuất hiện trong bucket audit sau tối đa 1 giờ |
| Alarm | Gửi thử: `aws cloudwatch set-alarm-state --alarm-name ct-<cell>-<env>-job_dead --state-value ALARM --state-reason test` |
