# Chính sách bảo mật

## Báo cáo lỗ hổng

Kênh tiếp nhận báo cáo lỗ hổng chưa được thiết lập: `<security-contact-placeholder>`. Cần chốt kênh này trước khi phát hành bản đầu tiên.

Không mở issue công khai cho lỗ hổng bảo mật.

## Baseline áp dụng trong repo

Chi tiết ở [ADR-0008](docs/adr/0008-security-baseline.md). Các kiểm tra tự động:

- **Secret và tên cấm:** quét secret (Trivy) và kiểm danh sách từ cấm (`scripts/check-denylist.sh`). Danh sách từ cấm nằm ngoài repo.
- **Thư viện:** `govulncheck` cho Go, `npm audit` cho web, Trivy cho mọi lock file.
- **Cấu hình:** Trivy misconfig cho Dockerfile và Terraform; `terraform test` kiểm baseline của từng module.
- **Kiến trúc:** test chặn số thực nhị phân trong code nghiệp vụ, chặn import sai module, kiểm route và hợp đồng OpenAPI, kiểm RLS của mọi bảng tenant.
- **CI/CD:** action pin theo commit SHA, quyền token tối thiểu, OIDC thay cho access key.
