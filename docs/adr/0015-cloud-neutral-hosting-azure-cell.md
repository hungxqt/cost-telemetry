# ADR-0015: Hosting không gắn với một cloud; cell dedicated trên Azure

- Trạng thái: Đề xuất
- Ngày: 2026-12-29
- Liên quan: ADR-0001 (cell), ADR-0003 (job và điều phối), ADR-0004 (lake), ADR-0008 (bảo mật), ADR-0010 (IaC), ADR-0014 (dữ liệu đa cloud)

## Bối cảnh

ADR-0014 tách ba khái niệm: hosting provider, data provider và deployment model. Hosting khi đó chỉ có AWS. Khách muốn cài Cost Telemetry trong tenant Azure của chính họ để dữ liệu chi phí không rời cloud của họ, và để vận hành bằng công cụ họ đã có.

Phụ thuộc AWS trong code (tháng 12/2026) tập trung ở các điểm sau; phần còn lại (API, mart, DuckDB, hàng đợi job trong PostgreSQL, chính sách dữ liệu, UI) không gắn với cloud:

| Điểm | AWS | Package |
|---|---|---|
| Lake, archive audit | S3 (`blob.NewS3`) | `blob`, `cmd/ingest`, `cmd/worker` |
| Đăng nhập database | RDS IAM token | `db/iamauth.go`, `db/bootstrap.go` |
| Secret | Secrets Manager (`aws-sm:`) | `secretref`, `oidcauth`, `cmd/migrate` |
| Điều phối pipeline | Step Functions + ECS task theo bước | `pipeline/start.go`, `cmd/worker` |
| Lịch chạy | EventBridge Scheduler | IaC |
| Sự kiện ra ngoài | EventBridge | `events` |
| Email | SES (đã có SMTP) | `notify` |
| AI | Bedrock | `assistant` |
| Token đọc nguồn Azure/GCP | STS `GetWebIdentityToken` | `federation` |
| Hạ tầng | Terraform module `cell` (khoảng 2.400 dòng) | `infra/` |

Những gì đã kiểm chứng bằng tài liệu chính thức (tháng 12/2026):

- **Container Apps.** Ứng dụng và job chạy trong một environment; job có loại Manual, Schedule, Event. Bắt đầu job qua ARM `POST .../Microsoft.App/jobs/{job}/start`. Từ cuối 2026, start **có ghi đè** template cần thêm `Microsoft.App/jobs/write`; start không ghi đè chỉ cần `Microsoft.App/jobs/start/action`. Role dựng sẵn "Container Apps Jobs Operator" dùng wildcard `Microsoft.App/jobs/*/action`, gồm cả `listSecrets`; Microsoft khuyên dùng custom role chỉ có các action cần thiết. Ephemeral storage tối đa 8 GiB mỗi replica (trên 1 vCPU); dung lượng lớn hơn phải mount Azure Files. Token của managed identity lấy từ `IDENTITY_ENDPOINT` với header `X-IDENTITY-HEADER`, tham số `resource`, `api-version=2019-08-01` và `client_id` cho user-assigned identity. Nguồn: [jobs](https://learn.microsoft.com/en-us/azure/container-apps/jobs), [Jobs - Start](https://learn.microsoft.com/en-us/rest/api/resource-manager/containerapps/jobs/start), [thay đổi quyền ghi đè](https://github.com/microsoft/azure-container-apps/issues/1872), [storage mounts](https://learn.microsoft.com/en-us/azure/container-apps/storage-mounts), [managed identity](https://learn.microsoft.com/en-us/azure/container-apps/managed-identity).
- **Azure Database for PostgreSQL Flexible Server.** PostgreSQL 18 GA. Đăng nhập Entra bằng access token của resource `https://ossrdbms-aad.database.windows.net` làm mật khẩu. Role Entra tạo bằng `pgaadauth_create_principal_with_oid(role, oid, 'service', isAdmin, isMfa)` trên database `postgres`, hoặc gắn cho role có sẵn bằng `SECURITY LABEL for "pgaadauth" on role ... is 'aadauth,oid=<oid>,type=service'`. Nguồn: [phiên bản](https://learn.microsoft.com/en-us/azure/postgresql/configure-maintain/concepts-supported-versions), [quản lý role Entra](https://learn.microsoft.com/en-us/azure/postgresql/security/security-manage-entra-users), [kết nối bằng managed identity](https://learn.microsoft.com/en-us/azure/postgresql/security/security-connect-with-managed-identity).
- **Key Vault.** Data plane `GET {vault}/secrets/{name}?api-version=2025-07-01`. Nguồn: [Get Secret](https://learn.microsoft.com/en-us/rest/api/keyvault/secrets/get-secret/get-secret?view=rest-keyvault-secrets-2025-07-01).
- **Terraform.** Provider `hashicorp/azurerm` bản 5.16.0 (12/2026).

## Quyết định

1. **Cloud hosting là thuộc tính của cell.** Biến `CT_CLOUD` (`aws` mặc định, `azure`) chọn bản cài đặt của từng điểm ở bảng trên. Không có lớp trừu tượng chung cho mọi cloud: mỗi điểm có một interface nhỏ đã có hoặc thêm mới, và một bản cài đặt cho mỗi cloud.
2. **Phạm vi đầu tiên: cell dedicated trên Azure** (một tenant, trong subscription của khách hoặc do nhà cung cấp vận hành riêng). `CT_CLOUD=azure` bắt buộc `CT_CELL_DEDICATED=true`. Cell pooled trên Azure không làm ở bước này vì cách ly tenant theo identity ở từng bước pipeline (`tenant_role` của ADR-0014) chưa có bản tương đương.
3. **Dịch vụ managed của Azure, không dùng Kubernetes.**

   | Vai trò | Azure |
   |---|---|
   | API, worker | Container Apps (app) |
   | Pipeline, migrate, bootstrap | Container Apps Jobs (Manual); lịch chạy là job Schedule |
   | Database | PostgreSQL Flexible Server 18, chỉ đăng nhập Entra, truy cập private trong VNet |
   | Lake | Blob container trong storage account riêng của cell, không có shared key |
   | Archive audit | Blob container có immutability policy theo thời gian (WORM) |
   | Secret | Key Vault, phân quyền bằng RBAC |
   | Danh tính | Một user-assigned managed identity cho mỗi vai trò (api, worker, ingest, migrate) |
   | Log, cảnh báo | Log Analytics + Azure Monitor (scheduled query alert), action group gửi email |
   | Image | Registry của khách (ACR), tham chiếu theo digest |

4. **Code gọi REST trực tiếp, không thêm Azure SDK**, giống `internal/provider/azure` hiện có. Lý do: giữ nhỏ tập dependency và bề mặt cập nhật bảo mật; các API cần dùng ít và ổn định.
   - `blob`: scheme `azblob://<account>/<container>/<prefix>` đọc, ghi, liệt kê, xoá bằng token của managed identity. Store chỉ đọc hiện có trong `provider/azure` chuyển vào `blob` để dùng chung.
   - `secretref`: thêm `azure-kv:https://<vault>.vault.azure.net/secrets/<name>`. `oidcauth` và lệnh `migrate breakglass-issue` dùng chung resolver thay vì gọi Secrets Manager trực tiếp.
   - `db`: `CT_DATABASE_AUTH` = `password` | `rds_iam` | `entra`. `CT_DATABASE_IAM_AUTH=true` vẫn được nhận và tương đương `rds_iam`. `migrate bootstrap-roles` trên Azure gắn `ct_owner`, `ct_app` với object ID của managed identity tương ứng.
   - `azureid` (mới): lấy và cache token của user-assigned managed identity trong Container Apps.
5. **Pipeline trên Azure chạy bằng hàng đợi job có sẵn.** Worker nhận `ingest.start` và `source.check` như trên AWS. Starter của Azure ghi một job `pipeline.execute` (khoá chống trùng theo run ID) rồi start job Container Apps của ingest **không ghi đè template**. Execution chạy `ingest work -drain`, xử lý `pipeline.execute` trong cùng process cho tới khi hàng đợi trống thì thoát. Nhờ vậy identity của worker chỉ cần `jobs/start/action` và `jobs/read` (custom role), và không có đường nào thay image hay command của job. Một job Schedule chạy `ingest work -drain` định kỳ để xử lý run còn treo nếu lần start bị lỗi. Lịch chạy theo tenant là job Schedule chạy `ingest run -tenant <t> -trigger schedule`.
6. **Nguồn dữ liệu của cell Azure.** Nguồn Azure trong cùng tenant Entra được đọc bằng managed identity của ingest: `client_id` của nguồn phải là client ID của identity đó, không qua outbound federation. Nguồn AWS, nguồn GCP và nguồn Azure ở tenant Entra khác cần token OIDC do Entra cấp được AWS hoặc Google tin cậy; bước này chưa làm, adapter trả `not_configured` kèm lý do.
7. **Ingress.** Environment Container Apps mặc định là internal (chỉ trong VNet); khách đặt Application Gateway WAF hoặc Front Door phía trước. Ở `dev` được phép external kèm danh sách IP. `stg` và `prod` bắt buộc internal.
8. **Không chuyển ở bước này:** trợ lý AI (`CT_AI_ENABLED=true` bị từ chối khi `CT_CLOUD=azure`), phát sự kiện ra EventBridge (tắt), SES (dùng SMTP, ví dụ Azure Communication Services SMTP).
9. **IaC.** Module `infra/modules/cell-azure` và stack `infra/stacks/cell-azure` (azurerm 5.x), test bằng `terraform test` với mock provider. Module AWS giữ nguyên.

## Hệ quả

- Hai bản cài đặt cho mỗi điểm phụ thuộc cloud phải giữ cùng hành vi; test hợp đồng chung (store, secret, starter) chạy với cả hai.
- Ingest trên Container Apps chỉ có 8 GiB ephemeral; export lớn cần mount Azure Files cho `CT_INGEST_WORK_DIR` (biến của module).
- Không có tài khoản Azure để chạy thật: REST client được test bằng server giả lập theo tài liệu, IaC bằng mock provider. Runbook có danh sách kiểm tra sau lần triển khai đầu tiên.
- Chi phí cố định của cell Azure (PostgreSQL, Container Apps, Log Analytics) được ghi trong `docs/cost-model.md`.

## Điều kiện để chuyển sang "Chấp nhận"

ADR chuyển sang "Chấp nhận" khi các điểm sau được xác nhận trên subscription Azure của khách đầu tiên:

1. `terraform apply` của `infra/stacks/cell-azure` chạy xong trên subscription trống; `terraform destroy` xoá hết trừ archive audit còn trong thời hạn WORM.
2. `migrate bootstrap-roles` gắn được `ct_owner` và `ct_app` với managed identity; `migrate up` và API kết nối bằng token Entra.
3. Worker start được job ingest bằng custom role chỉ có `jobs/start/action` và `jobs/read`; một run đầy đủ ghi lake, mart và kết quả đối soát.
4. Archive audit không ghi đè và không xoá được trong thời hạn retention.
5. Nguồn Azure FOCUS trong cùng tenant đọc được bằng identity của ingest.

## Phương án đã cân nhắc

| Phương án | Ưu | Nhược | Lý do không chọn |
|---|---|---|---|
| Kubernetes chung (EKS/AKS/GKE + Helm) | Một gói triển khai | Khách phải vận hành Kubernetes; đi ngược ECS ở ADR-0003 | Chi phí vận hành cao hơn lợi ích ở quy mô cell dedicated |
| Azure SDK cho Go | Ít code HTTP tự viết | Thêm nhiều module và bản cập nhật bảo mật | Code hiện có đã gọi REST của Azure; số API cần thêm ít |
| Start job có ghi đè command và env | Truyền tham số trực tiếp | Cần `jobs/write`; ai start được thì thay được image | Hàng đợi có sẵn truyền tham số an toàn hơn |
| Job Event với KEDA PostgreSQL scaler | Không cần worker gọi ARM | Scaler cần credential đọc bảng job qua RLS | Phức tạp và rộng quyền hơn |
| Port cả cell pooled | Một kiến trúc cho mọi mô hình | Cần identity riêng cho mỗi tenant ở từng bước | Chưa có nhu cầu; để bước sau |

## Bổ sung bởi ADR-0017

Cell trên Azure hỗ trợ Optimization Playbooks tới chế độ `assisted` (biến `remediation_mode` của module `cell-azure`: `off` hoặc `assisted`). Cell có một danh tính ingest duy nhất, nên không tách được danh tính kích hoạt automation khỏi danh tính đọc; `managed` bị từ chối ở cấu hình và ở Terraform.
