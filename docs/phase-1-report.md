# Báo cáo Giai đoạn 1: lát cắt đầu tiên

Ngày: 2026-12-25. Phạm vi theo `docs/roadmap.md`, Giai đoạn 1.

**Trạng thái: hoàn thành** theo quyết định của chủ sản phẩm ngày 2026-12-25. Hai tiêu chí cần AWS và dữ liệu thật (mục 1) không chặn Giai đoạn 2; chúng trở thành bước nghiệm thu khi dựng cell `dev` đầu tiên.

## 1. Tóm tắt

Lát cắt dữ liệu đầu tiên đã chạy được từ đầu đến cuối ở local:

> Data Export CUR 2.0 (Parquet) → collector → lake bronze → DuckDB (FOCUS + mart) → lake gold có manifest → mart PostgreSQL → semantic layer → API → SPA (Tổng quan, Cost Explorer).

Hạ tầng AWS của cell (mạng, RDS, ECS, ALB, Step Functions, Scheduler) đã viết bằng Terraform và được kiểm bằng `terraform test` với provider giả. **Chưa dựng trên AWS** vì chưa có account (D7) và theo yêu cầu không tạo tài nguyên tốn phí.

Hai tiêu chí của Giai đoạn 1 cần AWS và dữ liệu thật. Chúng chưa được đo và được chuyển thành nghiệm thu của cell `dev` đầu tiên:

| Tiêu chí | Trạng thái |
|---|---|
| Một tenant thật thấy 13 tháng chi phí, lệch Cost Explorer ≤ 0,5% mỗi tháng | Code đối soát đã có và đã test với Cost Explorer giả. Đo khi có export thật và role của khách |
| Dedicated Cell `dev` dựng lại được từ đầu bằng pipeline | Terraform và workflow `deploy` đã có. Kiểm khi có account `dev`, chứng chỉ ACM và các biến GitHub environment |

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00002`: `data_sources`, `source_partitions` (watermark), `ingest_runs`, `tenant_leases`, `jobs`, `mart_cost_daily`, `cost_reconciliation`; mọi bảng có RLS ép buộc. sqlc sinh code với kiểu `money.Decimal`, `*time.Time`, `*string` | `internal/db` |
| Hàng đợi job (ADR-0003) | Enqueue trong transaction nghiệp vụ, claim `FOR UPDATE SKIP LOCKED` theo từng tenant, lease có gia hạn, retry backoff, `dead`, dedupe | `internal/jobs` |
| Lake | Store S3 và thư mục local; layout bronze/gold; manifest + `CURRENT`, mang sang file của kỳ không đổi, chặn publish chồng | `internal/blob`, `internal/lake` |
| Collector CUR 2.0 | Đọc `Manifest.json` của Data Exports, phát hiện kỳ thay đổi qua `executionId`, chỉ chấp nhận file Parquet trong đúng export và kỳ; assume role của khách với ExternalId; kiểm chủ bucket | `internal/cur`, `internal/pipeline/sources.go` |
| Transform (D11) | DuckDB nhúng, bị khoá vào thư mục làm việc; FOCUS v1 (billed, effective phân bổ SP/RI, list); mart theo ngày; quy tắc double → decimal | `internal/transform` |
| Mart | Thay theo (nguồn, kỳ) trong một transaction, qua bảng tạm vì `COPY` không dùng được với RLS | `internal/cost/mart.go` |
| Đối soát | Cost Explorer `UnblendedCost` theo tháng, ngưỡng 0,5%, lưu kết quả; lỗi đối soát là cảnh báo, không làm hỏng run | `internal/cost/reconcile.go` |
| Pipeline | collect → transform → mart → reconcile; mỗi bước chạy được như một ECS task; trạng thái trong `ingest_runs`; lease theo tenant | `internal/pipeline` |
| Semantic layer v1 | 3 metric, 9 chiều cột + `tag:<key>`; SQL tham số hoá; top-N kèm nhóm "other" | `internal/semantic` |
| API | `/api/v1/me`, `cost/catalog`, `cost/overview` (ETag), `cost/query`, `cost/dimensions/{d}/values`, `ingest/runs` (GET, POST). Quyền theo route, mặc định từ chối. Chế độ xác thực `local` chỉ cho phát triển | `internal/httpapi`, `api/openapi/openapi.yaml` |
| SPA | Tổng quan (MTD, so cùng kỳ, theo ngày, top dịch vụ/account, loại phí, độ mới, đối soát, nút lấy dữ liệu) và Cost Explorer (metric, khoảng ngày, độ chi tiết, nhóm, lọc). Số tiền định dạng từ chuỗi decimal | `web/src` |
| Entrypoint | `ingest` (các bước, `run`, `work`, `source add/list`, `sample`, `check`); `worker` (`ingest.start` → Step Functions); `migrate bootstrap-roles`; API nối cost và ingest | `cmd/` |
| Xác thực DB | IAM database authentication cho `ct_owner`, `ct_app`; không còn mật khẩu ứng dụng ở AWS | `internal/db/iamauth.go`, `bootstrap.go` |
| Terraform cell | VPC 2–3 AZ, NAT hoặc không Internet (VPC endpoint), Flow Logs; RDS PostgreSQL 18 (IAM auth, KMS, PITR, Multi-AZ ở prod); ECS Fargate arm64 (api, worker, migrate, bootstrap, ingest); ALB HTTPS; Step Functions + Scheduler; IAM tối thiểu theo task | `infra/modules/cell` |
| Role của khách | CloudFormation và module Terraform: chỉ đọc export, `ce:GetCostAndUsage`, trust đúng role ingest kèm ExternalId | `deploy/customer`, `infra/modules/customer-read-role` |
| Đóng gói và CI/CD | Image `ingest` riêng (CGO, distroless `cc`); CI build ingest có CGO, integration test toàn module, job transform trên `ubuntu-24.04-arm`, build 2 image; `release` và `deploy` cho 2 digest, chạy bootstrap + migrate | `build/docker`, `.github/workflows` |
| Local | Compose thêm `ingest-worker` và volume lake; dữ liệu mẫu 13 tháng | `docker-compose.yml`, `internal/devdata` |

## 3. Kết quả kiểm thử

| Kiểm thử | Kết quả |
|---|---|
| Unit test Go (`go test ./...`, 16 package có test) | Đạt |
| Integration test PostgreSQL: RLS, migration lên/xuống, `bootstrap-roles`, hàng đợi job (vòng đời, lease hết hạn, tenant không thấy job của nhau), lease pipeline | Đạt |
| Test CGO trong Docker (`ingest.Dockerfile --target test`): tổng billed, effective, list do DuckDB ghi **bằng đúng** tổng tính lại bằng decimal từ dữ liệu nguồn; từ chối file sai kỳ và file ngoài thư mục làm việc | Đạt |
| Integration test pipeline đầu cuối (PostgreSQL + DuckDB; 3 lượt: tải đầu, không đổi, giao mới; cách ly tenant) | Chạy trong CI Linux; trên Windows tự bỏ qua vì không có C compiler |
| Đầu cuối local bằng Compose, 13 tháng dữ liệu mẫu (5 account × 40 tài nguyên, theo ngày) | collect 0,1 s, transform 2,3 s, mart 4,4 s; tổng 6,9 s. API trả overview, query nhóm theo tag, giá trị chiều, `304` với ETag, `400` với chiều không hợp lệ. Nút lấy dữ liệu: 2 yêu cầu liên tiếp ra cùng một job; job chạy xong với 0 kỳ thay đổi |
| Web: lint, typecheck, 9 test, build | Đạt |
| Terraform: module `cell` 9 test (gồm prod HA, mạng hạn chế, từ chối image không ghim digest), `customer-read-role` 3 test, validate các stack | Đạt |
| actionlint, sqlc diff, golangci-lint, denylist, Trivy | Đạt (xem mục 6 về Trivy) |

Hai lỗi chỉ lộ ra khi chạy đầu cuối, đã sửa:
- Regex trong `CHECK` có số lần lặp > 255, PostgreSQL từ chối khi chèn. Đã tách giới hạn độ dài ra `length()`.
- Bảng tạm của loader thiếu giá trị mặc định `tenant_id`. Đã thêm `INCLUDING DEFAULTS`.

## 4. Quyết định đã áp dụng

| Quyết định | Ghi chú |
|---|---|
| D11: DuckDB nhúng trong `cmd/ingest` | Theo spike. Coi là đã chấp nhận khi được yêu cầu tiếp tục Giai đoạn 1 |
| ADR-0003: hàng đợi job trên PostgreSQL | Như trên |
| Mart thay theo (nguồn, kỳ), chưa phân vùng | ADR-0002, ghi chú triển khai |
| IAM database authentication, chỉ task `bootstrap` đọc mật khẩu master | ADR-0008 |
| D13: giữ contract test, chưa sinh server từ OpenAPI | 7 endpoint nghiệp vụ vẫn dễ giữ khớp bằng test. Xem lại khi số endpoint tăng đáng kể |
| Silver chưa dùng cho CUR | ADR-0004, ghi chú triển khai |

## 5. Còn tồn tại

| Vấn đề | Ảnh hưởng | Hướng xử lý |
|---|---|---|
| Chưa chạy trên AWS: Terraform, IAM, Step Functions, Scheduler, IAM DB auth, `deploy.yml` chỉ được kiểm bằng mock và lint | Có thể còn lỗi chỉ lộ khi apply | Dựng cell `dev` ngay khi có account (D7) |
| Lần deploy đầu cần tạo 2 repository ECR bằng `-target` | Một bước tay | `docs/development.md` §6 |
| Migration chạy sau khi task mới khởi động | Mọi migration phải tương thích ngược một phiên bản (expand/contract) | Ghi ở đầu `deploy.yml`; xem lại nếu cần migrate trước rollout |
| `sslmode=require`, chưa kiểm chứng chỉ RDS | Mã hoá có, nhưng chưa chống giả mạo máy chủ | Đưa CA bundle RDS vào image, `verify-full` (Giai đoạn 2) |
| Cell `egress = "none"` không gọi được Cost Explorer (không có VPC endpoint) | Không có đối soát ở mạng hạn chế | Ghi rõ khi onboarding; cân nhắc đối soát bằng tổng của chính export |
| FOCUS v1 là tập con; chưa kiểm conformance; ánh xạ `ChargeCategory` của Discount cần đối chiếu với export FOCUS của AWS | Có thể lệch phân loại phí | So với export FOCUS 1.2 của cùng account khi có dữ liệu thật |
| Mart chưa phân vùng | Truy vấn có thể chậm khi dữ liệu lớn | Đo với dữ liệu thật; phân vùng theo tháng nếu cần |
| Thời gian trên Graviton thật chưa đo | Định cỡ task ingest | CI có job arm64 cho độ đúng; đo thời gian trong cell `dev` |
| Dữ liệu mẫu đặt RIFee và Tax vào ngày 1 và bỏ chúng ở tháng chưa kết thúc, nên MTD tháng hiện tại thấp hơn cùng kỳ | Chỉ ảnh hưởng demo | Không cần xử lý |
| SPA chưa có test trình duyệt thật; chưa phục vụ SPA từ cell (CloudFront ở Giai đoạn 2) | | Giai đoạn 2 |
| Truy cập API ở AWS cần SSO | Cell `dev` chưa có người dùng đăng nhập được | Giai đoạn 2 (D8); trước đó dùng local với dữ liệu thật của khách |

## 6. Ghi chú bảo mật

- Trivy chạy với cơ sở dữ liệu lỗ hổng đã cache trên máy (lần tải mới bị timeout); CI chạy Trivy với cơ sở dữ liệu mới nhất.
- Không có giá trị thật trong repo: account ID ví dụ `111122223333` và `210000000000` chỉ có trong test và dữ liệu giả; file mẫu dùng placeholder `<…>`.
- File `.env` local được tạo với mật khẩu ngẫu nhiên và nằm trong `.gitignore`.

## 7. Cần thông tin hoặc quyết định

1. **D7 provisioning:** account `dev` (và `stg` nếu dùng chung), Region, chứng chỉ ACM cho tên miền của cell, CIDR client được vào ALB, quy tắc SCP/permissions boundary.
2. **Khách đầu tiên:** một Data Export CUR 2.0 (Parquet) có thể đọc, để đo tiêu chí lệch ≤ 0,5%.
3. **D10:** phạm vi MVP (đề xuất ở `docs/open-decisions.md` §4).
4. **D5:** quy mô để định cỡ RDS và task ingest.
5. **D8:** IdP của khách đầu tiên, cho SSO ở Giai đoạn 2.
