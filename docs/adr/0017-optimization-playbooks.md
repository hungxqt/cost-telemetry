# ADR-0017: Optimization Playbooks và ba chế độ khắc phục

- Trạng thái: Đề xuất
- Ngày: 2026-12-30
- Liên quan: ADR-0001 (cell), ADR-0003 (job và điều phối), ADR-0006 (AI), ADR-0008 (bảo mật, thay thế một phần), ADR-0013 (ticket), ADR-0014 (đa cloud)
- Thiết kế chi tiết: [docs/optimization-playbooks/](../optimization-playbooks/design.md)

## Bối cảnh

Một đề xuất tối ưu hiện đi qua các bước: phát hiện, đối chiếu bằng metric, hỏi owner, tạo hành động có mức rủi ro, duyệt maker-checker, ticket có checklist và kiểm tra lại sau D+1, D+7, D+30 (F09 đến F12). Từ lúc hành động được duyệt đến lúc khách thực hiện, sản phẩm chỉ có một file CSV và trường `change_ref`. Người thực hiện phải tự tìm cách làm, tự kiểm điều kiện, và sản phẩm không biết thay đổi có đúng như đã duyệt hay không.

ADR-0008 và `docs/requirements.md` cam kết sản phẩm chỉ đọc hạ tầng của khách. Khách hàng trọng tâm là ngân hàng và doanh nghiệp có yêu cầu tuân thủ. Mọi phương án cho phép thay đổi hạ tầng đều phải giữ nguyên cam kết đó cho khách không bật tính năng.

Các ràng buộc đã kiểm chứng trong mã nguồn và tài liệu chính thức của cloud (tháng 12/2026):

- **Chỉ `cmd/ingest` chạm vào account khách.** Test kiến trúc chặn import `internal/provider/aws` ở nơi khác. Worker không có quyền nào vào account khách; nó chỉ khởi động Step Functions. Ở cell pooled, mỗi task ingest chạy bằng IAM role của tenant (ADR-0014).
- **AWS Systems Manager Automation.** `StartAutomationExecution` nhận `ClientToken` (UUID, idempotent), `DocumentVersion` và tối đa 5 tag. IAM giới hạn được tới từng phiên bản document: `arn:<partition>:ssm:<region>:<account>:automation-definition/<tên>:<phiên bản>`. `DescribeAutomationExecutions` lọc được theo `TagKey`. Bước `aws:approve` dừng automation chờ principal IAM trong account khách duyệt (mặc định 7 ngày). Role thực thi tin `ssm.amazonaws.com` kèm `aws:SourceAccount` và `aws:SourceArn`. Change Manager đã ngừng nhận khách mới từ 07/11/2025. Nguồn: [StartAutomationExecution](https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_StartAutomationExecution.html), [quyền của Systems Manager](https://docs.aws.amazon.com/service-authorization/latest/reference/list_awssystemsmanager.html), [aws:approve](https://docs.aws.amazon.com/systems-manager/latest/userguide/automation-action-approve.html), [service role của Automation](https://docs.aws.amazon.com/systems-manager/latest/userguide/automation-setup-iam.html).
- **EBS.** Đổi `gp2` sang `gp3` không cần dừng instance. Yêu cầu sửa volume không huỷ được. Lần sửa kế tiếp chỉ làm được khi lần trước đã `completed`, và tối đa 4 lần trong 24 giờ. Thay đổi hiệu năng mất từ vài phút tới vài giờ, có khi hơn 24 giờ. Khi không chỉ định IOPS và throughput, EBS cấp mức cao hơn giữa hiệu năng `gp2` cũ và baseline `gp3` (3.000 IOPS, 125 MiB/s). Nguồn: [Elastic Volumes](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-modify-volume.html), [General Purpose SSD](https://docs.aws.amazon.com/ebs/latest/userguide/general-purpose.html).
- **EC2.** Dừng instance xoá dữ liệu trên instance store và đổi địa chỉ IPv4 public. Instance trong Auto Scaling Group bị thay thế khi dừng. Nguồn: [Stop and start](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/Stop_Start.html).
- **Azure Automation** tạo job bằng `PUT .../automationAccounts/{aa}/jobs/{jobName}` với tên job do bên gọi chọn. **Google Cloud Workflows** tạo execution luôn dùng revision mới nhất, có `labels` và lọc được theo thời gian bắt đầu. Nguồn: [Job - Create](https://learn.microsoft.com/en-us/rest/api/automation/job/create), [executions](https://docs.cloud.google.com/workflows/docs/reference/executions/rest/v1/projects.locations.workflows.executions).

## Quyết định

### 1. Ba chế độ, mặc định chỉ đọc

| Chế độ | Sản phẩm làm gì | Quyền vào account khách |
|---|---|---|
| `read_only` (mặc định) | Phân tích, đề xuất, duyệt, bàn giao CSV như hiện tại | Chỉ đọc, như ADR-0008 |
| `assisted` | Sinh playbook từ finding, hành động và trạng thái thật của tài nguyên; kiểm điều kiện; bàn giao; xác minh kết quả sau khi khách tự làm | Chỉ đọc, thêm vài quyền `Describe*` |
| `managed` | Kích hoạt automation do khách sở hữu, sau khi đủ phê duyệt và chính sách thực thi | Chỉ đọc, cộng quyền **bắt đầu** đúng các automation mà khách khai báo |

Chế độ hiệu lực là mức thấp hơn giữa hai cấu hình:

- **Deployment:** `CT_REMEDIATION_MODE` = `off` (mặc định), `assisted` hoặc `managed`, đặt bằng IaC. Với `off`, mọi route playbook trả `not_configured` và không có job hay quyền mới nào.
- **Tenant:** chính sách thực thi có phiên bản. Tenant chưa có chính sách ở `read_only`.

Cam kết chỉ đọc của ADR-0008 giữ nguyên cho mọi cell và tenant không ở chế độ `managed`. Tài liệu và giao diện gọi `managed` là **thay đổi hạ tầng gián tiếp**: khách sở hữu role thực thi, nhưng sản phẩm là bên quyết định lúc nào automation chạy.

### 2. Không bao giờ dùng phương án A

Cell không assume role nào có quyền thay đổi tài nguyên của khách. Ở chế độ `managed`, cell chỉ assume một **trigger role** trong account khách. Role đó chỉ được:

- bắt đầu các phiên bản automation document cụ thể;
- đọc trạng thái và dừng execution;
- `iam:PassRole` đúng role thực thi cho `ssm.amazonaws.com`.

Thay đổi do document và role thực thi của khách thực hiện. Khách triển khai cả ba bằng template trong `deploy/customer/remediation`.

### 3. Ba đối tượng: Action, Playbook, Execution

- **Action** (đã có) giữ quyết định tối ưu và phê duyệt. Mỗi action có các **plan**: playbook đã gắn với tài nguyên đích, tham số và trạng thái tài nguyên lúc kiểm tra. Plan bất biến sau khi tạo; đổi tham số là tạo plan mới.
- **Playbook** là định nghĩa có phiên bản: phạm vi áp dụng, tham số, điều kiện, các bước thủ công, phương án khôi phục, cách xác minh, và ánh xạ sang automation. Thư viện tích hợp sẵn nằm trong mã nguồn. Playbook của khách lưu trong database theo cùng mô hình.
- **Execution** là một lần thực thi một plan: thủ công (khách tự làm, vận hành ghi nhận) hoặc managed. Một action có nhiều execution: thử lại, rollback.

Bảng `actions` không thêm trạng thái. Execution có state machine riêng và đồng bộ về action tại hai điểm: execution `apply` thành công ghi action `implemented`; execution `rollback` thành công ghi `rolled_back`.

### 4. Phê duyệt gắn với nội dung

Maker-checker hiện có được dùng lại, không thêm quy trình duyệt mới cho hành động.

- `plan_hash` là SHA-256 của dạng chuẩn hoá gồm: playbook, phiên bản, mã băm nội dung playbook, provider, account, Region, loại và ID tài nguyên, tham số, các xác nhận của người đề xuất, và nội dung thay đổi (trạng thái trước và sau).
- Yêu cầu duyệt mang `plan_hash`. Khi duyệt, hệ thống kiểm plan hiện tại vẫn đúng mã băm đó rồi ghi `approved_plan_hash` và hạn hiệu lực (mặc định 72 giờ, theo chính sách).
- Tạo plan mới cho một action đã duyệt đưa action về `proposed`.
- Hết hạn hiệu lực chặn execution managed; muốn chạy thì tạo plan mới (kiểm tra lại tài nguyên) và duyệt lại. Hạn không chặn việc ghi nhận kết quả thủ công: khách có thể đã đổi xong qua quy trình change của họ, và khi đó plan mới sẽ không lập được vì tài nguyên đã ở trạng thái sau.
- Ngay trước khi chạy, engine kiểm tra lại tài nguyên. Nếu trạng thái "trước" khác bản đã duyệt, execution bị chặn và cần plan mới.

Action không có plan (tenant ở `read_only`, hoặc loại đề xuất chưa có playbook) hoạt động đúng như trước.

### 5. Nơi chạy: task ingest, role riêng cho việc kích hoạt

Mọi thao tác vào account khách chạy trong `cmd/ingest`, theo tiền lệ của kiểm tra kết nối (`mode = "check"`):

- Worker nhận job `playbook.inspect`, `playbook.verify`, `playbook.execute` và khởi động state machine với `mode = "playbook"`. Worker vẫn không có quyền nào vào account khách.
- Kiểm tra tài nguyên (`inspect`, `verify`) chạy bằng role ingest, hoặc role của tenant ở cell pooled, qua role chỉ đọc của khách.
- Kích hoạt (`execute`, `reconcile`) chạy cùng image nhưng bằng **role remediation** riêng (ghi đè `TaskRoleArn`). Role ingest không assume được trigger role, nên một lỗ hổng trong đường đọc file export không dẫn tới quyền kích hoạt.
- Cell trên Azure và Google Cloud dùng hàng đợi `pipeline.execute` như ADR-0015 và ADR-0016, và chỉ tới chế độ `assisted`. Hai loại cell này có một danh tính ingest duy nhất, nên tiến trình đọc dữ liệu của khách cũng sẽ là tiến trình kích hoạt automation. Vì vậy `managed` chỉ có ở cell trên AWS: cấu hình (`CT_REMEDIATION_MODE`) và module Terraform của hai cell kia đều từ chối `managed`. Cell trên AWS kích hoạt được automation ở cả AWS, Azure và Google Cloud.
- Mọi role task khác của cell (API, worker, ingest, role ingest của tenant) mang một `Deny sts:AssumeRole` tường minh trên `ct-remediation-trigger*`.

Không thêm service chạy thường trực, không thêm workflow engine. Vòng lặp kiểm tra, khởi động, theo dõi và xác minh viết bằng Go (ADR-0003: logic ở Go, state machine chỉ chọn bước).

### 6. Chính sách thực thi

Chính sách của tenant là một tài liệu có phiên bản: chế độ, các luật cho phép (provider, account, môi trường, Region, loại tài nguyên, playbook, mức rủi ro tối đa), tag loại trừ, cách xử lý tài nguyên do IaC quản lý, cửa sổ thay đổi, giai đoạn đóng băng, giới hạn đồng thời và theo ngày, hạn phê duyệt, độ mới tối đa của bằng chứng.

- Mặc định từ chối: không có luật khớp thì không có execution managed.
- Thay đổi đưa tenant vào hoặc ở trong chế độ `managed` cần người thứ hai duyệt (loại yêu cầu `execution_policy`).
- Playbook của khách chỉ chạy managed khi luật nêu đúng `id@phiên bản`.
- **Kill switch** của tenant bật ngay bởi một người; tắt cần quyền quản trị. Kill switch của deployment là `CT_REMEDIATION_MODE`. Kill switch phía khách nằm trong account khách (mục 8).

### 7. Thiết kế cho ba cloud, làm AWS trước

Nghiệp vụ (plan, phê duyệt, chính sách, state machine, audit) không biết cloud. Mỗi provider cung cấp hai interface:

- `Inspector`: đọc trạng thái tài nguyên thành một tập dữ kiện trung tính.
- `Executor`: bắt đầu, tra cứu, đọc trạng thái và dừng một automation.

| | AWS | Azure | Google Cloud |
|---|---|---|---|
| Cơ chế | Systems Manager Automation | Azure Automation runbook | Workflows |
| Giới hạn phạm vi phía khách | ARN document theo phiên bản | Automation Account riêng, chỉ chứa runbook của tính năng | `roles/workflows.invoker` ở mức project (Workflows không có IAM theo từng workflow), nên workflow đặt trong project riêng |
| Idempotency | `ClientToken` và tag | Tên job là ID execution | Label `ct_execution_id` |
| Danh tính thực thi | Role của khách tin `ssm.amazonaws.com` | Managed identity của Automation Account | Service account của workflow |

Khái niệm riêng của AWS (document, `ClientToken`) chỉ xuất hiện trong `internal/provider/aws`.

### 8. Kiểm soát cưỡng chế trong account khách

Một cell bị chiếm có thể giả mạo phê duyệt trong database của chính nó. Vì vậy ranh giới thật của chế độ `managed` là những gì khách cưỡng chế được mà không cần tin cell:

- trigger role chỉ bắt đầu được các phiên bản document đã ghim;
- document kiểm tham số (`allowedPattern`), kiểm tag chấp thuận trên tài nguyên, kiểm trạng thái trước khi đổi;
- role thực thi chỉ có đúng các action cần, có điều kiện tag và Region;
- kill switch là một SSM parameter mà document đọc ở bước đầu tiên;
- tuỳ chọn `aws:approve`: người của khách duyệt từng execution trong account của họ;
- CloudTrail và EventBridge của khách ghi mọi lần bắt đầu.

Threat model: [docs/optimization-playbooks/threat-model.md](../optimization-playbooks/threat-model.md).

### 9. Phạm vi playbook

- Managed (P1): đổi EBS `gp2` sang `gp3`; dừng EC2 idle ở môi trường không phải production; tạo snapshot EBS có mục đích ghi rõ.
- Chỉ assisted: rightsizing EC2 và RDS; xoá volume không gắn.
- Không có playbook: mua Savings Plans hoặc Reserved Instances; xoá dữ liệu, volume, snapshot bằng automation.

Danh mục và lý do: [docs/optimization-playbooks/catalog.md](../optimization-playbooks/catalog.md).

### 10. AI

AI chỉ giải thích finding và playbook. Không có tool nào của trợ lý tạo plan, gửi duyệt, duyệt, yêu cầu execution hay đổi chính sách. Test kiểm danh sách tool của trợ lý không chứa quyền ghi của tính năng này.

## Phạm vi thay thế ADR-0008

ADR-0008 mục "Account khách" ghi: role chỉ đọc. ADR này thay câu đó bằng:

- Role mà cell assume để **đọc** vẫn chỉ đọc, ở mọi chế độ. Chế độ `assisted` thêm quyền `Describe*` vào role telemetry.
- Chỉ khi cell và tenant cùng ở chế độ `managed`, cell mới assume thêm trigger role. Trigger role không có quyền thay đổi tài nguyên.
- Mọi phần còn lại của ADR-0008 giữ nguyên.

`docs/requirements.md` đổi nguyên tắc "sản phẩm không tự thay đổi tài nguyên của khách" thành: mặc định chỉ đọc; thay đổi gián tiếp chỉ có khi khách bật Managed Remediation.

## Hệ quả

- Khách không bật tính năng không thấy thay đổi nào: không quyền mới, không bảng nào được ghi, không route nào đổi hành vi.
- Sản phẩm ở chế độ `managed` không còn là sản phẩm chỉ đọc. Hợp đồng, phạm vi pentest và hồ sơ rủi ro của khách phải phản ánh điều đó ([operating-model.md](../optimization-playbooks/operating-model.md)).
- Mỗi lần kiểm tra hoặc thực thi khởi động một task ingest (khoảng một đến hai phút khởi động). Đổi lại, không có service mới và cách ly tenant bằng IAM được giữ.
- Thư viện playbook là mã nguồn có phiên bản: sửa một playbook là tăng phiên bản, và các plan đã duyệt theo phiên bản cũ phải duyệt lại.
- Thêm năm bảng, một loại yêu cầu duyệt, bốn loại job và một nhánh của state machine.
- Azure và Google Cloud có executor và inspector, kiểm thử bằng server giả lập theo tài liệu. Chưa có lần chạy nào trên cloud thật.

## Phương án đã cân nhắc

| Phương án | Ưu | Nhược | Lý do không chọn |
|---|---|---|---|
| A. Cell assume role có quyền ghi | Đơn giản nhất, không cần template automation | Cell bị chiếm là mất quyền kiểm soát tài nguyên ở mọi account đã kết nối | Trái nguyên tắc đã chốt |
| Chỉ làm C (bàn giao) | Giữ nguyên mô hình chỉ đọc | Đoạn từ duyệt tới thực hiện vẫn thủ công | Làm trước (P0); B là tuỳ chọn |
| Worker assume trigger role | Không cần khởi động task | Worker có quyền vào account khách; ở cell pooled một role dùng chung cho mọi tenant | Phá cách ly bằng IAM của ADR-0014 |
| Service remediation chạy thường trực | Phản hồi nhanh hơn | Thêm một service và chi phí cố định cho mỗi cell | Chưa có số đo cho thấy cần |
| Step Functions gọi thẳng SSM | Không cần code theo dõi | Logic kiểm tra và chính sách phải viết bằng ASL | Trái ADR-0003 |
| Thêm `executing`, `failed` vào `actions` | Ít bảng hơn | Không biểu diễn được thử lại, rollback và kết quả không xác định | Một action có nhiều execution |
| Quy trình duyệt riêng cho execution | Tách bạch | Hai nơi duyệt cùng một việc | Dùng lại maker-checker, gắn mã băm |
| AWS Change Manager làm lớp duyệt | Dịch vụ có sẵn | Đã ngừng nhận khách mới | Không dùng được cho khách mới |

## Điều kiện để chuyển sang "Chấp nhận"

1. Chạy P0 trên account AWS thật: kiểm tra một volume `gp2` và một instance, sinh plan, bàn giao, xác minh sau khi đổi tay.
2. Triển khai `deploy/customer/remediation/aws` trong một account thử, chạy đủ ba playbook managed, kể cả execution bị document từ chối do thiếu tag chấp thuận.
3. Diễn tập kill switch ở cả ba tầng và một execution có kết quả không xác định.
4. Pháp chế xác nhận các điều khoản trong `operating-model.md`.
