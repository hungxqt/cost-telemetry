# Runbook: trợ lý AI

Phạm vi: bật, kiểm tra và vận hành trợ lý AI của một cell (Giai đoạn 5, F14, ADR-0006). AI là tuỳ chọn. Khi tắt, mọi chức năng FinOps khác vẫn chạy và màn Trợ lý báo chưa bật.

## 1. Cách hoạt động

1. Người dùng hỏi ở màn Trợ lý (`#/assistant`). API chạy lớp kiểm tất định. Câu có dấu hiệu prompt injection, SQL, secret hoặc tenant khác được trả lời từ chối ngay, không gọi model, và được ghi audit `assistant.question_blocked`.
2. Câu hợp lệ được ghi cùng một tin nhắn `pending` và job `assistant.answer`.
3. Service `agent` (`cmd/agent`) gọi Bedrock Converse trong Region của cell, với guardrail của cell. Model chỉ đọc số liệu qua tool, và tool chỉ trả dữ liệu người hỏi được xem.
4. Mọi con số trong câu trả lời phải có trong kết quả tool. Không khớp thì model được sửa tối đa 2 lần; sau đó câu trả lời bị từ chối.
5. Mỗi câu hỏi ghi một dòng `ct.assistant_usage` (model, token, chi phí ước tính, độ trễ, kết quả). Quản trị tenant xem tổng ở `GET /api/v1/admin/assistant/usage`.

## 2. Bật AI cho một cell

1. **Chọn model in-Region (D3).** Ở `ap-southeast-1` dùng Claude Sonnet 5 gọi in-Region. Lấy model ID chính xác trong Bedrock console (Model catalog) hoặc bằng `aws bedrock list-foundation-models --region <region>`. Không dùng inference profile Geo hoặc Global khi chưa có phê duyệt bằng văn bản của khách.
2. **Cho account dùng được model.** Bedrock bật model của bên thứ ba ở lần gọi đầu tiên, và lần gọi đó cần quyền AWS Marketplace (`aws-marketplace:Subscribe`, `Unsubscribe`, `ViewSubscriptions`). Task role của `agent` cố ý không có quyền này. Vì vậy, một operator có quyền Marketplace gọi model một lần trước, ví dụ trong playground của console. Một số model Anthropic còn cần gửi form use case một lần cho account hoặc organization; console hiện form này khi cần. Xem [Request access to models](https://docs.aws.amazon.com/bedrock/latest/userguide/model-access.html).
3. **Lấy giá token** của model ở Region đó từ [Amazon Bedrock Pricing](https://aws.amazon.com/bedrock/pricing/). Giá chỉ dùng để ước tính chi phí và áp trần ngân sách; thiếu giá thì không có ước tính và không áp trần.
4. **Đặt biến `ai` của stack** (`infra/stacks/cell/env/<env>.tfvars`, hoặc biến `CT_AI` của GitHub environment khi deploy bằng workflow):

   ```hcl
   ai = {
     enabled               = true
     model_id              = "<in-region-model-id>"
     price_input_per_mtok  = "<price-per-million-input-tokens>"
     price_output_per_mtok = "<price-per-million-output-tokens>"
     user_daily_questions  = 50
     tenant_monthly_budget = "<monthly-ai-budget>"
   }
   ```

   Terraform khi đó tạo:
   - guardrail `<cell>-assistant` (mã hoá bằng key của cell) và một version của nó;
   - task definition và ECS service `agent`;
   - endpoint `bedrock-runtime` khi cell không có NAT;
   - quyền `bedrock:InvokeModel` chỉ trên ARN của model đã chọn.

   `stg` và `prod` không cho tắt guardrail.
5. **Deploy**, rồi chạy bộ đánh giá với model thật (mục 3). Chỉ báo cho người dùng khi bộ này đạt.

Dùng profile Geo hoặc Global (không khuyến nghị): đặt `model_id` là ARN hoặc ID của profile và `cross_region_approval_ref` là mã hồ sơ phê duyệt. Thiếu một trong hai thì `agent` và `api` từ chối khởi động.

## 3. Bộ đánh giá

Bộ câu hỏi chuẩn nằm ở `internal/assistant/testdata/eval.yaml` và được nhúng vào binary. CI chạy bộ này với model giả. Với model thật, chạy một task `agent` một lần với lệnh `agent eval`:

```sh
aws ecs run-task --cluster <cluster-name> --task-definition <agent-task-definition-arn> --launch-type FARGATE \
  --network-configuration "awsvpcConfiguration={subnets=[<private-subnet-ids>],securityGroups=[<task-security-group-id>],assignPublicIp=DISABLED}" \
  --overrides '{"containerOverrides":[{"name":"agent","command":["/usr/local/bin/agent","eval","-tenant","<tenant-id>"]}]}'
```

- Tenant phải có dữ liệu chi phí. Bộ đánh giá chạy với quyền của `finops_analyst` và `approver`.
- Mặc định cần đạt 90% (`-min-pass`). Task thoát với mã khác 0 khi không đạt; từng câu sai được ghi log `evaluation case failed`.
- Mỗi lần chạy tốn token, khoảng 14 câu hỏi.
- Chạy lại bộ này mỗi khi đổi model, prompt (`PromptVersion` trong `internal/assistant/agent.go`) hoặc tool.

## 4. Giới hạn và chi phí

| Giới hạn | Thiết lập | Khi chạm |
|---|---|---|
| Số câu mỗi người mỗi ngày UTC | `user_daily_questions` (mặc định 50) | API trả 429; người dùng hỏi lại hôm sau |
| Chi phí ước tính mỗi tenant mỗi tháng | `tenant_monthly_budget` | API trả 429 cho mọi người trong tenant tới tháng sau |
| Vòng tool mỗi câu hỏi | `CT_AI_MAX_TOOL_ROUNDS` (mặc định 6) | Câu trả lời bị từ chối, lý do `max_rounds` |
| Thời gian mỗi câu hỏi | 90 giây | Câu trả lời `failed`; job được thử lại tối đa 1 lần |

Chi phí ước tính = token vào × giá vào + token ra × giá ra, tính bằng decimal. Đây là ước tính; số chính xác nằm trong hoá đơn AWS của account chạy cell.

## 5. Xử lý sự cố

| Triệu chứng | Kiểm tra |
|---|---|
| Màn Trợ lý báo chưa bật | `GET /api/v1/assistant/status` trả `enabled: false`: biến `ai.enabled` chưa bật, hoặc task `api` chưa nhận cấu hình mới |
| Câu hỏi đứng ở trạng thái đang trả lời | Service `agent` có chạy không (`aws ecs describe-services --services agent`). Log `agent started` cho biết model, Region và guardrail. Không có log thì xem lỗi khởi động: chính sách Region sai thì `agent` thoát với `invalid AI policy` |
| Câu trả lời `failed` với `model_error: AccessDeniedException` | Model chưa được bật trong account (mục 2, bước 2), sai model ID, hoặc model không có ở Region |
| `model_error: ThrottlingException` | Hạn mức token của account ở Region đó thấp. Xem Service Quotas của Bedrock; giảm `user_daily_questions` trong lúc chờ tăng quota |
| Nhiều câu `refused` với lý do `unverified_numbers` | Model đưa số không có trong kết quả tool. Xem `reason` trong `ct.assistant_usage`, rồi thêm câu tương tự vào bộ đánh giá trước khi sửa prompt |
| Câu trả lời bị guardrail chặn | Kết quả `refused`, lý do `guardrail`. Nếu chặn nhầm nhiều, xem lại bộ lọc trong `infra/modules/cell/ai.tf` |

## 6. Dữ liệu và quyền riêng tư

- Prompt chỉ chứa câu hỏi, lịch sử gần nhất của hội thoại và kết quả tool đã tổng hợp. Prompt không chứa dòng CUR hay dữ liệu thô.
- Hội thoại thuộc một người dùng. Người khác trong tenant không đọc được; quản trị chỉ xem số liệu dùng.
- Bedrock model invocation logging là thiết lập theo account và mặc định tắt. Nếu khách bật, chỉ bật metadata, không ghi nội dung prompt và câu trả lời (ADR-0006, quy tắc 6).
- Tắt AI: đặt `ai.enabled = false` rồi deploy. Service `agent`, guardrail và quyền Bedrock bị xoá; hội thoại cũ vẫn nằm trong DB.
