# Threat model: Managed Remediation

Phạm vi: chế độ `managed` của Optimization Playbooks ([ADR-0017](../adr/0017-optimization-playbooks.md), [design.md](design.md)). Chế độ `assisted` chỉ thêm quyền đọc; rủi ro của nó nằm ở mục 6.

Phương pháp: STRIDE theo từng ranh giới tin cậy, cộng một phân tích riêng cho trường hợp cell không còn đáng tin.

## 1. Tài sản

| Tài sản | Vì sao quan trọng |
|---|---|
| Tài nguyên của khách (EBS, EC2) | Dừng hoặc sửa sai gây gián đoạn dịch vụ |
| Quyền bắt đầu automation (trigger role) | Là đường duy nhất từ cell tới thay đổi hạ tầng |
| Phê duyệt và chính sách thực thi | Quyết định cái gì được chạy |
| Định nghĩa playbook và document | Quyết định automation làm gì |
| Audit chain | Bằng chứng ai duyệt, ai chạy, chạy gì |
| ExternalId của connection | Một trong hai điều kiện để assume trigger role |

## 2. Tác nhân

| Tác nhân | Khả năng |
|---|---|
| T1. Người dùng tenant có vai trò hợp lệ | Dùng API trong quyền của mình; có thể cố vượt quyền |
| T2. Người dùng tenant khác (cell pooled) | Có phiên hợp lệ ở tenant của họ |
| T3. Kẻ tấn công chiếm một thành phần của cell | Chạy code trong một task: API, worker, ingest hoặc remediation |
| T4. Kẻ tấn công chiếm toàn bộ cell | Đọc ghi database, giữ mọi role của cell |
| T5. Người trong nội bộ nhà cung cấp | Sửa mã nguồn, playbook tích hợp sẵn, hoặc cấu hình cell |
| T6. Bên thứ ba biết ExternalId | Không có danh tính của cell |

## 3. Ba lớp kiểm soát

| Lớp | Ở đâu | Đứng vững trước |
|---|---|---|
| L1. Ứng dụng | API: RBAC, maker-checker, `plan_hash`, chính sách, kill switch, khoá tài nguyên | T1, T2 |
| L2. Cell | Tách role IAM; engine kiểm lại mọi điều kiện; idempotency; audit | T3 |
| L3. Account khách | Trigger role, document, role thực thi, kill switch, `aws:approve`, CloudTrail, SCP | T3, T4, T5, T6 |

Nguyên tắc thiết kế: **không có kiểm soát nào ở L1 và L2 là kiểm soát cuối cùng.** Mỗi mối đe doạ nghiêm trọng phải có một kiểm soát ở L3.

## 4. Mối đe doạ và kiểm soát

### 4.1 Cell bị xâm nhập

| # | Tình huống | Hậu quả nếu không có kiểm soát | Kiểm soát | Rủi ro còn lại |
|---|---|---|---|---|
| C1 | T3 chiếm task `api` hoặc `worker` | Giả mạo phê duyệt trong database rồi yêu cầu execution | L2: hai task này không có quyền nào vào account khách; chúng chỉ khởi động state machine. L3: mọi kiểm soát của mục 5 | Kẻ tấn công ghi được database nên **tạo được execution hợp lệ về mặt dữ liệu**. Phạm vi bị giới hạn bởi L3 |
| C2 | T3 chiếm task `ingest` (ví dụ qua file export độc hại) | Dùng quyền của ingest để kích hoạt | L2: role ingest không assume được `ct-remediation-trigger*`; test IaC kiểm điều này. Trigger role của khách chỉ tin role remediation | Kẻ tấn công vẫn ghi được database (C1) |
| C3 | T3 chiếm task remediation | Gọi thẳng `StartAutomationExecution` với tham số tuỳ ý | L3: chỉ các phiên bản document đã ghim; document kiểm tham số, tag chấp thuận, trạng thái, kill switch | Chạy được các automation đã duyệt trên **tài nguyên khách đã gắn tag chấp thuận** |
| C4 | T4 chiếm toàn bộ cell | Như C3, cộng xoá dấu vết trong database | L3 như C3. Audit: bản xuất sang kho WORM mỗi giờ; CloudTrail của khách ghi mọi lần `AssumeRole` và `StartAutomationExecution`, ngoài tầm với của cell | Như C3. Sự kiện audit chưa kịp xuất có thể không được ghi; CloudTrail của khách vẫn có |
| C5 | T4 dừng mọi instance có tag chấp thuận cùng lúc | Gián đoạn hàng loạt ở môi trường không phải production | L3: `aws:approve` (nếu bật) buộc người của khách duyệt từng execution; alarm EventBridge trên số execution; SCP giới hạn Region. L1/L2: giới hạn đồng thời và theo ngày (không đứng vững trước T4) | Khi không bật `aws:approve`, phạm vi tối đa là **mọi tài nguyên có tag chấp thuận, với đúng các hành động của document**. Khách quyết định phạm vi này bằng cách gắn tag |

**Phạm vi ảnh hưởng tối đa khi cell bị chiếm hoàn toàn**, với template mặc định:

- Hành động: đổi volume `gp2` sang `gp3` với IOPS và throughput trong giới hạn của document; đổi ngược lại; dừng và bật instance; tạo snapshot.
- Tài nguyên: chỉ những volume và instance mang tag chấp thuận (`ct:remediation = allowed`), không mang tag bảo vệ, trong account và Region đã triển khai template.
- Không thể: xoá bất cứ thứ gì, terminate instance, đổi security group, đọc dữ liệu, tạo tài nguyên ngoài snapshot, đụng tới tài nguyên không có tag.
- Hậu quả xấu nhất: gián đoạn các instance đã được khách đánh dấu là chấp nhận dừng tự động, và chi phí snapshot. Cả hai đều khôi phục được.

### 4.2 Vượt quyền giữa các tenant

| # | Tình huống | Kiểm soát |
|---|---|---|
| X1 | T2 đọc hoặc sửa plan, execution của tenant khác qua API | L1: tenant lấy từ phiên; RLS trên mọi bảng mới; `migrate up` từ chối bảng thiếu RLS; test cách ly cho mọi route |
| X2 | Job của tenant A xử lý dữ liệu tenant B | L2: tenant lấy từ bản ghi job; engine chạy trong `db.InTenant`; state machine nhận `tenant_id` và chọn role theo tenant |
| X3 | Tenant A khai báo connection tới account của tenant B | L3: trigger role của B chỉ tin role remediation của tenant B (cell pooled) và ExternalId của connection của B. A không biết ExternalId đó và không có role đó |
| X4 | Lỗi ứng dụng làm lẫn tenant ở cell pooled | L2: role remediation riêng cho từng tenant, trigger role tin đúng role đó. Lỗi ứng dụng không vượt được IAM |
| X5 | Confused deputy: bên thứ ba dụ cell assume trigger role của họ | L3: ExternalId sinh ở server, riêng từng connection, tối thiểu 32 ký tự ngẫu nhiên. Cell chỉ assume role có tiền tố `ct-remediation-trigger` |
| X6 | T6 biết ExternalId | L3: trust policy còn yêu cầu principal là role remediation của cell. Runbook: xoay ExternalId bằng cách tạo connection mới |

### 4.3 Sửa tham số sau phê duyệt

| # | Tình huống | Kiểm soát |
|---|---|---|
| P1 | T1 tạo plan mới với tham số khác sau khi đã được duyệt | L1: plan bất biến; plan mới đưa action về `proposed` và xoá phê duyệt; `approved_plan_hash` phải bằng mã băm của plan hiện tại |
| P2 | Sửa plan trong lúc chờ duyệt | L1: không tạo được plan khi `pending_approval`; khi duyệt, hệ thống so mã băm trong yêu cầu với plan hiện tại |
| P3 | Sửa trực tiếp dòng plan trong database (T3, T4) | L2: engine tính lại `plan_hash` từ nội dung và so với `approved_plan_hash`. L3: document kiểm tham số theo `allowedPattern` và giới hạn giá trị; tham số ngoài giới hạn bị từ chối bất kể database nói gì |
| P4 | Tài nguyên đổi giữa lúc duyệt và lúc chạy (TOCTOU) | L2: cổng 2 so trạng thái thật với `change.before`. L3: document kiểm lại loại volume và trạng thái instance ngay trước khi đổi |
| P5 | Dùng phê duyệt cũ | L1/L2: `approved_until`; chính sách giới hạn hạn tối đa 30 ngày |
| P6 | Người duyệt không thấy đúng nội dung sẽ chạy | L1: tóm tắt yêu cầu duyệt dựng từ plan (playbook, phiên bản, tài nguyên, thay đổi trước và sau); mã băm hiển thị ở cả yêu cầu duyệt và bản bàn giao |

### 4.4 Giả mạo playbook

| # | Tình huống | Kiểm soát |
|---|---|---|
| G1 | T5 sửa playbook tích hợp sẵn mà không tăng phiên bản | Test bảng mã băm vàng: đổi nội dung mà giữ phiên bản làm CI thất bại. Plan lưu `playbook_hash`; engine từ chối khi khác |
| G2 | T5 hoặc T4 đổi ánh xạ automation để gọi document khác | L3: trigger role chỉ cho các ARN document trong template của khách; document khác bị IAM từ chối |
| G3 | T1 đăng ký playbook của khách trỏ tới document nguy hiểm | L1: cần `remediation:manage`; chạy managed cần luật nêu `id@phiên bản`, và phiên bản chính sách cần người thứ hai duyệt. L3: document nào tồn tại và làm gì là do khách quyết định; trigger role phải được khách cấp quyền cho document đó |
| G4 | Chèn nội dung qua placeholder của playbook của khách | Placeholder chỉ thay bằng tham số đã kiểm theo mẫu; không có biểu thức; bản bàn giao là Markdown tải về dạng attachment với `nosniff`; giao diện hiển thị dạng văn bản |
| G5 | Khách sửa document sau khi kết nối | Hợp lệ: document thuộc khách. Phiên bản mới không chạy được cho tới khi khách cập nhật trigger role và connection. Phiên bản được ghi trong bằng chứng của execution |
| G6 | T5 phát hành image có engine bỏ qua cổng 2 | Chuỗi cung ứng của ADR-0008 (image ghim digest, CI có cổng). L3 vẫn giới hạn phạm vi như C3 |

### 4.5 Replay execution

| # | Tình huống | Kiểm soát |
|---|---|---|
| R1 | Job `playbook.execute` chạy hai lần | L2: chuyển trạng thái có điều kiện; `client_token` cố định cho execution; `Lookup` theo tag trước khi `Start` |
| R2 | Gửi lại yêu cầu execution | L1: unique `(plan, kind, attempt)`; khoá tài nguyên; action đã `implemented` thì không nhận `apply` nữa |
| R3 | T3 gọi lại `StartAutomationExecution` với token mới | L3: document kiểm trạng thái. Volume đã là `gp3` thì bước kiểm `gp2` thất bại; instance đã dừng thì bước kiểm `running` thất bại. Replay của `apply` không có tác dụng |
| R4 | T3 phát lại rollback (bật instance, đổi về `gp2`) nhiều lần | L3: document rollback kiểm trạng thái hiện tại; EBS giới hạn 4 lần sửa mỗi 24 giờ. Còn lại: dao động trạng thái trong giới hạn đó trên tài nguyên có tag chấp thuận. Kill switch phía khách chặn ngay |
| R5 | Dùng lại ý định cũ sau khi phê duyệt hết hạn | L2: cổng 2 kiểm hạn. L3: không có khái niệm hạn; xem C3 |

### 4.6 Lạm dụng role thực thi

| # | Tình huống | Kiểm soát |
|---|---|---|
| E1 | Trigger role tự dùng role thực thi cho việc khác | `iam:PassRole` chỉ với `ssm.amazonaws.com`; role thực thi chỉ tin `ssm.amazonaws.com` với `aws:SourceAccount` và `aws:SourceArn` là automation execution của chính account đó |
| E2 | Bắt đầu document khác của AWS (`AWS-*`) bằng role thực thi | Trigger role không có quyền trên document đó. Role thực thi chỉ có năm action ghi, có điều kiện tag |
| E3 | Leo thang: sửa IAM, tạo role | Không role nào trong template có action `iam:*` ngoài `PassRole` đã giới hạn. Test kiểm danh sách action của template |
| E4 | Gỡ tag bảo vệ rồi chạy | Role thực thi chỉ có `ec2:CreateTags` khi tạo snapshot (`ec2:CreateAction = CreateSnapshot`); không có `DeleteTags` |
| E5 | Role thực thi quá rộng do khách tự sửa | Trách nhiệm của khách; runbook khuyến nghị permissions boundary và IAM Access Analyzer |
| E6 | Trigger role bị dùng từ ngoài cell | Trust policy: đúng ARN role remediation của cell và ExternalId. Tuỳ chọn: điều kiện `aws:SourceVpce` hoặc dải IP của cell |

### 4.7 Còn lại theo STRIDE

| Loại | Tình huống | Kiểm soát |
|---|---|---|
| Spoofing | Giả phiên người dùng | SSO, cookie `HttpOnly`, CSRF (ADR-0008) |
| Tampering | Sửa chính sách để mở rộng phạm vi | Maker-checker cho mọi phiên bản liên quan `managed`; audit |
| Repudiation | Chối đã duyệt hoặc đã chạy | Audit chain có actor, `plan_hash`, `external_id`; bản WORM; CloudTrail của khách |
| Information disclosure | Bằng chứng execution lộ dữ liệu | Facts chỉ gồm cấu hình và tag; không có nội dung dữ liệu. ExternalId chỉ hiện một lần và không vào audit |
| Denial of service | Tạo hàng loạt plan để khởi động task | Một plan đang `inspecting` cho mỗi action; một action mở cho mỗi finding; giới hạn tốc độ của WAF |
| Elevation of privilege | Analyst tự chạy | `actions:execute` chỉ ở vai trò Operations; test ma trận quyền |
| AI | Prompt injection khiến trợ lý kích hoạt thay đổi | Trợ lý không có tool ghi nào; test kiểm; trạng thái nghiệp vụ không bao giờ lấy từ output của model |

## 5. Kiểm soát cưỡng chế độc lập trong account khách

Các kiểm soát dưới đây giữ nguyên hiệu lực khi cell bị chiếm hoàn toàn, vì cell không có quyền sửa bất kỳ thứ nào trong số đó.

| Kiểm soát | Cơ chế | Chặn được |
|---|---|---|
| Danh sách automation | Chính sách của trigger role liệt kê ARN `automation-definition/<tên>:<phiên bản>` | Chạy document khác hoặc phiên bản chưa được khách chấp nhận |
| Kiểm tham số | `allowedPattern`, `allowedValues`, giới hạn số trong document | Tham số tuỳ ý: ID không đúng định dạng, IOPS ngoài khoảng |
| Chấp thuận theo tài nguyên | Document kiểm tag `ct:remediation = allowed`; role thực thi có điều kiện `aws:ResourceTag` | Tác động tới tài nguyên khách chưa đánh dấu |
| Bảo vệ theo tài nguyên | `Deny` khi có tag `ct:protect` | Tác động tới tài nguyên khách muốn loại trừ, kể cả khi lỡ gắn tag chấp thuận |
| Kiểm trạng thái | Bước `aws:assertAwsResourceProperty` trước khi đổi | Replay, thay đổi lên tài nguyên đã ở trạng thái khác |
| Kill switch | SSM parameter mà document đọc ở bước đầu; cell không có quyền ghi parameter | Mọi execution mới, trong vài giây |
| Phê duyệt phía khách | Bước `aws:approve` với principal IAM của khách | Mọi execution không được người của khách duyệt |
| Giới hạn action | Role thực thi chỉ có `ModifyVolume`, `StopInstances`, `StartInstances`, `CreateSnapshot`, `CreateTags` có điều kiện | Xoá, terminate, IAM, mạng |
| Giới hạn Region và account | Template triển khai theo Region; SCP của tổ chức | Lan sang Region hoặc account khác |
| Thu hồi | Xoá stack, hoặc gỡ trust của trigger role | Mọi truy cập, ngay lập tức |
| Phát hiện | CloudTrail (`AssumeRole`, `StartAutomationExecution`, `ModifyVolume`, `StopInstances`); EventBridge "EC2 Automation Execution Status-change"; alarm trên số execution | Phát hiện hoạt động bất thường mà không dựa vào log của cell |

Khuyến nghị cho khách có yêu cầu tuân thủ cao:

1. Bật `aws:approve` cho mọi document: phê duyệt của sản phẩm trở thành đề xuất, và quyết định cuối nằm ở người của khách.
2. Chỉ gắn tag chấp thuận trong account không phải production.
3. Tạo alarm khi số execution trong một giờ vượt ngưỡng.
4. Đặt permissions boundary cho role thực thi.

## 6. Chế độ `assisted`

| Mối đe doạ | Kiểm soát |
|---|---|
| Quyền đọc mở rộng làm lộ thêm metadata | Chỉ `Describe*` về cấu hình và tag; không đọc dữ liệu; test template kiểm không có action ghi |
| Bản bàn giao bị sửa trước khi tới người thực hiện | Bản bàn giao ghi `plan_hash`; người thực hiện đối chiếu với màn hình của sản phẩm |
| Khách làm khác plan | Xác minh sau thay đổi so trạng thái thật với `change.after` và báo khi lệch |
| Plan dựa trên trạng thái cũ | Bản bàn giao ghi thời điểm kiểm tra; các bước thủ công bắt đầu bằng lệnh kiểm lại trạng thái |

## 7. Rủi ro còn lại được chấp nhận

| Rủi ro | Lý do chấp nhận | Điều kiện |
|---|---|---|
| Cell bị chiếm chạy được automation đã ghim trên tài nguyên có tag chấp thuận | Đây là bản chất của uỷ quyền kích hoạt; phạm vi do khách đặt và khôi phục được | Ghi rõ trong hợp đồng và runbook; khuyến nghị `aws:approve` |
| Role remediation cũng đọc được qua role chỉ đọc của khách | Engine phải đọc trạng thái tài nguyên ngay trước và sau khi kích hoạt | Chiều ngược lại bị chặn: role đọc bị Deny trên trigger role. Cell trên Azure và Google Cloud không có `managed` |
| Trigger account của Google Cloud bắt đầu được mọi workflow trong project chứa workflow | Workflows không có IAM theo từng workflow | Đặt workflow trong project riêng (`workflow_project` của connection) |
| Không phát hiện được Terraform khi không có tag | Không có nguồn dữ liệu | Chính sách cho khai báo tag; mặc định chặn tài nguyên có tag IaC |
| Sự kiện audit chưa xuất có thể mất khi database bị phá | Khoảng xuất một giờ | CloudTrail của khách là nguồn độc lập |

## 8. Kiểm thử bảo mật

| Kiểm thử | Vị trí |
|---|---|
| Mọi route mới từ chối khi thiếu quyền, và kiểm quyền trước khi đọc input | `internal/httpapi/remediation_test.go`, `service_routes_test.go` |
| Cách ly tenant của plan, execution, chính sách, connection | `internal/remediation/remediation_integration_test.go` |
| Sửa plan sau phê duyệt bị từ chối ở cả ba điểm | như trên |
| Người đề xuất không tự duyệt; người tạo chính sách không tự duyệt | như trên |
| Engine chặn khi: kill switch, hết hạn, ngoài cửa sổ, drift, playbook đổi mã băm | `internal/remediation/remediation_integration_test.go` |
| Hai lần `Advance` đồng thời chỉ bắt đầu một automation | như trên |
| Template phía khách: danh sách action đúng bằng danh sách cho phép; role đọc không có action ghi; trigger role không có action thay đổi tài nguyên | `internal/archtest/templates_test.go` |
| Role ingest và worker không có quyền assume trigger role | `infra/modules/cell/tests/cell.tftest.hcl` |
| Trợ lý không có tool ghi | `internal/assistant` |
| Mã băm vàng của thư viện playbook | `internal/playbook/playbook_test.go` |
| `managed` bị từ chối ở cell trên Azure và Google Cloud | `internal/platform/config/cloud_test.go`, test của module `cell-azure` và `cell-gcp` |

Phạm vi pentest (`docs/pentest-scope.md`) thêm các route của tính năng và, ở môi trường thử có chế độ `managed`, một account AWS thử chứa template phía khách.
