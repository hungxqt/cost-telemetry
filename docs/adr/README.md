# Architecture Decision Records

Mỗi quyết định kiến trúc là một file `NNNN-<tên>.md`, viết theo [mẫu](template.md).

**Trạng thái:**
- **Đề xuất:** chờ review.
- **Chấp nhận:** đang áp dụng.
- **Thay thế bởi NNNN:** đã có quyết định mới thay thế.
- **Bỏ:** không áp dụng nữa.

Dòng trạng thái của từng ADR ghi các quyết định D1–D12 liên quan. ADR-0005 (tìm kiếm) còn ở trạng thái Đề xuất vì phần hỏi đáp hiện chỉ dùng số liệu có cấu trúc.

| ADR | Quyết định | Trạng thái |
|---|---|---|
| [0001](0001-cell-based-multi-tenancy.md) | Single-tenant first, multi-tenant ready, triển khai theo cell; RLS từ đầu | **Chấp nhận** (mô hình triển khai chốt qua D2) |
| [0002](0002-stateless-api-precomputed-marts.md) | API không giữ trạng thái; màn hình đọc mart tính sẵn | **Chấp nhận** |
| [0003](0003-async-jobs-and-orchestration.md) | Job bất đồng bộ trên PostgreSQL; điều phối pipeline bằng Step Functions | **Chấp nhận** (2026-12-25) |
| [0004](0004-ingest-and-lake-format.md) | Ingestion bằng Go, transformation bằng SQL trên DuckDB, lake Parquet + manifest | **Chấp nhận** (D11, 2026-12-25: DuckDB nhúng) |
| [0005](0005-search-in-postgres.md) | Hybrid search bằng PostgreSQL full-text + pgvector | Đề xuất (chờ spike chất lượng) |
| [0006](0006-llm-access.md) | AI agent viết bằng Go trên Bedrock Converse, chính sách Region theo deployment | **Chấp nhận** (D1, D2, D3) |
| [0007](0007-frontend-static-spa.md) | Frontend là SPA tĩnh, do API phục vụ | **Chấp nhận** |
| [0008](0008-security-baseline.md) | Baseline bảo mật | **Chấp nhận** |
| [0009](0009-language-and-runtime.md) | Go là ngôn ngữ backend duy nhất | **Chấp nhận** |
| [0010](0010-iac-and-delivery.md) | Terraform theo module cell; GitHub Actions với OIDC; promote cùng digest | **Chấp nhận** (nền tảng chốt qua D7) |
| [0011](0011-financial-numbers.md) | Số tài chính dùng decimal chính xác và PostgreSQL NUMERIC | **Chấp nhận** |
| [0012](0012-repository-structure.md) | Cấu trúc monorepo và công cụ phát triển | **Chấp nhận** |
| [0013](0013-reports-chargeback-tickets.md) | Báo cáo, khoá kỳ chargeback và ticket | **Chấp nhận** (D12) |
| [0014](0014-multi-cloud-data-providers.md) | Dữ liệu chi phí AWS, Azure, Google Cloud qua export FOCUS; hosting vẫn trên AWS; danh tính không khoá; chính sách dữ liệu theo tenant | Đề xuất |
| [0015](0015-cloud-neutral-hosting-azure-cell.md) | Hosting là thuộc tính của cell (`CT_CLOUD`); cell dedicated trên Azure bằng Container Apps, PostgreSQL Flexible Server với Entra, Blob và Key Vault; không thêm Azure SDK | Đề xuất |
| [0016](0016-gcp-cell.md) | Cell dedicated trên Google Cloud: Cloud Run service, worker pool và job, Cloud SQL đăng nhập bằng IAM, Cloud Storage, Secret Manager, HTTPS load balancer với Cloud Armor; không thêm Google Cloud SDK | Đề xuất |
| [0017](0017-optimization-playbooks.md) | Optimization Playbooks: ba chế độ Read-only (mặc định), Assisted và Managed; Action, Playbook và Execution là ba đối tượng; phê duyệt gắn với mã băm của plan; cell không bao giờ giữ role thay đổi tài nguyên của khách, chỉ kích hoạt automation do khách sở hữu qua role remediation riêng. Thay thế một phần ADR-0008 (mục "Account khách") | Đề xuất |
