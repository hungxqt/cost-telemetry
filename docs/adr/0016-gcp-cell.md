# ADR-0016: Cell dedicated trên Google Cloud

- Trạng thái: Đề xuất
- Ngày: 2026-12-29
- Liên quan: ADR-0003 (job và điều phối), ADR-0008 (bảo mật), ADR-0014 (dữ liệu đa cloud), ADR-0015 (hosting không gắn với một cloud, cell Azure)

## Bối cảnh

ADR-0015 đưa cloud hosting thành thuộc tính của cell (`CT_CLOUD`) và làm bản Azure: pipeline qua hàng đợi `pipeline.execute` rồi start job không ghi đè, `ingest work -drain`, store và secret theo scheme, adapter `unavailable` cho nguồn cell không đọc được. ADR này áp dụng cùng khung cho Google Cloud.

Những gì đã kiểm chứng bằng tài liệu chính thức (tháng 12/2026):

- **Cloud Run.** Service cho API; worker pool (GA từ 14/04/2026) cho tiến trình nền kiểu pull; job cho tác vụ chạy xong rồi dừng. Chạy job qua `POST https://run.googleapis.com/v2/projects/{p}/locations/{l}/jobs/{j}:run`. Ghi đè cấu hình khi chạy cần `run.jobs.runWithOverrides`; role `roles/run.invoker` chỉ có `run.instances.invoke`, `run.jobs.run`, `run.routes.invoke`. Volume trong RAM của job tính vào memory của container; mặc định bằng một nửa tổng memory. Ephemeral disk cho job (GA từ 04/11/2026) có giới hạn 10 GiB mỗi instance và 100 GiB mỗi region trừ khi xin thêm quota. Service công khai nên tắt Invoker IAM check thay vì gán `roles/run.invoker` cho `allUsers`; cách này chạy được cả khi tổ chức bật ràng buộc domain restricted sharing. Nguồn: [thực thi job](https://docs.cloud.google.com/run/docs/execute/jobs), [quyền Cloud Run](https://docs.cloud.google.com/iam/docs/roles-permissions/run), [volume trong RAM](https://docs.cloud.google.com/run/docs/configuring/jobs/in-memory-volume-mounts), [ephemeral disk](https://docs.cloud.google.com/run/docs/configuring/jobs/ephemeral-disk), [truy cập công khai](https://docs.cloud.google.com/run/docs/securing/managing-access), [release notes](https://docs.cloud.google.com/run/docs/release-notes).
- **Cloud SQL for PostgreSQL.** PostgreSQL 18 là bản mặc định. IAM database authentication bật bằng flag `cloudsql.iam_authentication`; login của service account là e-mail bỏ đuôi `.gserviceaccount.com`, mật khẩu là access token. Terraform `google_sql_user` loại `CLOUD_IAM_SERVICE_ACCOUNT` tạo login, và `database_roles` gán `cloudsqlsuperuser`. Với server CA mode `GOOGLE_MANAGED_INTERNAL_CA` (mặc định khi tạo bằng API hoặc Terraform), mỗi instance có CA riêng, nên kiểm CA là đã kiểm danh tính của instance; chứng chỉ server không chứa IP. Nguồn: [phiên bản](https://docs.cloud.google.com/sql/docs/db-versions), [đăng nhập IAM](https://docs.cloud.google.com/sql/docs/postgres/iam-logins), [CA của server](https://docs.cloud.google.com/sql/docs/postgres/authorize-ssl), [`google_sql_user`](https://registry.terraform.io/providers/hashicorp/google/latest/docs/resources/sql_user).
- **Cloud Storage.** Retention policy áp cho mọi object của bucket: không xoá và không thay thế được trước hạn (`403 retentionPolicyNotMet`). Khoá policy là vĩnh viễn: không rút ngắn hay gỡ được, và bucket chỉ xoá được khi mọi object hết hạn. Nguồn: [Bucket Lock](https://docs.cloud.google.com/storage/docs/bucket-lock).
- **Terraform.** Provider `hashicorp/google` bản 8.12.0 (11/2026), có `google_cloud_run_v2_worker_pool`.

## Quyết định

1. **Phạm vi như ADR-0015:** cell dedicated (một tenant), `CT_CLOUD=gcp` bắt buộc `CT_CELL_DEDICATED=true`, không outbound federation, không trợ lý AI, không EventBridge, e-mail qua SMTP.
2. **Dịch vụ:**

   | Vai trò | GCP |
   |---|---|
   | API | Cloud Run service, ingress chỉ từ load balancer, tắt Invoker IAM check |
   | Worker | Cloud Run worker pool, 1 instance |
   | Pipeline, migrate, bootstrap | Cloud Run jobs; lịch chạy bằng Cloud Scheduler gọi `:run` không ghi đè |
   | Database | Cloud SQL for PostgreSQL 18, private IP, `ENCRYPTED_ONLY`, CA riêng của instance, IAM database authentication |
   | Lake | Bucket, uniform access, chặn public |
   | Archive audit | Bucket có retention policy, khoá ngoài `dev` |
   | Secret | Secret Manager, quyền theo từng secret |
   | Cổng vào | Global external HTTPS load balancer, chứng chỉ Google-managed, Cloud Armor (OWASP, rate limit, allow-list tuỳ chọn) |
   | Danh tính | Một service account cho mỗi vai trò, cộng một cho Cloud Scheduler |

3. **Code** (REST, không thêm Google Cloud SDK, như ADR-0015):
   - `gcpid`: token của service account từ metadata server, cache theo scope.
   - `blob`: scheme `gs://<bucket>/<prefix>` qua JSON API.
   - `secretref`: `gcp-sm:projects/<p>/secrets/<tên>/versions/<n|latest>`; ghi version mới cho break-glass.
   - `db`: `CT_DATABASE_AUTH=cloudsql_iam` (token scope `sqlservice.login`); `<prefix>_ROLE` chạy `SET ROLE` sau khi kết nối; `<prefix>_TLS_CA=pem` kiểm chuỗi chứng chỉ theo CA của instance (verify-ca). Không kiểm tên host vì chứng chỉ không chứa private IP mà cell kết nối tới; CA riêng của instance thay cho bước đó.
   - `pipeline`: `QueueStarter` dùng chung, `CloudRunJob` khởi động job không ghi đè (`CT_PIPELINE_STARTER=cloudrun`).
   - `migrate bootstrap-roles -iam-owner-logins ... -iam-app-logins ...`.
4. **Role database.** Cloud SQL tạo login cho từng service account. Bootstrap (login trong `cloudsqlsuperuser`) tạo `ct_owner` và `ct_app_rw` dạng `NOLOGIN`, cấp `ct_owner` cho login của migrate và `ct_app_rw` cho login của api, worker, ingest. Migrate chạy với `CT_MIGRATION_DATABASE_ROLE=ct_owner`, nên mọi object thuộc `ct_owner` như trên AWS.
5. **Quyền khởi động job.** Worker có `roles/run.invoker` trên đúng job ingest: start được với cấu hình đã lưu, không ghi đè được image hay command.
6. **Bộ nhớ tạm của ingest.** Job ingest mặc định 8 vCPU, 32 GiB, volume `/work` trong RAM 8 GiB, `CT_DUCKDB_MEMORY_LIMIT=16GB`. Ephemeral disk lớn hơn cần xin quota, nên không bật mặc định.
7. **Nguồn dữ liệu.** Nguồn GCP được đọc bằng service account ingest: trực tiếp (khách cấp quyền BigQuery cho service account đó), hoặc impersonate service account của nguồn khi có (khách cấp `roles/iam.serviceAccountTokenCreator`). Nguồn như vậy để trống `wif_provider`; migration `00012` cho phép giá trị rỗng, và cell trên AWS báo nguồn thiếu `wif_provider` là `not_configured`. Nguồn AWS và Azure báo `not_configured`.
8. **IaC.** Module `infra/modules/cell-gcp` và stack `infra/stacks/cell-gcp` (google 8.x), test bằng mock provider.

## Hệ quả

- Hai bản cài đặt ngoài AWS dùng chung `QueueStarter`, `ingest work -drain` và adapter `unavailable`.
- Direct VPC egress của Cloud Run có thể cần một phút hoặc hơn sau khi instance khởi động mới chuyển được traffic. Với `cloudsql_iam`, kết nối database đầu tiên thử lại trong 2 phút, và startup probe của API cho phép 3 phút. Nguồn: [Direct VPC egress](https://docs.cloud.google.com/run/docs/configuring/vpc-direct-vpc).
- Cloud Run có thể dời job chạy quá 1 giờ sang máy khác khi bảo trì, làm đứt kết nối. Run khi đó thất bại và được chạy lại từ giao diện; pipeline chưa tự tiếp tục sau sự kiện này.
- Ứng dụng tin mọi CA hiện có của instance (data source `google_sql_ca_certs`), nên xoay CA theo thứ tự trong runbook không làm đứt kết nối.
- Kết nối database được mã hoá và kiểm theo CA riêng của instance. Nếu khách đổi instance sang CA dùng chung (`GOOGLE_MANAGED_CAS_CA`), kiểm CA không còn đủ để nhận diện instance; module cố định `GOOGLE_MANAGED_INTERNAL_CA`.
- Export lớn hơn khả năng của volume `/work` 8 GiB cần tăng memory của job hoặc dùng ephemeral disk sau khi xin quota.
- Không có tài khoản GCP để chạy thật: REST client được test bằng server giả lập theo tài liệu, IaC bằng mock provider. Runbook có danh sách kiểm tra sau lần triển khai đầu tiên.

## Điều kiện để chuyển sang "Chấp nhận"

ADR chuyển sang "Chấp nhận" khi các điểm sau được xác nhận trên project GCP của khách đầu tiên:

1. `terraform apply` của `infra/stacks/cell-gcp` chạy xong trên project trống; chứng chỉ managed được cấp sau khi bản ghi DNS trỏ về load balancer.
2. Job `bootstrap` cấp được role; `migrate up` chạy với `SET ROLE ct_owner`; API và worker kết nối bằng token IAM và kiểm CA của instance.
3. Worker khởi động được job ingest với `roles/run.invoker`; một run đầy đủ ghi lake, mart và kết quả đối soát.
4. Object trong bucket audit không xoá và không thay được trước hạn retention.
5. Nguồn GCP FOCUS đọc được bằng service account ingest, trực tiếp và qua impersonation.

## Phương án đã cân nhắc

| Phương án | Ưu | Nhược | Lý do không chọn |
|---|---|---|---|
| Worker là Cloud Run service với min-instances 1 | Quen thuộc | Phải có cổng HTTP; tính phí theo service | Worker pool đã GA và dành cho tiến trình kiểu pull |
| Cloud SQL Auth Proxy hoặc Go connector | Kiểm tên instance | Thêm sidecar hoặc dependency `cloud.google.com/go` | Verify-ca cùng private IP đủ cho cell dedicated |
| Khách tự dựng load balancer | Ít tài nguyên trong module | Cell không tự đủ; WAF phụ thuộc khách | GCP có sẵn HTTPS LB và Cloud Armor; vẫn có `edge = external_lb` |
| Filestore cho `/work` | Dung lượng lớn | Chi phí cố định cao, cần NFS trong VPC | Chưa cần cho quy mô cell dedicated |

## Bổ sung bởi ADR-0017

Cell trên Google Cloud hỗ trợ Optimization Playbooks tới chế độ `assisted` (biến `remediation_mode` của module `cell-gcp`: `off` hoặc `assisted`). Service account ingest là danh tính duy nhất đọc dữ liệu của khách; cho nó impersonate một account kích hoạt sẽ gộp hai quyền vào một tiến trình, nên `managed` bị từ chối ở cấu hình và ở Terraform.
