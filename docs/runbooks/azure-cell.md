# Runbook: cell dedicated trên Azure

Cài và vận hành một cell một tenant trong subscription Azure (ADR-0015). Hạ tầng ở `infra/stacks/cell-azure` và module `infra/modules/cell-azure`.

## 1. Chuẩn bị

| Cần | Ghi chú |
|---|---|
| Subscription và quyền | Người chạy Terraform cần Owner, hoặc Contributor cùng User Access Administrator: module tạo role assignment và một custom role ở resource group của cell |
| Resource provider đã đăng ký | `Microsoft.App`, `Microsoft.DBforPostgreSQL`, `Microsoft.Storage`, `Microsoft.KeyVault`, `Microsoft.Network`, `Microsoft.OperationalInsights`, `Microsoft.Insights`, `Microsoft.ManagedIdentity` |
| Storage account cho state | Ngoài cell, có container `tfstate`; người chạy Terraform có Storage Blob Data Contributor |
| Azure Container Registry | Chứa hai image `backend` và `ingest` bản linux/amd64, tham chiếu theo digest |
| Front door của khách | Application Gateway WAF hoặc Front Door Premium trỏ `domain_name` vào API (bắt buộc ở `stg` và `prod`, vì environment là internal) |

Chép image theo digest từ registry phát hành vào ACR của khách (digest giữ nguyên):

```sh
crane copy <registry-phát-hành>/cost-telemetry/backend@sha256:<digest> <acr>.azurecr.io/cost-telemetry/backend:<digest-không-có-sha256:>
crane copy <registry-phát-hành>/cost-telemetry/ingest@sha256:<digest>  <acr>.azurecr.io/cost-telemetry/ingest:<digest-không-có-sha256:>
```

## 2. Triển khai

```sh
cd infra/stacks/cell-azure
cp backend.hcl.example backend.hcl          # điền storage account của state
cp env/prod.tfvars.example env/prod.tfvars  # hoặc dev.tfvars.example
terraform init -backend-config=backend.hcl
terraform plan -var-file=env/prod.tfvars -out=tfplan
terraform apply tfplan
```

Output `cell` có tên resource group, tên các job, host name nội bộ của API (`api_fqdn`) và client ID, principal ID của từng managed identity.

Lần đầu, chạy hai job theo thứ tự rồi chờ mỗi execution `Succeeded`:

```sh
az containerapp job start -g <resource_group_name> -n <job_names.bootstrap>
az containerapp job execution list -g <resource_group_name> -n <job_names.bootstrap> -o table
az containerapp job start -g <resource_group_name> -n <job_names.migrate>
```

- `bootstrap` chạy bằng identity là Microsoft Entra administrator của PostgreSQL. Job gắn `ct_owner` với identity `migrate`, gắn `ct_app_api`, `ct_app_worker`, `ct_app_ingest` với identity tương ứng, rồi tạo database `ct`.
- `migrate` chạy `migrate up` bằng `ct_owner`.

Worker và API chỉ kết nối được database sau hai bước này; trước đó log báo lỗi đăng nhập, đó là điều bình thường.

## 3. Tenant, đăng nhập, người dùng đầu tiên

Các lệnh quản trị chạy bằng job `migrate` với command khác. Start có ghi đè cần `Microsoft.App/jobs/write`, nên chỉ người vận hành có quyền đó chạy được. Lấy template, sửa `command`, rồi start:

```sh
az containerapp job show -g <rg> -n <job_names.migrate> --query properties.template -o yaml > migrate.yaml
# sửa containers[0].command, ví dụ:
#   ["/usr/local/bin/migrate", "bootstrap-tenant", "-id", "<tenant>", "-name", "<tên>"]
az containerapp job start -g <rg> -n <job_names.migrate> --yaml migrate.yaml
```

Lần lượt:

1. `bootstrap-tenant -id <tenant> -name <tên>`.
2. `configure-sso -tenant <tenant> -issuer <issuer> -client-id <id> -client-secret-ref azure-kv:https://<vault>.vault.azure.net/secrets/<tên>`. Secret do khách tạo trong Key Vault của cell (`key_vault_uri`); identity `api` có Key Vault Secrets User.
3. `bootstrap-admin -tenant <tenant> -email <email>`.
4. Khi cần: `breakglass-issue -tenant <tenant> -email <email> -secret-ref azure-kv:https://<vault>.vault.azure.net/secrets/breakglass`. Credential được ghi vào Key Vault, không ra log. Mỗi lần cấp, xoá hay dùng break-glass đều kích hoạt cảnh báo `breakglass`.

## 4. Nguồn dữ liệu

Cell Azure đọc nguồn Azure FOCUS **trong cùng tenant Entra** bằng identity `ingest`, không qua outbound federation:

1. Khách tạo export FOCUS như `deploy/customer/azure/README.md`.
2. Cấp cho principal ID `identities.ingest.principal_id`:
   - Storage Blob Data Reader trên container của export;
   - Cost Management Reader trên billing scope nếu bật đối soát;
   - Reader trên subscription nếu muốn đọc Advisor và Azure Monitor.
3. Khai báo nguồn với `tenant_id` là `tenant_id` của cell và `client_id` là `identities.ingest.client_id`. Nguồn khai báo identity khác bị báo `not_configured` kèm giá trị đúng.

Nguồn AWS, nguồn GCP và nguồn Azure ở tenant khác báo `not_configured`: cell Azure chưa cấp token mà các cloud đó tin cậy.

## 5. Pipeline

- "Lấy dữ liệu mới" và kiểm tra kết nối: worker ghi job `pipeline.execute` vào database, rồi start job `ingest` với template đã lưu. Execution chạy `ingest work -drain` cho tới khi hàng đợi trống.
- Nếu lần start lỗi, run vẫn nằm trong hàng đợi. Job `drain` chạy mỗi giờ (`drain_cron`) sẽ xử lý nó.
- Lịch theo tenant: job `run-<hash>` chạy `ingest run -tenant <t> -trigger schedule` theo `run_cron` (UTC).
- Ingest có 8 GiB ephemeral storage tại `/work`. Export rất lớn cần mount Azure Files cho `/work`; module chưa có tuỳ chọn này.

Xem log: Log Analytics `log-<cell>`, bảng `ContainerAppConsoleLogs_CL` (log JSON của ứng dụng) và `ContainerAppSystemLogs_CL` (sự kiện của job và replica).

## 6. Cảnh báo

| Cảnh báo | Điều kiện |
|---|---|
| `errors` | Có log `level=ERROR` trong 5 phút |
| `breakglass` | Có log `alarm=breakglass_used` |
| `job_failed` | Một execution của job thất bại |
| `db-cpu`, `db-storage` | CPU hoặc dung lượng database trên 80% |

Tất cả gửi tới action group `ag-<cell>` (`alarm_emails`).

## 7. Kiểm tra sau lần triển khai đầu tiên

- [ ] `bootstrap` và `migrate` thành công; API trả `200` ở `/readyz` qua front door.
- [ ] Đăng nhập SSO và break-glass được; client secret đọc được từ Key Vault.
- [ ] Nút "Lấy dữ liệu mới" start được job `ingest` bằng custom role `*-ingest-job-starter` (role chỉ có `jobs/read`, `jobs/start/action`, `jobs/executions/read`).
- [ ] Một run đầy đủ ghi lake, mart và kết quả đối soát của nguồn Azure trong cùng tenant.
- [ ] Ghi đè hoặc xoá blob trong container `audit` bị từ chối trong thời hạn retention.
- [ ] Cảnh báo `errors` và `breakglass` gửi được e-mail.

Ghi kết quả vào phần điều kiện của ADR-0015.

## 8. Gỡ cell

- `dev` (`allow_destroy = true`, policy audit chưa khoá): `terraform destroy -var-file=env/dev.tfvars`. Blob audit còn trong thời hạn retention vẫn chặn việc xoá storage account; dùng `audit_retention_days` ngắn ở `dev`.
- `stg`, `prod`: resource group có management lock `CanNotDelete` và policy audit đã khoá. Policy khoá không rút ngắn được, nên storage account chỉ xoá được khi mọi blob audit hết hạn. Gỡ lock, xoá các tài nguyên khác, giữ storage account tới hạn.
