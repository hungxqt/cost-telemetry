# Optimization Playbooks: thiết kế chi tiết

Quyết định kiến trúc: [ADR-0017](../adr/0017-optimization-playbooks.md). Tài liệu liên quan: [danh mục playbook](catalog.md), [threat model](threat-model.md), [kế hoạch triển khai](implementation-plan.md), [mô hình vận hành và trách nhiệm](operating-model.md), [runbook](../runbooks/optimization-playbooks.md).

Thuật ngữ:

| Thuật ngữ | Nghĩa |
|---|---|
| Playbook | Định nghĩa có phiên bản của một cách thực hiện một loại đề xuất tối ưu |
| Plan | Một playbook đã gắn với một action: tài nguyên đích, tham số, trạng thái tài nguyên lúc kiểm tra, nội dung thay đổi |
| Execution | Một lần thực thi một plan, thủ công hoặc managed |
| Inspection | Đọc trạng thái thật của tài nguyên bằng quyền chỉ đọc |
| Trigger role | Role trong account khách mà cell assume để bắt đầu automation; không có quyền thay đổi tài nguyên |
| Role thực thi | Role của khách mà automation dùng để thay đổi tài nguyên |

"Runbook" trong repo này là tài liệu vận hành ở `docs/runbooks/`. Tính năng dùng từ "playbook" để không trùng.

## 1. Mục tiêu và phạm vi

- **P0, Assisted Remediation:** sinh playbook từ finding, action và trạng thái thật của tài nguyên; kiểm điều kiện, tác động, rủi ro, chi phí phát sinh và khả năng khôi phục; gắn vào maker-checker, ticket, checklist, `change_ref` và follow-up hiện có; xem trước, xuất, bàn giao; xác minh sau khi khách tự làm. Hạ tầng khách vẫn chỉ đọc.
- **P1, Managed Remediation:** kích hoạt AWS Systems Manager Automation do khách sở hữu, trong phạm vi khách khai báo, sau khi đủ phê duyệt và chính sách.
- **P2:** playbook do khách định nghĩa; executor và inspector cho Azure và Google Cloud; gợi ý thay đổi IaC trong bản bàn giao.

Ngoài phạm vi: cell assume role có quyền ghi; tự động xoá dữ liệu; tự động mua cam kết; AI kích hoạt hoặc duyệt.

## 2. Kiến trúc tổng thể

```mermaid
flowchart LR
  subgraph CELL["Cell (không đổi số service)"]
    API["cmd/api<br/>plan, phê duyệt, chính sách,<br/>yêu cầu execution"]
    WK["cmd/worker<br/>job playbook.* -> khởi động task;<br/>sweep, hết hạn phê duyệt"]
    SF["Step Functions<br/>mode = playbook"]
    ING["cmd/ingest playbook<br/>inspect, verify (role ingest)"]
    REM["cmd/ingest playbook<br/>execute, reconcile (role remediation)"]
    PG[("PostgreSQL<br/>action_plans, executions,<br/>execution_policies, playbooks,<br/>remediation_connections")]
  end
  subgraph CUST["Account của khách"]
    RR["Role chỉ đọc<br/>ct-cost-read-telemetry"]
    TR["Trigger role<br/>ct-remediation-trigger"]
    DOC["Automation document<br/>(phiên bản đã ghim)"]
    ER["Role thực thi<br/>tin ssm.amazonaws.com"]
    RES["Tài nguyên<br/>EBS, EC2"]
    KS["SSM parameter<br/>kill switch"]
  end
  API --> PG
  WK --> PG
  WK -->|StartExecution| SF
  SF -->|RunTask| ING
  SF -->|"RunTask, TaskRoleArn = remediation"| REM
  ING --> PG
  REM --> PG
  ING -->|"AssumeRole + ExternalId<br/>Describe*"| RR
  REM -->|"AssumeRole + ExternalId"| RR
  REM -->|"AssumeRole + ExternalId"| TR
  TR -->|"StartAutomationExecution<br/>GetAutomationExecution"| DOC
  DOC -->|đọc| KS
  DOC -->|assume| ER
  ER -->|"ModifyVolume, StopInstances,<br/>CreateSnapshot"| RES
  RR -.->|đọc| RES
```

Nguyên tắc:

1. Không thêm service, hàng đợi hay workflow engine. Tính năng dùng `ct.jobs`, outbox, maker-checker, audit chain và state machine hiện có.
2. `cmd/api` và `cmd/worker` không bao giờ gọi vào account khách. Chỉ `cmd/ingest` làm việc đó, như hiện nay.
3. Logic nằm ở Go. State machine chỉ chọn lệnh và role.
4. Mọi thứ mới đều tắt mặc định, ở cả deployment và tenant.

### 2.1 Thành phần

| Thành phần | Package | Vai trò |
|---|---|---|
| Mô hình và thư viện | `internal/playbook` | Định nghĩa playbook, thư viện tích hợp sẵn, facts, check, dựng plan, `plan_hash`, chính sách và hàm đánh giá, state machine của execution, dựng bản bàn giao. Không gọi database hay cloud |
| Dịch vụ | `internal/remediation` | Plan, execution, chính sách, kill switch, connection, playbook của khách; engine chạy trong `cmd/ingest`; handler job của worker. `internal/optimize` gọi vào đây qua một interface nhỏ (`PlanGate`) ở ba điểm: gửi duyệt, quyết định duyệt, ghi kết quả. `internal/ticket` lấy checklist qua interface tương tự |
| AWS | `internal/provider/aws` | `Inspector` (EC2, Auto Scaling, ELB, RDS) và `Executor` (Systems Manager Automation) |
| Azure, Google Cloud | `internal/provider/azure`, `internal/provider/gcp` | `Inspector` cho VM và `Executor` (Azure Automation, Workflows) |
| HTTP | `internal/httpapi/remediation.go` | Route và ánh xạ lỗi |
| Điều phối | `internal/pipeline` | `StartPlaybook` cho Step Functions và hàng đợi của cell Azure, Google Cloud |
| Giao diện | `web/src/pages/OptimizationPage.tsx`, `RemediationPanels.tsx` | Xem plan, bàn giao, execution, chính sách, connection |
| IaC | `infra/modules/cell/remediation.tf`, `deploy/customer/remediation/*` | Role remediation, nhánh state machine; template phía khách |

### 2.2 Ranh giới tin cậy

```mermaid
flowchart TB
  subgraph B1["Biên 1: người dùng tenant (RBAC, maker-checker)"]
    U1["Analyst: tạo plan, gửi duyệt"]
    U2["Approver: duyệt hành động và chính sách"]
    U3["Operations: yêu cầu execution, ghi kết quả"]
    U4["Tenant admin: chính sách, connection, playbook của khách"]
  end
  subgraph B2["Biên 2: cell (do nhà cung cấp hoặc khách vận hành)"]
    C1["API, worker: không có quyền vào account khách"]
    C2["Task ingest: quyền đọc"]
    C3["Task remediation: quyền đọc + quyền bắt đầu automation"]
  end
  subgraph B3["Biên 3: account của khách (khách kiểm soát hoàn toàn)"]
    K1["Trigger role: danh sách document và phiên bản"]
    K2["Document: kiểm tham số, tag chấp thuận, trạng thái, kill switch, aws:approve"]
    K3["Role thực thi: action, tag, Region"]
    K4["CloudTrail, EventBridge, SCP"]
  end
  B1 --> B2 --> B3
```

- Biên 1 chống người dùng làm sai hoặc lạm quyền. Kiểm soát: RBAC, tách nhiệm vụ, phê duyệt gắn mã băm, chính sách thực thi.
- Biên 2 chống lỗi phần mềm và lỗ hổng ở một thành phần. Kiểm soát: tách role, engine kiểm lại mọi điều kiện ngay trước khi chạy, idempotency, audit.
- Biên 3 là ranh giới cuối. Nó đứng vững cả khi cell bị chiếm hoàn toàn, vì mọi kiểm soát ở đó do khách cấu hình và AWS cưỡng chế. Phân tích ở [threat-model.md](threat-model.md).

## 3. Mô hình miền

```mermaid
erDiagram
  FINDING ||--o{ ACTION : "có"
  ACTION ||--o{ ACTION_PLAN : "có các plan (bất biến)"
  ACTION }o--o| ACTION_PLAN : "plan hiện tại"
  ACTION_PLAN }o--|| PLAYBOOK : "id@version, mã băm"
  ACTION ||--o{ EXECUTION : "nhiều lần thực thi"
  ACTION_PLAN ||--o{ EXECUTION : "thực thi đúng plan này"
  EXECUTION }o--o| REMEDIATION_CONNECTION : "managed"
  EXECUTION }o--o| EXECUTION : "rollback của"
  ACTION }o--o| APPROVAL_REQUEST : "maker-checker"
  ACTION ||--o| TICKET : "ticket vận hành"
  EXECUTION_POLICY }o--o| APPROVAL_REQUEST : "khi liên quan managed"
```

### 3.1 Playbook

Một định nghĩa (`playbook.Definition`) gồm:

| Trường | Nội dung |
|---|---|
| `id`, `version` | `aws.ebs.gp2-to-gp3`, số nguyên tăng dần. Playbook của khách có tiền tố `custom.` |
| `provider`, `applies_to` | Provider; các cặp (loại tài nguyên, loại hành động) của finding |
| `title`, `summary` | Song ngữ `vi`, `en` |
| `risk` | `low`, `medium`, `high` |
| `reversibility` | `automatic` (có automation rollback), `manual` (khôi phục bằng tay theo hướng dẫn), `compensating` (không về đúng trạng thái cũ; chỉ có hành động bù), `irreversible` |
| `rollback_immediate` | `false` khi rollback phải chờ, ví dụ sửa volume |
| `dry_run` | `none`, `permission_check` (dry-run của provider chỉ kiểm quyền), `provider` (provider mô phỏng được thay đổi). Kiểm điều kiện của sản phẩm luôn được gọi là "kiểm tra trước khi chạy", không gọi là dry-run |
| `downtime` | `none`, `restart`, `outage` |
| `parameters` | Tên, kiểu (`string`, `integer`, `enum`), bắt buộc, mẫu hoặc khoảng giá trị, mặc định, nguồn (`derived`, `input`) |
| `attestations` | Các điều người đề xuất phải xác nhận, vì hệ thống không tự kiểm được (ví dụ: không phải máy standby hoặc DR) |
| `checks` | Danh sách check tích hợp sẵn và mức chặn: `block` hoặc `warn` |
| `steps`, `rollback_steps`, `verify_steps` | Các bước thủ công có placeholder `{{tên}}` |
| `change` | Thuộc tính của trạng thái trước và sau |
| `verification` | Giá trị mong đợi sau thay đổi; bộ lọc chi phí cho follow-up (dịch vụ, mẫu `usage_type` trước và sau, mẫu chi phí phát sinh) |
| `automation` | Cơ chế, tên automation, ánh xạ tham số; phần `rollback` tương tự. Thiếu trường này là playbook chỉ assisted |
| `iac_hints` | Ánh xạ thay đổi sang thuộc tính Terraform và CloudFormation |

Mã băm nội dung (`content_hash`) là SHA-256 của JSON chuẩn hoá. Sửa bất kỳ trường nào của một playbook tích hợp sẵn mà không tăng `version` làm test thất bại (bảng mã băm vàng trong test).

Playbook tích hợp sẵn có thêm hàm Go để suy ra tham số (ví dụ IOPS của `gp3` từ kích thước volume). Playbook của khách chỉ có khai báo: không có code, không có biểu thức, placeholder chỉ thay bằng tham số đã khai báo và các trường của tài nguyên đích.

### 3.2 Facts

`Inspector` trả về một cấu trúc trung tính:

```go
type Facts struct {
    Exists       bool
    Provider     string
    AccountID    string
    Region       string
    ResourceType string
    ResourceID   string
    State        string            // trạng thái theo provider: in-use, running...
    Tags         map[string]string
    Attrs        map[string]string // volume.type, volume.size_gib, instance.type...
    Relations    []Relation        // auto_scaling_group, target_group, cluster, iac_stack, attached_instance...
    Unknown      []string          // phần không đọc được (thiếu quyền, vượt giới hạn)
    ObservedAt   time.Time
}
```

Check, tham số suy ra, nội dung thay đổi và xác minh đều tính từ `Facts`. Vì vậy thêm một cloud là viết một `Inspector`, không sửa nghiệp vụ.

### 3.3 Plan

- Tạo bởi người có `actions:propose` khi action ở `proposed` hoặc `approved`. Tạo plan mới cho action đã duyệt đưa action về `proposed` và xoá phê duyệt.
- Không tạo được khi action đang `pending_approval`: yêu cầu duyệt phải được quyết định trước.
- Trạng thái: `inspecting` → `ready` | `blocked` | `failed`; plan cũ thành `superseded`.
- `blocked` nghĩa là có check mức chặn thất bại. Plan `blocked` không gửi duyệt được.
- Một plan nhắm đúng **một** tài nguyên. Đây là giới hạn phạm vi ảnh hưởng của một execution.
- Plan lưu bản dựng sẵn của các bước, nên xem lại được đúng nội dung đã duyệt kể cả khi thư viện đã lên phiên bản mới.

`plan_hash` = SHA-256 của JSON chuẩn hoá (khoá sắp xếp) gồm: `playbook_id`, `playbook_version`, `playbook_hash`, `provider`, `account_id`, `region`, `resource_type`, `resource_id`, `parameters`, `attestations`, `change`. Kết quả check và facts thô không nằm trong mã băm: chúng là bằng chứng, không phải nội dung được duyệt.

### 3.4 Execution

| Trường | Nghĩa |
|---|---|
| `kind` | `apply` hoặc `rollback` |
| `mode` | `manual` (khách tự làm, vận hành ghi nhận) hoặc `managed` |
| `attempt` | Số thứ tự trong cùng plan và kind |
| `status` | Mục 5.2 |
| `verification` | `none`, `pending`, `passed`, `failed`, `unavailable` |
| `client_token` | Bằng `execution_id`; khoá idempotency gửi cho provider |
| `external_id` | ID automation phía provider |
| `evidence` | Facts trước và sau, tham số đã gửi, đầu ra của automation, lý do bị chặn |
| `change_ref` | Mã change ticket của khách |

## 4. Database

Migration `00013` (P0), `00014` (P1), `00015` (P2). Mọi bảng có `tenant_id`, RLS bật và ép, theo mẫu hiện có. `migrate up` từ chối hoàn tất nếu thiếu RLS.

### 4.1 `00013_playbook_plans.sql`

```sql
CREATE TABLE ct.action_plans (
    tenant_id        text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    plan_id          uuid        NOT NULL DEFAULT gen_random_uuid(),
    action_id        uuid        NOT NULL,
    seq              integer     NOT NULL CHECK (seq >= 1),
    playbook_id      text        NOT NULL CHECK (playbook_id ~ '^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*){1,4}$'),
    playbook_version integer     NOT NULL CHECK (playbook_version >= 1),
    playbook_hash    text        NOT NULL CHECK (playbook_hash ~ '^[0-9a-f]{64}$'),
    playbook_origin  text        NOT NULL CHECK (playbook_origin IN ('builtin', 'custom')),
    provider         text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    account_id       text        NOT NULL,
    region           text        NOT NULL,
    resource_type    text        NOT NULL,
    resource_id      text        NOT NULL,
    resource_key     text        NOT NULL,
    parameters       jsonb       NOT NULL DEFAULT '{}',
    attestations     jsonb       NOT NULL DEFAULT '[]',
    change           jsonb       NOT NULL DEFAULT '{}',
    facts            jsonb       NOT NULL DEFAULT '{}',
    checks           jsonb       NOT NULL DEFAULT '[]',
    rendered         jsonb       NOT NULL DEFAULT '{}',
    savings          jsonb       NOT NULL DEFAULT '{}',
    risk             text        NOT NULL CHECK (risk IN ('low', 'medium', 'high')),
    reversibility    text        NOT NULL CHECK (reversibility IN ('automatic', 'manual', 'compensating', 'irreversible')),
    status           text        NOT NULL DEFAULT 'inspecting'
                                 CHECK (status IN ('inspecting', 'ready', 'blocked', 'failed', 'superseded')),
    plan_hash        text        CHECK (plan_hash ~ '^[0-9a-f]{64}$'),
    error            text        CHECK (length(error) <= 1000),
    inspected_at     timestamptz,
    created_by       uuid        NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plan_id),
    UNIQUE (tenant_id, action_id, seq),
    FOREIGN KEY (tenant_id, action_id) REFERENCES ct.actions (tenant_id, action_id) ON DELETE CASCADE,
    CHECK ((status IN ('ready', 'blocked')) = (plan_hash IS NOT NULL) OR status = 'superseded')
);

ALTER TABLE ct.actions
    ADD COLUMN plan_id            uuid,
    ADD COLUMN approved_plan_hash text CHECK (approved_plan_hash ~ '^[0-9a-f]{64}$'),
    ADD COLUMN approved_until     timestamptz,
    ADD CONSTRAINT actions_plan_fk FOREIGN KEY (tenant_id, plan_id) REFERENCES ct.action_plans (tenant_id, plan_id);

CREATE TABLE ct.executions (
    tenant_id       text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    execution_id    uuid        NOT NULL DEFAULT gen_random_uuid(),
    action_id       uuid        NOT NULL,
    plan_id         uuid        NOT NULL,
    plan_hash       text        NOT NULL CHECK (plan_hash ~ '^[0-9a-f]{64}$'),
    kind            text        NOT NULL CHECK (kind IN ('apply', 'rollback')),
    mode            text        NOT NULL CHECK (mode IN ('manual', 'managed')),
    attempt         integer     NOT NULL CHECK (attempt >= 1),
    status          text        NOT NULL CHECK (status IN ('pending', 'prechecking', 'starting', 'running', 'succeeded',
                                                           'failed', 'blocked', 'timed_out', 'cancelled', 'unknown')),
    verification    text        NOT NULL DEFAULT 'none' CHECK (verification IN ('none', 'pending', 'passed', 'failed', 'unavailable')),
    resource_key    text        NOT NULL,
    connection_id   uuid,
    mechanism       text        NOT NULL DEFAULT '' CHECK (mechanism IN ('', 'aws_ssm_automation', 'azure_automation_runbook', 'gcp_workflow')),
    client_token    uuid        NOT NULL,
    external_id     text        CHECK (length(external_id) <= 512),
    parent_id       uuid,
    change_ref      text        CHECK (length(change_ref) <= 200),
    requested_by    uuid        NOT NULL,
    requested_at    timestamptz NOT NULL DEFAULT now(),
    started_at      timestamptz,
    finished_at     timestamptz,
    heartbeat_at    timestamptz,
    next_check_at   timestamptz,
    checks          integer     NOT NULL DEFAULT 0,
    cancel_requested boolean    NOT NULL DEFAULT false,
    status_reason   text        CHECK (length(status_reason) <= 1000),
    evidence        jsonb       NOT NULL DEFAULT '{}',
    resolved_by     uuid,
    PRIMARY KEY (tenant_id, execution_id),
    UNIQUE (tenant_id, plan_id, kind, attempt),
    UNIQUE (tenant_id, client_token),
    FOREIGN KEY (tenant_id, action_id) REFERENCES ct.actions (tenant_id, action_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, plan_id) REFERENCES ct.action_plans (tenant_id, plan_id),
    FOREIGN KEY (tenant_id, parent_id) REFERENCES ct.executions (tenant_id, execution_id),
    CHECK ((mode = 'managed') = (mechanism <> ''))
);
-- Khoá tài nguyên: mỗi tài nguyên chỉ có một execution managed đang chạy.
-- Execution `unknown` vẫn giữ khoá cho tới khi có người giải quyết.
CREATE UNIQUE INDEX executions_resource_lock ON ct.executions (tenant_id, resource_key)
    WHERE mode = 'managed' AND status IN ('pending', 'prechecking', 'starting', 'running', 'unknown');
CREATE INDEX executions_active ON ct.executions (tenant_id, next_check_at)
    WHERE status IN ('pending', 'prechecking', 'starting', 'running');
CREATE INDEX executions_action ON ct.executions (tenant_id, action_id, requested_at DESC);
```

- `ct.ticket_events.kind` nhận thêm `execution`.
- Quyền: `ct.action_plans` và `ct.executions` cho `ct_app_rw` `SELECT, INSERT, UPDATE`, không `DELETE`.

### 4.2 `00014_managed_remediation.sql`

```sql
CREATE TABLE ct.execution_policies (
    tenant_id           text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    version             integer     NOT NULL CHECK (version >= 1),
    policy              jsonb       NOT NULL,
    mode                text        NOT NULL CHECK (mode IN ('read_only', 'assisted', 'managed')),
    status              text        NOT NULL CHECK (status IN ('pending', 'active', 'superseded', 'rejected')),
    reason              text        NOT NULL CHECK (length(reason) BETWEEN 3 AND 1000),
    created_by          uuid        NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    approval_request_id uuid,
    activated_at        timestamptz,
    PRIMARY KEY (tenant_id, version)
);
CREATE UNIQUE INDEX execution_policies_one_active ON ct.execution_policies (tenant_id) WHERE status = 'active';
CREATE UNIQUE INDEX execution_policies_one_pending ON ct.execution_policies (tenant_id) WHERE status = 'pending';

CREATE TABLE ct.remediation_connections (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    connection_id uuid        NOT NULL DEFAULT gen_random_uuid(),
    provider      text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    account_id    text        NOT NULL CHECK (length(account_id) BETWEEN 1 AND 256),
    source_id     text        NOT NULL,
    mechanism     text        NOT NULL CHECK (mechanism IN ('aws_ssm_automation', 'azure_automation_runbook', 'gcp_workflow')),
    regions       text[]      NOT NULL DEFAULT '{}',
    external_id   text        CHECK (external_id ~ '^[A-Za-z0-9+=,.@:/-]{32,128}$'),
    config        jsonb       NOT NULL DEFAULT '{}',
    enabled       boolean     NOT NULL DEFAULT true,
    created_by    uuid        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, connection_id),
    UNIQUE (tenant_id, provider, account_id),
    FOREIGN KEY (tenant_id, source_id, provider) REFERENCES ct.data_sources (tenant_id, source_id, provider) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, connection_id) REFERENCES ct.remediation_connections (tenant_id, connection_id)
);
ALTER TABLE ct.executions ADD CONSTRAINT executions_connection_fk
    FOREIGN KEY (tenant_id, connection_id) REFERENCES ct.remediation_connections (tenant_id, connection_id);
```

- `approval_requests.kind` nhận thêm `execution_policy`.
- `config` theo cơ chế:
  - AWS: `trigger_role_name`, `document_versions` (tên document → phiên bản).
  - Azure: `resource_group`, `automation_account`, `client_id` (danh tính riêng cho việc kích hoạt).
  - Google Cloud: `location`, `service_account` (để impersonate).
- Kill switch của tenant nằm trong `ct.tenant_settings`, khoá `remediation.kill_switch`.

### 4.3 `00015_custom_playbooks.sql`

```sql
CREATE TABLE ct.playbooks (
    tenant_id    text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    playbook_id  text        NOT NULL CHECK (playbook_id ~ '^custom(\.[a-z0-9][a-z0-9-]*){1,4}$'),
    version      integer     NOT NULL CHECK (version >= 1),
    definition   jsonb       NOT NULL,
    content_hash text        NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    status       text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),
    created_by   uuid        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, playbook_id, version)
);

CREATE TABLE ct.playbook_mappings (
    tenant_id     text        NOT NULL DEFAULT ct.current_tenant_id() REFERENCES ct.tenants (tenant_id),
    provider      text        NOT NULL CHECK (provider IN ('aws', 'azure', 'gcp')),
    resource_type text        NOT NULL CHECK (length(resource_type) BETWEEN 1 AND 100),
    action_type   text        NOT NULL CHECK (length(action_type) BETWEEN 1 AND 64),
    playbook_id   text        NOT NULL,
    defaults      jsonb       NOT NULL DEFAULT '{}',
    updated_by    uuid        NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, provider, resource_type, action_type)
);
```

- `ct.playbooks`: `SELECT, INSERT, UPDATE`; cột `definition` và `content_hash` không đổi sau khi tạo (trigger chặn).
- `ct.playbook_mappings`: `SELECT, INSERT, UPDATE, DELETE`.

### 4.4 Tương thích ngược

- Mọi cột mới của `actions` cho phép `NULL`. Action cũ không có plan và hoạt động như trước.
- Mọi migration chỉ thêm (expand). `Down` xoá bảng và cột mới, trả lại ràng buộc cũ.
- Binary cũ chạy với schema mới: không đọc cột mới. Binary mới chạy với `CT_REMEDIATION_MODE=off`: không ghi bảng mới.

## 5. State machine

### 5.1 Plan

```mermaid
stateDiagram-v2
  [*] --> inspecting: tạo plan, job playbook.inspect
  inspecting --> ready: mọi check chặn đều qua
  inspecting --> blocked: có check chặn thất bại
  inspecting --> failed: không đọc được tài nguyên
  ready --> superseded: tạo plan mới
  blocked --> superseded: tạo plan mới
  failed --> superseded: tạo plan mới
  superseded --> [*]
```

Plan `inspecting` quá 30 phút bị job sweep chuyển `failed`.

### 5.2 Execution

```mermaid
stateDiagram-v2
  [*] --> pending: yêu cầu (managed)
  [*] --> succeeded: ghi nhận thủ công (manual)
  pending --> prechecking: engine nhận
  pending --> cancelled: huỷ trước khi chạy
  prechecking --> blocked: chính sách, phê duyệt, kill switch,\nhoặc tài nguyên đã đổi
  prechecking --> starting: ghi ý định, client_token
  starting --> running: provider trả ID
  starting --> unknown: không xác định được sau khi tra cứu và thử lại
  starting --> failed: provider từ chối
  running --> succeeded: automation Success
  running --> failed: automation Failed
  running --> timed_out: quá hạn, đã gửi lệnh dừng
  running --> cancelled: người dùng huỷ, provider xác nhận
  running --> unknown: mất dấu automation
  unknown --> succeeded: vận hành xác nhận
  unknown --> failed: vận hành xác nhận
  succeeded --> [*]
  failed --> [*]
  blocked --> [*]
  timed_out --> [*]
  cancelled --> [*]
```

Quy tắc:

- Chuyển trạng thái là `UPDATE ... WHERE status = <trạng thái cũ>`. Hai tiến trình cùng xử lý một execution thì chỉ một bên thắng.
- `starting` được ghi **trước** khi gọi provider. Nếu task chết giữa chừng, lần reconcile tra cứu automation theo tag; không thấy thì gọi lại với cùng `client_token`.
- `unknown` là trạng thái dừng có báo động (`alarm=remediation_unknown`). Chỉ người có `actions:execute` giải quyết được, kèm ghi chú. Trong lúc chưa giải quyết, execution vẫn giữ khoá tài nguyên: automation có thể đang chạy, nên không execution managed nào khác được bắt đầu trên tài nguyên đó (`resource_busy`).
- Sweep kết thúc execution mà engine không còn đẩy tiếp, ví dụ khi cell không khởi động được task: execution còn ở `pending` hoặc `prechecking` quá 1 giờ thành `failed` (`not_started`; chưa có gì gửi tới provider, khoá được nhả); execution ở `starting` hoặc `running` mà engine im lặng quá 6 giờ thành `unknown` (`engine_unreachable`). Không có execution nào giữ khoá vô thời hạn mà không có báo động.
- `verification` chỉ có nghĩa sau `succeeded`.

### 5.3 Đồng bộ với vòng đời nghiệp vụ

| Sự kiện | Action | Finding | Ticket của action |
|---|---|---|---|
| Tạo plan mới khi action `approved` | → `proposed`, xoá phê duyệt | không đổi | không đổi |
| Phê duyệt | → `approved`, ghi `approved_plan_hash`, `approved_until` | không đổi | không đổi |
| Execution `apply` `succeeded` (managed) | → `implemented`; `change_ref` là mã của người yêu cầu, hoặc `automation:<external_id>` | → `actioned` | ghi timeline; ticket chuyển `resolved` theo luật hiện có |
| Vận hành ghi `implemented` (đường hiện có) | → `implemented` | → `actioned` | như trên; nếu action có plan thì tạo execution `manual` và job `playbook.verify` |
| Execution `rollback` `succeeded` | → `rolled_back` | → `accepted` | ghi timeline, huỷ follow-up |
| Rollback qua ticket (đường hiện có) | → `rolled_back` | → `accepted` | như hiện có; có plan thì tạo execution `manual` kind `rollback` |
| Execution `failed`, `blocked`, `timed_out`, `cancelled` | không đổi | không đổi | ghi timeline |

Action giữ đúng bảy trạng thái hiện có. Không có nguồn dữ liệu thứ hai cho "đã thực hiện": `actions.status` vẫn là nơi duy nhất, execution là lịch sử của cách nó được thực hiện.

## 6. Luồng

### 6.1 Tạo plan và phê duyệt

```mermaid
sequenceDiagram
  autonumber
  actor An as Analyst
  participant API as cmd/api
  participant PG as PostgreSQL
  participant WK as cmd/worker
  participant ING as cmd/ingest (role ingest)
  participant AWS as Account khách (chỉ đọc)
  actor Ap as Approver

  An->>API: POST /actions/{id}/plans {playbook_id, parameters, attestations}
  API->>PG: kiểm chế độ, trạng thái action; INSERT plan (inspecting), job playbook.inspect, audit
  API-->>An: 202 plan
  WK->>PG: nhận job
  WK->>ING: StartExecution mode=playbook op=inspect
  ING->>AWS: Describe* qua role chỉ đọc + ExternalId
  ING->>PG: facts, checks, tham số, change, bản dựng, plan_hash -> ready | blocked
  An->>API: GET /actions/{id}/plan
  An->>API: POST /actions/{id}/submit
  API->>PG: yêu cầu duyệt mang plan_id, plan_hash
  Ap->>API: POST /approvals/{id}/decision
  API->>PG: kiểm plan hiện tại = plan_hash; action approved, approved_plan_hash, approved_until
```

### 6.2 Bàn giao thủ công và xác minh (Assisted)

```mermaid
sequenceDiagram
  autonumber
  actor Op as Operations
  participant API as cmd/api
  participant PG as PostgreSQL
  participant CH as Quy trình change của khách
  participant ING as cmd/ingest (role ingest)
  participant AWS as Account khách

  Op->>API: GET /actions/{id}/plan/export
  API-->>Op: playbook.md (bước, điều kiện, rollback, xác minh, gợi ý IaC, mã băm)
  Op->>CH: mở change ticket, đính kèm playbook
  CH->>AWS: người của khách thực hiện thay đổi
  Op->>API: POST /actions/{id}/outcome {implemented, change_ref}
  API->>PG: action implemented; execution manual succeeded, verification pending; job playbook.verify
  ING->>AWS: Describe*
  ING->>PG: so trạng thái với change.after -> verification passed | failed; timeline ticket; sự kiện
  Note over PG: Ticket chuyển resolved -> follow-up D+1, D+7, D+30 như hiện có
```

### 6.3 Thực thi managed

```mermaid
sequenceDiagram
  autonumber
  actor Op as Operations
  participant API as cmd/api
  participant PG as PostgreSQL
  participant WK as cmd/worker
  participant REM as cmd/ingest (role remediation)
  participant TR as Trigger role
  participant SSM as Automation document
  participant RES as Tài nguyên

  Op->>API: POST /actions/{id}/executions {kind: apply, change_ref}
  API->>PG: cổng 1: chế độ, kill switch, phê duyệt và hạn, plan_hash, chính sách, cửa sổ, giới hạn, connection, khoá tài nguyên
  API->>PG: INSERT execution (pending), job playbook.execute, audit
  API-->>Op: 202
  WK->>REM: StartExecution mode=playbook op=execute
  REM->>PG: pending -> prechecking
  REM->>PG: cổng 2: kiểm lại mọi điều kiện của cổng 1
  REM->>RES: inspect qua role chỉ đọc; so với change.before; chạy lại check chặn
  REM->>PG: prechecking -> starting (ghi ý định)
  REM->>TR: AssumeRole + ExternalId
  REM->>SSM: StartAutomationExecution(document, phiên bản, tham số, ClientToken, tag)
  REM->>PG: starting -> running, external_id
  SSM->>SSM: cổng 3: kill switch, tag chấp thuận, trạng thái, (aws:approve)
  SSM->>RES: thay đổi bằng role thực thi
  loop mỗi 15 giây, có giới hạn
    REM->>SSM: GetAutomationExecution
    REM->>PG: heartbeat
  end
  REM->>RES: inspect lại; so với change.after
  REM->>PG: succeeded + verification; action implemented; audit; sự kiện; timeline ticket
```

Ba cổng kiểm độc lập: API (cổng 1), engine ngay trước khi chạy (cổng 2), document trong account khách (cổng 3). Cổng 3 không phụ thuộc cell.

### 6.4 Rollback

```mermaid
flowchart TD
  A["Action implemented"] --> B{"reversibility của playbook"}
  B -->|automatic| C{"Chế độ managed và có automation rollback?"}
  C -->|có| D["POST /actions/{id}/executions {kind: rollback}"]
  D --> E["Engine: cổng 2 + kiểm trạng thái hiện tại = change.after<br/>+ điều kiện riêng của rollback (ví dụ sửa volume đã completed)"]
  E --> F["Automation rollback"]
  F --> G["Xác minh: trạng thái = change.before"]
  G --> H["Action rolled_back, finding accepted,<br/>huỷ follow-up, timeline ticket"]
  C -->|không| I["Bàn giao rollback_steps"]
  B -->|manual| I
  I --> J["Khách khôi phục bằng tay"]
  J --> K["Ticket: Rollback (đường hiện có)"]
  K --> L["Execution manual kind rollback + job playbook.verify"]
  L --> H
  B -->|compensating| M["Bàn giao hành động bù<br/>(ví dụ xoá snapshot đã tạo, do khách làm)"]
  M --> K
  B -->|irreversible| N["Không có rollback.<br/>Plan yêu cầu xác nhận trước khi gửi duyệt"]
```

Rollback managed không cần phê duyệt mới: nó đưa tài nguyên về trạng thái `change.before` đã nằm trong plan được duyệt. Nó vẫn qua chính sách, kill switch, cửa sổ thay đổi và khoá tài nguyên. Khi automation `apply` thất bại giữa chừng, document tự khôi phục ở những playbook có bước `onFailure` (ghi trong đầu ra); engine ghi nhận, không tự mở execution rollback.

### 6.5 Xác minh kết quả và tiết kiệm

```mermaid
flowchart LR
  subgraph Ngay["Ngay sau thay đổi"]
    V1["Inspect lại tài nguyên"] --> V2{"Khớp change.after?"}
    V2 -->|có| V3["verification = passed"]
    V2 -->|không| V4["verification = failed<br/>sự kiện cảnh báo"]
    V2 -->|không đọc được| V5["verification = unavailable"]
  end
  subgraph Sau["D+1, D+7, D+30 (job ticket.followup hiện có)"]
    F1["Chi phí trước và sau theo bộ lọc của playbook:<br/>account, dịch vụ, Region, usage_type"] --> F2["realized_daily"]
    F1 --> F3["incurred_daily<br/>(dòng chi phí phát sinh)"]
    F2 --> F4["So với expected_daily của finding"]
    F4 --> F5["D+30 dưới 50%: sự kiện ticket.savings_check"]
  end
  V3 --> F1
```

Ba con số được tách riêng và không bao giờ cộng vào nhau:

| Con số | Nguồn | Nơi hiển thị |
|---|---|---|
| Tiết kiệm ước tính | `monthly_savings` của finding, do provider tính cho cấu hình **họ** đề xuất | Finding, plan |
| Chi phí phát sinh ước tính | Playbook liệt kê thành phần, số lượng và đơn vị (ví dụ 4.000 IOPS-tháng vượt baseline, tối đa 100 GiB-tháng snapshot). Sản phẩm không có bảng giá, nên thành phần được ghi là chưa định giá | Plan, bản bàn giao |
| Tiết kiệm thực tế | Mart chi phí, trước và sau thay đổi, theo bộ lọc của playbook | Follow-up của ticket |

Khi tham số của plan khác cấu hình provider đề xuất (ví dụ giữ IOPS ngang `gp2`), plan ghi rõ rằng tiết kiệm thực tế sẽ thấp hơn ước tính.

Giới hạn: mart không có ID tài nguyên. Bộ lọc `usage_type` thu hẹp so với cách so sánh theo account và dịch vụ hiện có, nhưng tài nguyên khác cùng loại trong cùng account và Region vẫn ảnh hưởng tới con số.

## 7. Chính sách thực thi

```json
{
  "mode": "managed",
  "rules": [
    {
      "providers": ["aws"],
      "accounts": ["123456789012"],
      "environments": ["dev", "test"],
      "regions": ["ap-southeast-1"],
      "resource_types": ["EbsVolume", "Ec2Instance"],
      "playbooks": ["aws.ebs.gp2-to-gp3", "aws.ec2.stop-idle-nonprod"],
      "max_risk": "medium"
    }
  ],
  "environment_tag_key": "environment",
  "non_production_environments": ["dev", "test", "sandbox"],
  "exclusion_tags": [{"key": "ct:protect"}, {"key": "backup-tier", "value": "gold"}],
  "iac": {"tag_keys": ["terraform", "managed-by"], "on_managed": "block"},
  "change_windows": [{"days": ["sat", "sun"], "start": "22:00", "end": "04:00", "timezone": "Asia/Ho_Chi_Minh"}],
  "freezes": [{"from": "2027-01-25", "to": "2027-02-05", "reason": "Đóng băng Tết"}],
  "limits": {"max_concurrent": 2, "max_per_day": 20, "max_per_account_per_day": 10},
  "approval_ttl_hours": 72,
  "evidence_max_age_hours": 48,
  "execution_timeout_minutes": 60,
  "require_change_ref": true
}
```

Đánh giá (hàm thuần `playbook.Evaluate`, dùng ở cả cổng 1 và cổng 2):

1. Chế độ hiệu lực = mức thấp hơn giữa deployment và tenant. Không phải `managed` thì từ chối.
2. Kill switch bật thì từ chối.
3. Tài nguyên có tag loại trừ thì từ chối. So khớp key theo provider: không phân biệt hoa thường ở Azure, có phân biệt ở AWS và Google Cloud.
4. Tài nguyên do IaC quản lý: `block` thì từ chối, `warn` thì cho qua kèm cảnh báo. Mặc định `block`.
5. Phải có ít nhất một luật khớp **mọi** trường: provider, account, môi trường (giá trị tag môi trường của tài nguyên), Region, loại tài nguyên, playbook, rủi ro không vượt `max_risk`. Trường rỗng trong luật nghĩa là "không giới hạn", trừ `playbooks`: rỗng nghĩa là chỉ playbook tích hợp sẵn. Playbook của khách phải được nêu đúng `id@phiên bản`.
6. Hiện tại nằm trong một cửa sổ thay đổi (nếu có khai báo) và ngoài mọi giai đoạn đóng băng.
7. Giới hạn: số execution managed đang chạy, số execution trong 24 giờ, số execution của account trong 24 giờ.
8. `require_change_ref`: yêu cầu execution phải kèm mã change ticket.

Mỗi lần từ chối trả về mã lý do ổn định (`kill_switch`, `no_rule`, `excluded_tag`, `iac_managed`, `outside_window`, `frozen`, `limit_concurrent`...). Mã này được lưu vào execution và audit.

Thay đổi chính sách:

- Phiên bản mới có `mode = managed`, hoặc phiên bản đang hiệu lực có `mode = managed`: tạo yêu cầu duyệt loại `execution_policy`. Người duyệt cần `remediation:approve` và không phải người tạo. Trong lúc chờ, phiên bản cũ vẫn hiệu lực.
- Các thay đổi khác (giữa `read_only` và `assisted`): hiệu lực ngay, có audit.
- Kill switch: bật bằng `remediation:stop`, hiệu lực ngay. Tắt cần `remediation:manage`.

## 8. API

Mọi route khai báo quyền; hợp đồng ở `api/openapi/openapi.yaml`. Khi `CT_REMEDIATION_MODE=off`, các route dưới đây trả `404 not_configured`, trừ `GET /optimization/remediation`.

| Method và đường dẫn | Quyền | Mô tả |
|---|---|---|
| `GET /api/v1/optimization/remediation` | `findings:read` | Chế độ deployment, chế độ tenant, chế độ hiệu lực, kill switch, phiên bản chính sách |
| `GET /api/v1/optimization/playbooks` | `findings:read` | Thư viện: tích hợp sẵn và của tenant |
| `GET /api/v1/optimization/playbooks/{playbook_id}` | `findings:read` | Một playbook; `?version=` |
| `POST /api/v1/optimization/playbooks` | `remediation:manage` | Đăng ký một phiên bản playbook của khách (P2) |
| `POST /api/v1/optimization/playbooks/{playbook_id}/retire` | `remediation:manage` | Ngừng dùng (P2) |
| `GET /api/v1/optimization/playbook-mappings` | `findings:read` | Ánh xạ loại đề xuất sang playbook (P2) |
| `PUT /api/v1/optimization/playbook-mappings` | `remediation:manage` | Thay toàn bộ ánh xạ (P2) |
| `GET /api/v1/optimization/actions/{action_id}/plan` | `findings:read` | Plan hiện tại, các plan trước, playbook phù hợp |
| `POST /api/v1/optimization/actions/{action_id}/plans` | `actions:propose` | Tạo plan; trả `202` |
| `GET /api/v1/optimization/actions/{action_id}/plan/export` | `findings:read` | Bản bàn giao Markdown; `?lang=vi|en` |
| `GET /api/v1/optimization/actions/{action_id}/executions` | `findings:read` | Lịch sử execution |
| `POST /api/v1/optimization/actions/{action_id}/executions` | `actions:execute` | Yêu cầu execution managed; trả `202` |
| `GET /api/v1/optimization/executions/{execution_id}` | `findings:read` | Một execution kèm bằng chứng |
| `POST /api/v1/optimization/executions/{execution_id}/cancel` | `actions:execute` | Huỷ |
| `POST /api/v1/optimization/executions/{execution_id}/resolution` | `actions:execute` | Giải quyết execution `unknown` |
| `GET /api/v1/admin/remediation/policy` | `findings:read` | Chính sách hiệu lực và phiên bản chờ duyệt |
| `PUT /api/v1/admin/remediation/policy` | `remediation:manage` | Phiên bản mới |
| `PUT /api/v1/admin/remediation/kill-switch` | `remediation:stop` | Bật hoặc tắt (tắt cần thêm `remediation:manage`) |
| `GET /api/v1/admin/remediation/connections` | `remediation:manage` | Danh sách connection |
| `POST /api/v1/admin/remediation/connections` | `remediation:manage` | Tạo; trả ExternalId một lần |
| `PATCH /api/v1/admin/remediation/connections/{connection_id}` | `remediation:manage` | Bật, tắt, đổi cấu hình |

Route hiện có đổi hành vi (chỉ khi action có plan):

- `POST /actions/{id}/submit`: từ chối `409` nếu plan hiện tại không `ready`.
- `POST /approvals/{id}/decision`: từ chối nếu plan đã đổi sau khi gửi duyệt.
- `POST /actions/{id}/outcome`: tạo thêm execution `manual` và job xác minh.
- `POST /tickets`: checklist mặc định lấy từ playbook của plan.

Mã lỗi: `400 invalid_request`, `403 forbidden`, `404 not_found` hoặc `not_configured`, `409 invalid_state` (trạng thái), `409 policy_denied` (kèm `reason` là mã lý do của chính sách).

## 9. Worker, engine và provider interface

### 9.1 Job

| Job | Tạo bởi | Xử lý |
|---|---|---|
| `playbook.inspect` `{plan_id}` | Tạo plan | Worker khởi động task (`op=inspect`); cục bộ thì `ingest work` chạy trực tiếp |
| `playbook.verify` `{execution_id}` | Ghi nhận thủ công | `op=verify` |
| `playbook.execute` `{execution_id}` | Yêu cầu execution; sweep | `op=execute`, role remediation |
| `playbook.sweep` | Lịch 5 phút mỗi tenant | Chạy trong worker, không vào account khách: plan `inspecting` quá 30 phút → `failed`; xếp lại `playbook.execute` cho execution đang chạy tới hạn `next_check_at` hoặc mất heartbeat 10 phút; xếp lại `playbook.verify` cho xác minh `pending` quá 30 phút (tối đa 3 lần, rồi `unavailable`) |

Tên execution của state machine là `pb-<op>-<job_id>`. Khởi động trùng tên bị Step Functions từ chối, và worker coi đó là thành công.

### 9.2 Lệnh

```text
ingest playbook -tenant <t> -op inspect   -id <plan_id>
ingest playbook -tenant <t> -op verify    -id <execution_id>
ingest playbook -tenant <t> -op execute   -id <execution_id>
```

`execute` là một hàm `Advance` idempotent: đọc trạng thái trong database và đi tiếp từ đó. Reconcile là gọi lại `Advance`.

### 9.3 Engine (`remediation.Engine`)

```go
type Inspector interface {
    // Inspect đọc trạng thái của một tài nguyên bằng quyền chỉ đọc của nguồn.
    Inspect(ctx context.Context, src provider.Source, t playbook.Target) (playbook.Facts, error)
}

type Executor interface {
    Mechanism() string
    // Start bắt đầu automation. Gọi lại với cùng ClientToken không tạo automation thứ hai.
    Start(ctx context.Context, c Connection, in StartInput) (externalID string, err error)
    // Lookup tìm automation đã bắt đầu với ClientToken, khi lần gọi Start không trả kết quả.
    Lookup(ctx context.Context, c Connection, in StartInput) (externalID string, found bool, err error)
    Status(ctx context.Context, c Connection, externalID string) (RunStatus, error)
    Stop(ctx context.Context, c Connection, externalID string) error
}

type RunStatus struct {
    State   string            // running, waiting, succeeded, failed, timed_out, cancelled
    Detail  string
    Outputs map[string]string
}
```

`Advance(execution)`:

1. `pending` → `prechecking` (thua cuộc đua thì dừng).
2. Cổng 2: chế độ, kill switch, phê duyệt và hạn, `plan_hash`, chính sách, cửa sổ, giới hạn, connection. Thất bại → `blocked` kèm mã lý do.
3. Inspect. Tài nguyên không còn, trạng thái trước khác `change.before`, hoặc check chặn thất bại → `blocked` (`resource_drift`, `check_failed`). Bằng chứng (finding) quá `evidence_max_age_hours` → `blocked` (`stale_evidence`).
4. `starting`: ghi tham số sẽ gửi vào `evidence`.
5. `Lookup`; chưa có thì `Start`. Lỗi rõ ràng từ provider (từ chối quyền, sai tham số) → `failed`. Lỗi không rõ kết quả → giữ `starting`, đặt `next_check_at`; sau 6 lần thử → `unknown`.
6. `running`: hỏi trạng thái mỗi 15 giây, tối đa 10 phút mỗi lần chạy task. Chưa xong thì đặt `next_check_at` (lùi dần 2, 4, 8... tối đa 30 phút) và thoát; sweep gọi lại. Quá `execution_timeout_minutes`: gửi `Stop`, ghi `timed_out`. Automation đang `waiting` (chờ người của khách duyệt) dùng hạn riêng 7 ngày.
7. `cancel_requested`: gửi `Stop`; provider xác nhận thì `cancelled`.
8. Kết thúc thành công: inspect lại, đặt `verification`, đồng bộ action (mục 5.3), ghi audit, phát sự kiện, ghi timeline ticket. Tất cả trong một transaction.

### 9.4 Cell trên Azure và Google Cloud

Worker xếp job `pipeline.execute` với `mode = "playbook"` rồi khởi động job ingest không ghi đè, như ADR-0015 và ADR-0016. Hai cell này là dedicated và chỉ có một danh tính ingest, nên không tách được role remediation ở tầng cell. Vì vậy chúng chỉ tới chế độ `assisted`: có inspector của cloud mình, không có executor. `config.LoadRemediation` từ chối `CT_REMEDIATION_MODE=managed` khi `CT_CLOUD` khác `aws`, và biến `remediation_mode` của module `cell-azure`, `cell-gcp` chỉ nhận `off` hoặc `assisted`.

Automation ở Azure và Google Cloud được kích hoạt từ cell trên AWS. Token mang subject là role remediation, nên khách tin riêng subject đó cho danh tính kích hoạt (`client_id` hoặc `service_account` của connection), và danh tính này phải khác danh tính đọc; executor từ chối khi hai giá trị trùng nhau.

## 10. RBAC

| Quyền | Vai trò | Dùng cho |
|---|---|---|
| `actions:propose` (đã có) | FinOps analyst | Tạo plan, gửi duyệt |
| `actions:approve` (đã có) | Approver | Duyệt action cùng plan |
| `actions:implement` (đã có) | Operations | Ghi kết quả thủ công |
| `actions:execute` (mới) | Operations | Yêu cầu, huỷ, giải quyết execution managed |
| `remediation:manage` (mới) | Tenant admin | Chính sách, connection, playbook của khách, ánh xạ, tắt kill switch |
| `remediation:approve` (mới) | Approver | Duyệt phiên bản chính sách liên quan `managed` |
| `remediation:stop` (mới) | Tenant admin, Approver, Operations | Bật kill switch |

Tách nhiệm vụ:

- Người đề xuất không duyệt (đã có, kiểm ở code và ràng buộc database).
- Người tạo chính sách không duyệt chính sách.
- Tenant admin đặt phạm vi nhưng không duyệt và không chạy. Approver duyệt nhưng không chạy. Operations chạy nhưng không đặt phạm vi và không duyệt.
- Một người giữ cả ba vai trò vẫn bị chặn tự duyệt. Việc một người vừa đề xuất vừa chạy được phép khi họ có cả hai vai trò, vì phê duyệt của người thứ hai đã nằm giữa.

Trợ lý AI: không có tool nào dùng các quyền trên. Test `TestAssistantToolsAreReadOnly` kiểm mọi tool chỉ khai báo quyền đọc.

## 11. IAM và cách ly tenant

### 11.1 Phía cell (AWS)

| Role | Quyền mới |
|---|---|
| `worker` | Không có |
| `ingest`, role ingest của tenant | Không có. Vẫn chỉ assume `ct-cost-read*` |
| `remediate` (mới, chỉ tạo khi `remediation.mode = "managed"`); ở cell pooled hoặc cell dùng `tenant_role` là `<cell>-r-<tenant>` cho từng tenant trong `remediation.tenants` | Kết nối database; assume `ct-cost-read*` (đọc trước và sau) và `ct-remediation-trigger*`; lấy token nguồn khi federation bật. Không có quyền vào lake |
| Mọi role task khác (`api`, `worker`, `ingest`, `migrate`, role ingest của tenant) | `Deny sts:AssumeRole` trên `ct-remediation-trigger*`, ở mọi chế độ |
| Step Functions | `iam:PassRole` thêm các role remediation |

Role đọc của khách (`ct-cost-read*`) phải tin thêm role remediation thì engine mới đọc được trạng thái ngay trước và sau khi kích hoạt: tham số `CellRemediationRoleArn` của `telemetry-read-role.cfn.yaml`, `remediationSubject` của `cost-read.bicep`, `remediation_subject` của `cost-read.tf`.

State machine thêm nhánh `Playbook`: lệnh `ingest playbook ...`; `TaskRoleArn` là role remediation khi `op = execute`, còn lại như hiện tại.

### 11.2 Phía khách (AWS)

Template `deploy/customer/remediation/aws/remediation.cfn.yaml` tạo:

- **Trigger role** `ct-remediation-trigger`: tin đúng role remediation của cell, kèm ExternalId của connection. Quyền:
  - `ssm:StartAutomationExecution` trên `automation-definition/<document>:<phiên bản>` và `document/<document>` của các document trong template, cùng `automation-execution/*`;
  - mỗi document một tham số phiên bản (`VersionEbsGp2ToGp3`, ...), mặc định rỗng: document chưa được khách ghim phiên bản thì cell không bắt đầu được. Điều kiện `ssm:DocumentVersion` phải bằng phiên bản đã ghim;
  - `ssm:DescribeAutomationExecutions`; `ssm:GetAutomationExecution` và `ssm:StopAutomationExecution` chỉ trên automation mang tag `ct-remediation = execution` (tag engine gắn khi bắt đầu);
  - `ssm:AddTagsToResource` trên `automation-execution/*`, chỉ với khoá `ct-execution-*` và `ct-remediation` (`StartAutomationExecution` kèm tag cần quyền này);
  - `iam:PassRole` trên role thực thi, điều kiện `iam:PassedToService = ssm.amazonaws.com`;
  - mọi quyền giới hạn theo `aws:RequestedRegion` trong tham số `Regions`.
- **Role thực thi**: tin `ssm.amazonaws.com` với `aws:SourceAccount` và `aws:SourceArn`. Chỉ có `ec2:ModifyVolume`, `ec2:StopInstances`, `ec2:StartInstances`, `ec2:CreateSnapshot`, `ec2:CreateTags` (chỉ khi tạo snapshot), các `Describe*` cần thiết và đọc kill switch. Mọi action ghi có điều kiện tag chấp thuận trên tài nguyên; có `Deny` khi tài nguyên mang tag bảo vệ.
- **Document** cho từng playbook managed, mỗi document: kiểm kill switch, kiểm tag chấp thuận, kiểm trạng thái, tuỳ chọn `aws:approve`, thay đổi, chờ, đầu ra.
- **SSM parameter** kill switch `/ct-remediation/automation`, giá trị `allowed` hoặc `blocked`.
- Tham số tuỳ chọn: `ApproverArns` (thêm bước `aws:approve` vào ba document thay đổi; document rollback không chờ), `VolumeKmsKeyArns` (`kms:CreateGrant` qua EC2 để bật lại instance có volume mã hoá bằng khoá của khách), `DeployRoles` (IAM là toàn cục: tạo hai role ở một Region, các Region khác chỉ tạo document và parameter).

Template `deploy/customer/telemetry-read-role.cfn.yaml` thêm tham số `AllowResourceInspection` (mặc định `false`): các quyền `Describe*` cho chế độ `assisted`; và `CellRemediationRoleArn` (mặc định rỗng) cho `managed`.

Azure (`deploy/customer/remediation/azure`): Automation Account riêng với managed identity, biến `CT-AutomationState`, hai runbook `CT-Vm-Deallocate` và `CT-Vm-Start`, danh tính kích hoạt có vai trò Automation Job Operator trên đúng account đó, và vai trò tuỳ biến chỉ đọc, deallocate, start VM cho danh tính của account. Google Cloud (`deploy/customer/remediation/gcp`): hai workflow `ct-compute-stop` và `ct-compute-start`, trigger account có `roles/workflows.invoker`, account của workflow có vai trò tuỳ biến chỉ `compute.instances.get|start|stop`. Trên Google Cloud tag là label nên dùng `ct-remediation` và `ct-protect` (label không chứa dấu hai chấm); khách thêm `ct-protect` vào `exclusion_tags` của chính sách.

### 11.3 Cách ly tenant

- Database: RLS trên mọi bảng mới; job mang tenant; engine chạy trong `db.InTenant`.
- IAM: ở cell pooled, mỗi tenant có role remediation riêng, và trigger role của khách chỉ tin role của tenant đó. Tenant A không khởi động được automation của tenant B kể cả khi sửa được dữ liệu.
- Connection: unique theo (tenant, provider, account). Một account khách gắn với nhiều tenant là cấu hình của hai trigger role khác nhau, mỗi role một ExternalId.
- Khoá tài nguyên theo (tenant, `resource_key`).

## 12. Audit và quan sát

Sự kiện audit (ghi trong cùng transaction với thay đổi):

| Hành động | Actor | Chi tiết |
|---|---|---|
| `plans.created`, `plans.inspected` | user, system | playbook, phiên bản, tài nguyên, trạng thái, `plan_hash` |
| `actions.approved` (đã có, thêm chi tiết) | user | `plan_id`, `plan_hash`, `approved_until` |
| `actions.approval_invalidated` | user | plan mới thay plan đã duyệt |
| `executions.requested`, `executions.cancel_requested`, `executions.resolved` | user | kind, plan, lý do |
| `executions.blocked`, `executions.started`, `executions.finished`, `executions.verified` | system | mã lý do, `external_id`, trạng thái, kết quả xác minh |
| `remediation.policy_proposed`, `remediation.policy_activated`, `remediation.policy_rejected` | user | phiên bản, chế độ, tóm tắt |
| `remediation.kill_switch_on`, `remediation.kill_switch_off` | user | lý do |
| `remediation.connection_created`, `remediation.connection_updated` | user | account, cơ chế (không ghi ExternalId) |
| `playbooks.registered`, `playbooks.retired`, `playbooks.mappings_saved` | user | id, phiên bản, mã băm |

Ngoài bảng trên có `executions.recorded` (kết quả thủ công được ghi thành execution) và `executions.denied` (yêu cầu bị cổng 1 từ chối, kèm mã lý do).

Sự kiện outbox: `optimization.plan_ready`, `optimization.execution_requested`, `optimization.execution_finished` (mức `warning` khi không thành công, `critical` khi `unknown`), `optimization.execution_verified`, `remediation.kill_switch`. Kênh thông báo đăng ký được ba loại sau cùng; mọi loại đều ra EventBridge bus của cell.

Log có trường `alarm`: `remediation_unknown`, `remediation_failed`, `remediation_kill_switch`. Module cell thêm metric filter và alarm cho ba giá trị này khi tính năng bật. Mọi dòng log của engine có `tenant_id`, `execution_id`, `plan_id`, `action_id`.

Bản xuất audit sang kho WORM không đổi: sự kiện mới đi cùng chuỗi băm hiện có.

## 13. Giao diện

- **Màn Tối ưu, bảng Hành động:** mỗi action có nút "Playbook". Bảng mở rộng hiển thị:
  - playbook và phiên bản; rủi ro; khả năng khôi phục (bốn loại, kèm "rollback không tức thời" khi có); thời gian dừng; loại dry-run;
  - tài nguyên đích và nội dung thay đổi trước, sau;
  - danh sách check: đạt, cảnh báo, chặn, không xác định;
  - tham số (sửa được trước khi gửi duyệt) và các xác nhận;
  - tiết kiệm ước tính, chi phí phát sinh, ghi chú;
  - các bước, rollback, xác minh; nút tải bản bàn giao;
  - hạn hiệu lực của phê duyệt;
  - lịch sử execution với trạng thái, xác minh và lý do.
- **Nút theo chế độ:** `read_only` không hiện gì mới. `assisted` hiện tạo plan và bàn giao. `managed` thêm "Chạy" và "Rollback", chỉ khi chính sách cho phép; khi bị từ chối, giao diện hiện mã lý do bằng câu dễ hiểu.
- **Dải cảnh báo** khi kill switch bật.
- **Màn Tối ưu, mục Khắc phục** (`RemediationSettings`): chế độ; trình soạn chính sách (JSON có kiểm tra phía server); kill switch; connection (hiện ExternalId một lần); playbook của khách và ánh xạ. Mục này nằm ở màn Tối ưu chứ không ở màn Quản trị, vì màn Quản trị mở theo các quyền khác; từng phần của mục hiện theo `remediation:manage`, `remediation:approve`, `remediation:stop`.
- Mọi chuỗi có tiếng Việt và tiếng Anh. Chế độ `managed` luôn được mô tả là "thay đổi hạ tầng qua automation của bạn".

## 14. Xử lý lỗi

| Tình huống | Phát hiện | Xử lý |
|---|---|---|
| Worker chết sau khi nhận job | Lease hết hạn | Job được nhận lại; khởi động task trùng tên bị từ chối |
| Task chết giữa `prechecking` | Sweep: heartbeat cũ | `Advance` chạy lại từ `prechecking` (chưa có tác dụng phụ) |
| Task chết sau khi ghi `starting`, trước hoặc sau khi gọi provider | Sweep | `Lookup` theo tag; không thấy thì `Start` với cùng `client_token` |
| Provider trả lỗi mạng khi `Start` | Lỗi không phân loại được | Như trên, tối đa 6 lần, rồi `unknown` |
| Automation chạy lâu hơn một lần chạy task | Hết ngân sách thời gian | `next_check_at`, sweep gọi lại |
| Automation treo | `execution_timeout_minutes` | `Stop`, `timed_out`; vận hành kiểm tra tài nguyên |
| Cell không khởi động được task (thiếu role remediation của tenant, hết năng lực ECS) | Sweep: execution `pending` quá 1 giờ | `failed` (`not_started`), alarm `remediation_failed`; khoá được nhả |
| Engine im lặng sau khi đã bắt đầu | Sweep: không heartbeat quá 6 giờ | `unknown` (`engine_unreachable`), alarm `remediation_unknown`; khoá giữ tới khi có người giải quyết |
| Tài nguyên đổi sau khi duyệt | Cổng 2: so `change.before` | `blocked` (`resource_drift`); cần plan mới và duyệt lại |
| Phê duyệt hết hạn | Cổng 1 từ chối `409 policy_denied`; cổng 2 ghi `blocked` (`approval_expired`) | Tạo plan mới và duyệt lại. Ghi nhận kết quả thủ công không bị chặn; audit ghi phê duyệt đã quá hạn |
| Hai yêu cầu execution cùng tài nguyên | Unique index | Yêu cầu thứ hai nhận `409` |
| Kill switch bật khi execution đang `running` | Không dừng automation đang chạy | Execution mới bị chặn; execution đang chạy được theo dõi tới khi xong. Dừng automation đang chạy là thao tác huỷ riêng. Kill switch phía khách chặn ở bước đầu của document |
| Xác minh không đọc được tài nguyên | Inspect lỗi | `verification = unavailable`; action vẫn `implemented`; follow-up vẫn chạy |
| Xác minh thấy trạng thái sai | So `change.after` | `verification = failed`, sự kiện `warning`; không tự rollback |
| Thư viện lên phiên bản khi plan đã duyệt | `playbook_hash` khác | Execution `blocked` (`playbook_changed`) |
| Connection bị tắt hoặc xoá quyền phía khách | `Start` bị từ chối | `failed` với lý do của provider |
| Rollback `gp3` về `gp2` khi lần sửa chưa `completed` | Check của rollback | `blocked` (`modification_in_progress`) |

Không có đường nào tự thử lại một thay đổi đã thất bại: mỗi lần thử lại là một execution mới do người yêu cầu.

## 15. Gợi ý thay đổi IaC (P2)

Khi tài nguyên do IaC quản lý, đổi trực tiếp tạo drift. Bản bàn giao có mục "Thay đổi trong IaC" dựng từ `iac_hints` của playbook và `change` của plan. Mục này luôn có khi playbook có gợi ý; khi không thấy dấu hiệu IaC trên tài nguyên, mục ghi rõ là cần tự kiểm tra trước, vì thiếu tag không chứng minh tài nguyên không do IaC quản lý:

```hcl
# Terraform: aws_ebs_volume (hoặc root_block_device / ebs_block_device của aws_instance)
type       = "gp3"
iops       = 3000
throughput = 125
```

```yaml
# CloudFormation: AWS::EC2::Volume
VolumeType: gp3
Iops: 3000
Throughput: 125
```

Đã nghiên cứu và chưa làm:

| Hướng | Cần gì | Lý do chưa làm |
|---|---|---|
| Sinh patch Terraform cho đúng file | Truy cập repo và state của khách để tìm địa chỉ tài nguyên | Sản phẩm không có quyền đọc repo; tag không đủ để tìm khối mã |
| CloudFormation change set | `cloudformation:CreateChangeSet` trong account khách | Là quyền ghi; cần playbook managed riêng với role thực thi của khách. Có thể thêm sau như một document: tạo change set, không thực thi |
| Pull request GitOps | Token ghi vào repo của khách | Thêm một bề mặt tin cậy mới; nên để khách tự tích hợp qua webhook `optimization.plan_ready`, payload có `change` |

Sự kiện `optimization.plan_ready` mang `change` và `iac` nên pipeline của khách tự tạo được pull request mà sản phẩm không cần quyền vào repo.

## 16. Giới hạn đã biết

- Chưa có lần chạy nào trên cloud thật. AWS, Azure và Google Cloud được kiểm bằng client giả lập theo tài liệu chính thức.
- Sản phẩm không có bảng giá: chi phí phát sinh được liệt kê theo số lượng, không quy ra tiền.
- Tiết kiệm thực tế không tách được theo từng tài nguyên.
- Không phát hiện được Terraform nếu khách không gắn tag.
- Kiểm tra target group có giới hạn 100 nhóm mỗi Region; vượt thì check ở trạng thái "không xác định".
- Cell trên Azure và Google Cloud không có `managed` (mục 9.4).
- Google Cloud Workflows không có idempotency token và không có IAM theo từng workflow: engine tra label trước khi bắt đầu, workflow được viết để chạy hai lần vẫn vô hại, và workflow nên nằm trong project riêng.
- Xác minh tiết kiệm của playbook Azure và Google Cloud không lọc theo `usage_type`.
- `gp3a` chưa có playbook.

## 17. Chi tiết hiện thực bổ sung cho thiết kế

Các điểm dưới đây được quyết định khi viết mã. Chúng không đổi kiến trúc; mã nguồn và test là nguồn chuẩn.

| Chủ đề | Chi tiết |
|---|---|
| `plan_hash` | Băm thêm phần automation đã dựng (tên và tham số gửi đi), không chỉ tham số của plan |
| Định nghĩa playbook | `CheckRef.managed_level` (mức của check khi chạy managed, nghiêm hơn mức assisted); `Definition.rollback_checks`; placeholder `calc:<tên>` chỉ dùng trong playbook có sẵn; placeholder `{{execution_id}}` chỉ được phép trong tham số automation và do engine điền |
| Check dùng được | `resource_exists`, `state_in`, `attr_equals`, `attr_in`, `attr_not_in`, `attr_not`, `attr_in_attr`, `attr_older_than`, `no_relation(kind)`, `not_excluded`, `iac_managed`, `environment_nonprod`, `utilization_idle`, `evidence_fresh`, `lookback_days(min)`, `finding_active`. `gp3_performance` chỉ có trong thư viện |
| Chính sách | `max_risk` của một luật mặc định là `low`; `Freeze.timezone`; tag loại trừ mặc định `ct:protect` |
| Database | Thêm cột `executions.verify_attempts`, `executions.reason_code`, `playbooks.provider`, `playbooks.retired_at`; ràng buộc `actions_approval_binding`, execution `manual` luôn `succeeded`, `remediation_connections.external_id` duy nhất |
| Connection | AWS: `trigger_role_name`, `document_versions` (JSON tên document sang số phiên bản, không nhận `$DEFAULT` hay `$LATEST`). Azure: `resource_group`, `automation_account`, `client_id`. Google Cloud: `location`, `service_account`, tuỳ chọn `workflow_project` |
| AWS | Inspector dùng telemetry role ở account workload. Executor assume `arn:<partition>:iam::<account>:role/<trigger_role_name>` với ExternalId của connection, gắn tag `ct-execution-<id>` (giá trị là `plan_hash`) và `ct-remediation = execution`. Document của khách ghi cứng `assumeRole` |
| Federation | `CT_FEDERATION_REMEDIATION_ROLE` (tên role remediation có `{tenant}`): guard chấp nhận thêm role này khi cấp token cho tenant |
| API | `PUT /api/v1/admin/remediation/policy` trả `202` khi chờ duyệt; huỷ execution trả `202`; `409 policy_denied` kèm `reason`; danh sách playbook trả `custom_checks` |
| Xác minh | Không đọc được tài nguyên thì `pending`; sweep thử lại 3 lần cách nhau 30 phút rồi `unavailable` |
| Rollback managed | Khi thành công, ticket của action sang `rolled_back` và các follow-up bị huỷ |
| Cảnh báo | Log `alarm` = `remediation_unknown`, `remediation_failed`, `remediation_kill_switch`; module `cell` có metric filter và alarm cho cả ba |
