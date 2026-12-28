# ADR-0010: Terraform theo module cell; GitHub Actions với OIDC; build một lần, promote cùng digest

- Trạng thái: Chấp nhận (2026-12-28; nền tảng GitHub và GitHub Actions chốt qua D7)
- Ngày: 2026-12-24

## Bối cảnh

- Cần dựng nhiều cell giống nhau: dev, stg, prod, cell riêng theo khách, và cell trong account khách.
- Mỗi thay đổi phải truy được nguồn gốc, rollback được và không dùng access key dài hạn.
- Hướng dài hạn là mỗi môi trường một AWS account. Giai đoạn đầu cho phép `dev` và `stg` dùng chung một account.

## Quyết định

### Terraform

| Thư mục | Vai trò |
|---|---|
| `infra/modules/cell` | Một cell đầy đủ. Ngoại lệ được phép phụ thuộc biến `environment` (ADR-0008) |
| `infra/modules/github-oidc` | OIDC provider và hai role cho một môi trường: `plan` và `deploy` |
| `infra/modules/state-backend` | Bucket state của một account: versioning, SSE-KMS, TLS-only, `prevent_destroy` |
| `infra/stacks/state-backend` | Root stack tạo bucket state, dùng local state (chạy một lần cho mỗi account) |
| `infra/stacks/ci-access` | Root stack tạo role CI cho một môi trường |
| `infra/stacks/cell` | Root stack của một cell trong một môi trường |

- **State độc lập** theo cell và môi trường, với key `cells/<cell_id>/<env>/terraform.tfstate` và `ci-access/<env>/terraform.tfstate`. Khoá state bằng S3 lock file (`use_lockfile`).
- Provider dùng `allowed_account_ids`, nên áp nhầm account sẽ fail trước khi thay đổi gì.
- Không có account ID, Region hay tên miền trong code. File `*.example` dùng placeholder rõ ràng.
- **`dev` và `stg` chung account:**
  - Tên tài nguyên có `<prefix>-<cell>-<env>`.
  - State key khác nhau.
  - Role CI riêng cho từng môi trường.
  - Policy của role deploy giới hạn theo prefix tên của môi trường đó.

### Kiểm tra IaC

`terraform fmt`, `validate` và `test` (mock provider, không cần credentials) chạy cho mọi module và stack trong CI. Trivy quét misconfig.

### CI/CD

- **`ci.yml`:** mọi PR và mọi push lên `main`. Không dùng AWS credentials.
- **`release.yml`:** build image backend một lần cho mỗi commit trên `main` (linux/amd64 và linux/arm64, có SBOM và provenance), đẩy lên registry build. Output là digest.
- **`deploy.yml`:** chạy thủ công với `environment`, `cell_id`, `image_digest`.
  - Job **plan** chạy trong GitHub environment `<env>-plan`, dùng role plan. Role này có ReadOnlyAccess, bị chặn đọc dữ liệu (S3 object, secret, KMS decrypt, log).
  - Job **apply** chạy trong GitHub environment `<env>`, dùng role deploy. Environment `prod` phải có required reviewers, tạo thành bước **duyệt thủ công**.
  - Apply dùng đúng file plan đã duyệt.
- **Promote image:** copy manifest nguyên vẹn bằng `crane copy` vào ECR của cell, rồi kiểm digest không đổi. Customer-Hosted Cell nhận image vào ECR trong account của khách.
- Mỗi role trust đúng `repo:<owner>/<repo>:environment:<env>` hoặc `…:environment:<env>-plan`. Session tối đa 1 giờ.

### Migration an toàn và rollback

- Thứ tự mỗi lần deploy (`.github/workflows/deploy.yml`):
  1. promote image theo digest vào ECR của cell;
  2. `terraform apply`;
  3. role DB, rồi job `migrate up` (owner role, có advisory lock, kiểm RLS sau khi chạy);
  4. ECS rolling update có deployment circuit breaker: service tự quay về task definition trước nếu task mới không khoẻ; workflow chờ tới khi service ổn định.
- **Expand/contract:** migration phải tương thích ngược với phiên bản ứng dụng đang chạy. Xoá hoặc đổi cột chia thành hai lần phát hành.
- `migrate down-to` bị chặn ở `stg` và `prod`. Sửa lỗi bằng một migration tiến mới.
- **Rollback ứng dụng:** deploy lại digest trước đó. Digest cũ vẫn còn vì ECR giữ ít nhất 10 image.
- **Rollback dữ liệu:** PITR, theo runbook.

### Phát triển local

- Docker Compose chạy PostgreSQL, migrate, api, worker, và Jaeger qua profile `tracing`. Không cần AWS credentials.
- Unit test không cần Docker. Integration test (`-tags=integration`) dùng Testcontainers.

## Hệ quả

- Một module cho mọi mô hình triển khai; khác biệt nằm ở biến.
- Mã ứng dụng, ingest và migration luôn đi cùng một image digest, nên không có lệch phiên bản giữa các phần.
- Workflow kiểm GitHub environment, biến và role ngay ở bước đầu và fail với thông báo rõ ràng nếu thiếu (xem `docs/open-decisions.md`, D7).
- Repository là public. Mọi giá trị riêng của deployment (account ID, ARN, tên miền) chỉ nằm trong biến và secret của GitHub environment, không nằm trong repo. Workflow chạy trên pull request từ fork không có quyền vào secret hay role AWS.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| AWS CDK | Thêm runtime; đội hạ tầng của khách thường đọc Terraform dễ hơn khi tự triển khai trong account của họ |
| Build lại image cho từng môi trường | Không chứng minh được code chạy ở prod là code đã test ở stg |
| Một role CI cho cả plan và apply | Role đọc PR có quyền thay đổi hạ tầng; vi phạm least privilege |
