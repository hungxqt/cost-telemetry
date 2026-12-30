# Chính sách bảo mật

## Báo cáo lỗ hổng

Gửi báo cáo riêng tư qua GitHub: tab **Security** của repo → **Report a vulnerability** ([link](https://github.com/hungxqt/cost-telemetry/security/advisories/new)). Báo cáo chỉ người duy trì repo đọc được.

Nên gửi kèm:

- thành phần bị ảnh hưởng (entrypoint, route, module Terraform) và commit;
- các bước tái hiện, hoặc proof of concept tối thiểu;
- tác động dự kiến (lộ dữ liệu tenant khác, leo quyền, ...).

Không mở issue công khai cho lỗ hổng bảo mật.

## Baseline áp dụng trong repo

Chi tiết ở [ADR-0008](docs/adr/0008-security-baseline.md). Các kiểm tra tự động:

- **Secret và tên cấm:** quét secret (Trivy) và kiểm danh sách từ cấm (`scripts/check-denylist.sh`). Danh sách từ cấm nằm ngoài repo.
- **Thư viện:** `govulncheck` cho Go, `npm audit` cho web, Trivy cho mọi lock file.
- **Cấu hình:** Trivy misconfig cho Dockerfile và Terraform; `terraform test` kiểm baseline của từng module.
- **Kiến trúc:** test chặn số thực nhị phân trong code nghiệp vụ, chặn import sai module, kiểm route và hợp đồng OpenAPI, kiểm RLS của mọi bảng tenant.
- **Optimization Playbooks (ADR-0017):** mặc định tắt. Test kiểm trợ lý AI không có tool ghi, role đọc của khách không có action ghi, trigger role không có action thay đổi tài nguyên, role thực thi chỉ có đúng danh sách action đã ghim và không có thao tác xoá, và mọi role task của cell bị deny trên trigger role. Threat model ở [docs/optimization-playbooks/threat-model.md](docs/optimization-playbooks/threat-model.md).
- **CI/CD:** action pin theo commit SHA, quyền token tối thiểu, OIDC thay cho access key.
- **Nguồn Azure và Google Cloud:** không lưu bí mật; token ngắn hạn có audience riêng từng nguồn, task của mỗi tenant chạy bằng role riêng, chính sách dữ liệu chặn chép dữ liệu ngoài AWS theo mặc định. Mô hình mối đe doạ ở [docs/multicloud.md](docs/multicloud.md#13-mô-hình-mối-đe-doạ).
