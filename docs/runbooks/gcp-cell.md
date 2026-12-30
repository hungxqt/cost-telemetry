# Runbook: cell dedicated trên Google Cloud

Cài và vận hành một cell một tenant trong project GCP (ADR-0016). Hạ tầng ở `infra/stacks/cell-gcp` và module `infra/modules/cell-gcp`.

## 1. Chuẩn bị

| Cần | Ghi chú |
|---|---|
| Project và billing | Một project riêng cho cell, đã gắn billing account |
| Quyền của người chạy Terraform | Owner của project. Nếu không dùng Owner: Editor cùng Project IAM Admin, Cloud Run Admin, Storage Admin và Secret Manager Admin, vì module gán IAM ở cấp project, job, bucket và secret |
| API bật sẵn | `cloudresourcemanager.googleapis.com` và `serviceusage.googleapis.com`, để Terraform bật các API còn lại (Cloud Run, Cloud SQL Admin, Secret Manager, Service Networking, Compute, IAM Credentials, Cloud Scheduler, Monitoring, Logging) |
| Bucket cho state | Ngoài cell, uniform access, bật object versioning; người chạy Terraform có Storage Object Admin trên bucket |
| Artifact Registry | Repository Docker trong cùng project, chứa `backend` và `ingest` bản linux/amd64, tham chiếu theo digest. Service agent của Cloud Run đọc được repository cùng project mà không cần cấp thêm quyền |
| DNS | Quyền tạo bản ghi A cho `domain_name` |

Chép image theo digest từ registry phát hành vào Artifact Registry của khách (digest giữ nguyên):

```sh
gcloud auth configure-docker <region>-docker.pkg.dev
crane copy <registry-phát-hành>/cost-telemetry/backend@sha256:<digest> <region>-docker.pkg.dev/<project>/<repo>/backend:<digest-không-có-sha256:>
crane copy <registry-phát-hành>/cost-telemetry/ingest@sha256:<digest>  <region>-docker.pkg.dev/<project>/<repo>/ingest:<digest-không-có-sha256:>
```

## 2. Triển khai

```sh
cd infra/stacks/cell-gcp
cp backend.hcl.example backend.hcl          # điền bucket của state
cp env/prod.tfvars.example env/prod.tfvars  # hoặc dev.tfvars.example
gcloud auth application-default login
terraform init -backend-config=backend.hcl
terraform plan -var-file=env/prod.tfvars -out=tfplan
terraform apply tfplan
```

Output `cell` có địa chỉ load balancer (`load_balancer_ip`), tên các job, e-mail của từng service account, tên instance Cloud SQL, hai bucket và các secret.

- Trỏ bản ghi A của `domain_name` về `load_balancer_ip`. Chứng chỉ Google-managed chỉ được cấp sau khi bản ghi này có hiệu lực; trong lúc chờ, HTTPS báo lỗi chứng chỉ.
- Với `runtime.edge = "external_lb"`, module không tạo load balancer. Load balancer của khách dùng serverless NEG `api_neg_id` làm backend; API chỉ nhận traffic qua load balancer.

Lần đầu, chạy hai job theo thứ tự, mỗi lệnh chờ execution kết thúc:

```sh
gcloud run jobs execute <job_names.bootstrap> --region <region> --wait
gcloud run jobs execute <job_names.migrate>   --region <region> --wait
```

- `bootstrap` chạy bằng login IAM nằm trong `cloudsqlsuperuser`. Job tạo `ct_owner` và `ct_app_rw` dạng `NOLOGIN`, cấp `ct_owner` cho login của service account `migrate` và `ct_app_rw` cho login của `api`, `worker`, `ingest`.
- `migrate` chạy `migrate up` với `SET ROLE ct_owner`, nên mọi object thuộc `ct_owner`.

API và worker đã kết nối được database từ trước (login IAM và database `ct` có sẵn sau `apply`), nhưng chỉ đọc ghi được bảng sau hai bước này; trước đó worker ghi cảnh báo `job poll failed`, đó là điều bình thường.

## 3. Tenant, đăng nhập, người dùng đầu tiên

Các lệnh quản trị chạy bằng job `migrate` với `args` khác. Chạy với ghi đè cần `run.jobs.runWithOverrides` (Cloud Run Developer, Cloud Run Admin hoặc Cloud Run Jobs Executor With Overrides), nên chỉ người vận hành chạy được; service account của cell không có quyền này.

```sh
gcloud run jobs execute <job_names.migrate> --region <region> --wait \
  --args=bootstrap-tenant,-id,<tenant>,-name,<tên>
```

`--args` tách bằng dấu phẩy. Giá trị có dấu phẩy (ví dụ `-domains a.com,b.com`) cần cú pháp đổi dấu phân cách của gcloud: `--args=^;^configure-sso;-tenant;<tenant>;-domains;a.com,b.com`.

Lần lượt:

1. `bootstrap-tenant -id <tenant> -name <tên>`.
2. Thêm client secret OIDC vào secret có trong `runtime.sso_client_secrets` (output `secrets`):
   ```sh
   printf '%s' '<client-secret>' | gcloud secrets versions add <secret-id> --data-file=-
   ```
   Rồi `configure-sso -tenant <tenant> -issuer <issuer> -client-id <id> -client-secret-ref gcp-sm:projects/<project>/secrets/<secret-id>/versions/latest`. Service account `api` có Secret Manager Secret Accessor trên đúng các secret đó.
3. `bootstrap-admin -tenant <tenant> -email <email>`.
4. Khi cần: `breakglass-issue -tenant <tenant> -email <email> -secret-ref gcp-sm:projects/<project>/secrets/<cell>-breakglass/versions/latest`. Credential được ghi thành version mới của secret, không ra log. Service account `migrate` chỉ thêm được version; người vận hành đọc bằng `gcloud secrets versions access latest --secret <cell>-breakglass`. Mỗi lần cấp, xoá hay dùng break-glass đều kích hoạt cảnh báo `breakglass`. Huỷ version cũ sau khi thu hồi (`gcloud secrets versions destroy`).

Mật khẩu SMTP (khi `notifications.email_transport = "smtp"`) thêm vào secret `notifications.smtp_password_secret` theo cách ở bước 2; service account `worker` đọc secret đó.

## 4. Nguồn dữ liệu

Cell GCP đọc nguồn Google Cloud bằng service account `ingest` (output `service_accounts.ingest`), không qua outbound federation:

1. Khách tạo export FOCUS như `deploy/customer/gcp/README.md`.
2. Một trong hai cách:
   - Cấp thẳng cho service account `ingest` các quyền đọc mà README đó liệt kê cho người đọc dữ liệu (dataset BigQuery của export, job BigQuery, Recommender nếu muốn đọc gợi ý).
   - Hoặc giữ service account đọc dữ liệu riêng của khách (module `deploy/customer/gcp`) và cấp cho service account `ingest` role `roles/iam.serviceAccountTokenCreator` trên service account đó. Khai báo service account này trong nguồn; cell impersonate nó.
3. Kiểm tra kết nối từ giao diện. Nguồn khai báo theo cách khác báo `not_configured` kèm hướng dẫn.

Nguồn AWS và nguồn Azure báo `not_configured`: cell GCP chưa cấp token mà các cloud đó tin cậy.

## 5. Pipeline

- "Lấy dữ liệu mới" và kiểm tra kết nối: worker ghi job `pipeline.execute` vào database, rồi chạy job `ingest` với cấu hình đã lưu (`roles/run.invoker` trên đúng job đó, không ghi đè được). Execution chạy `ingest work -drain` cho tới khi hàng đợi trống.
- Nếu lần chạy lỗi, run vẫn nằm trong hàng đợi. Job `drain` chạy theo `drain_schedule` (mặc định mỗi giờ, UTC) sẽ xử lý nó.
- Lịch theo tenant: job `run-<hash>` chạy `ingest run -tenant <t> -trigger schedule` theo `run_schedule` (UTC). Cloud Scheduler gọi `:run` không ghi đè bằng service account `scheduler`.
- Ingest có volume `/work` trong RAM 8 GiB (`ingest_work_gib`), tính vào 32 GiB memory của job; DuckDB giới hạn 16 GB. Export lớn hơn cần tăng `task_sizes.ingest.memory` cùng `ingest_work_gib`, hoặc dùng ephemeral disk sau khi xin quota.
- Cloud Run có thể dời một job chạy quá 1 giờ sang máy khác khi bảo trì, làm đứt kết nối database. Run khi đó báo lỗi; chạy lại từ giao diện.

Xem log: Logs Explorer, lọc `resource.type="cloud_run_job"` hoặc `cloud_run_revision`, `cloud_run_worker_pool`, với `resource.labels.job_name` (hoặc `service_name`, `worker_pool_name`) bắt đầu bằng tên cell. Log của ứng dụng là JSON trong `jsonPayload`.

## 6. Cảnh báo

| Cảnh báo | Điều kiện |
|---|---|
| `errors` | Có log `level=ERROR` từ API, worker hoặc job trong 5 phút |
| `breakglass` | Có log `alarm=breakglass_used` |
| `job_failed` | Một execution của job thất bại |
| `db_cpu`, `db_disk` | CPU hoặc dung lượng database trên 80% |

Tất cả gửi tới notification channel e-mail của `alarm_emails`.

## 7. Xoay CA của Cloud SQL

Instance dùng CA riêng (`GOOGLE_MANAGED_INTERNAL_CA`). Ứng dụng tin mọi CA mà instance đang có, hiện tại và sắp dùng, nên xoay CA không làm đứt kết nối nếu làm theo thứ tự:

1. `gcloud sql ssl server-ca-certs create --instance <database_instance>` tạo CA sắp dùng.
2. `terraform apply`: biến `*_TLS_CA_PEM` của API, worker và các job chứa cả hai CA; Cloud Run tạo revision mới.
3. `gcloud sql ssl server-ca-certs rotate --instance <database_instance>`.
4. Sau khi CA cũ bị gỡ, `terraform apply` lần nữa để bỏ nó khỏi biến.

Không đổi instance sang CA dùng chung (`GOOGLE_MANAGED_CAS_CA`): khi CA dùng chung cho cả region, kiểm CA không còn đủ để nhận diện instance.

## 8. Kiểm tra sau lần triển khai đầu tiên

- [ ] `bootstrap` và `migrate` thành công; `https://<domain_name>/readyz` trả `200` qua load balancer, chứng chỉ managed ở trạng thái `ACTIVE`.
- [ ] Gọi thẳng URL `run.app` của API bị từ chối (ingress chỉ từ load balancer).
- [ ] Đăng nhập SSO và break-glass được; client secret đọc được từ Secret Manager.
- [ ] Nút "Lấy dữ liệu mới" chạy được job `ingest` bằng `roles/run.invoker`; `gcloud run jobs execute <ingest> --args=...` bằng service account `worker` bị từ chối.
- [ ] Một run đầy đủ ghi lake, mart và kết quả đối soát của nguồn GCP, đọc trực tiếp và qua impersonation.
- [ ] Ghi đè hoặc xoá object trong bucket audit bị từ chối trong thời hạn retention.
- [ ] Cloud Armor trả `429` khi một IP vượt 600 request mỗi phút, và `403` với IP ngoài allow-list (khi có).
- [ ] Cảnh báo `errors` và `breakglass` gửi được e-mail.

Ghi kết quả vào phần điều kiện của ADR-0016.

## 9. Gỡ cell

- `dev` (`allow_destroy = true`, retention policy chưa khoá): `terraform destroy -var-file=env/dev.tfvars`. Object audit còn trong thời hạn retention vẫn chặn việc xoá bucket; dùng `audit_retention_days` ngắn ở `dev`. Subnet chỉ xoá được 1 đến 2 giờ sau khi Cloud Run ngừng dùng nó; nếu `destroy` báo subnet đang được dùng, chờ rồi chạy lại.
- `stg`, `prod`: database, service, worker pool và job có deletion protection, retention policy của bucket audit đã khoá. Policy khoá không rút ngắn hay gỡ được, nên bucket audit chỉ xoá được khi mọi object hết hạn. Login IAM của database có `deletion_policy = ABANDON` vì login giữ role không xoá được qua API.
