# ADR-0006: AI agent viết bằng Go trên Bedrock Converse, chính sách Region theo deployment

- Trạng thái: Đề xuất (phần ngôn ngữ và nguyên tắc data residency đã chốt qua D1 và D2)
- Ngày: 2026-12-24

## Bối cảnh

- Trợ lý AI giải thích số liệu, anomaly và finding, và trả lời câu hỏi.
- Khách tuân thủ yêu cầu biết dữ liệu được xử lý ở đâu, có lọc thông tin cá nhân, có giới hạn chi phí và có audit.
- Backend chỉ dùng Go (ADR-0009). Không dùng Python hay agent framework có sẵn.

## Quyết định

### Kiến trúc

1. Module `internal/assistant` là nơi duy nhất gọi `bedrockruntime`; test kiến trúc chặn import ở nơi khác. Entrypoint `cmd/agent` xử lý job hỏi đáp và phân tích từ hàng đợi (ADR-0003).
2. **Vòng lặp agent tự viết, giữ ở mức đơn giản:**
   - Gửi `Converse` kèm system prompt, lịch sử và `toolConfig`.
   - Nếu model yêu cầu tool, gọi tool trong Go, trả `toolResult` và lặp lại.
   - Dừng khi có câu trả lời cuối, hoặc khi chạm trần số vòng tool, trần token hay timeout.
   Không xây framework tổng quát.
3. **Structured output** dùng một tool "nộp câu trả lời" có JSON schema chặt. Go kiểm schema trước khi chấp nhận kết quả.
4. **Tool:**
   - Mỗi tool là một hàm Go có tên, mô tả, JSON schema đầu vào và quyền cần có.
   - Tool chạy trong transaction của tenant lấy từ job, không bao giờ lấy từ output của model. Tool kiểm quyền RBAC của người hỏi.
   - Tool chỉ đọc qua semantic layer (ADR-0002). Mọi con số do Go hoặc SQL tính.
5. **Lịch sử hội thoại** lưu trong PostgreSQL (bảng có RLS) và được cắt theo trần token của prompt.
6. **Đo và audit:**
   - Mỗi lượt ghi model, prompt version, token vào và ra, chi phí ước tính, độ trễ, số vòng tool và các tool đã gọi.
   - Span OpenTelemetry cho từng lời gọi model và từng tool.
   - Bedrock invocation logging chỉ ghi metadata.
7. **Độ bền lời gọi:**
   - Timeout theo prompt.
   - Retry chỉ cho lỗi tạm thời (throttling, 5xx), có backoff, tối đa 3 lần.
   - Hủy theo `context` khi job bị dừng.

### Data residency

8. Mặc định chỉ gọi model trong Region đã cấu hình (`CT_AI_REGION`).
9. Inference profile cross-Region hoặc global, hay identifier không xác định được Region xử lý, chỉ được chấp nhận khi có cả `CT_AI_ALLOW_CROSS_REGION=true` và `CT_AI_CROSS_REGION_APPROVAL_REF` trỏ tới hồ sơ phê duyệt.
10. **Không tự động fallback.** Không đổi sang model, profile hay Region khác khi lỗi. Cấu hình sai thì `cmd/agent` từ chối khởi động.
11. Ở `stg` và `prod`, AI bật thì bắt buộc có Bedrock Guardrails (`CT_AI_GUARDRAIL_ID`, `CT_AI_GUARDRAIL_VERSION`).
12. **AI tắt** (`CT_AI_ENABLED=false`) là cấu hình hợp lệ. Mọi chức năng FinOps cốt lõi vẫn chạy; chỉ các tính năng giải thích và hỏi đáp bị ẩn.

### Bảo vệ nội dung

13. Lớp kiểm tất định chạy trước khi gọi model, không tốn token: chặn prompt injection, yêu cầu SQL hoặc schema, hỏi về tenant khác, secret.
14. Bedrock Guardrails trên input và output: lọc PII, chủ đề cấm, contextual grounding.
15. Prompt chỉ chứa số liệu đã tổng hợp và văn bản đã duyệt. Không gửi dòng CUR, Flow Logs hay dữ liệu thô.
16. Bước kiểm sau trả lời đối chiếu mọi con số trong câu trả lời với kết quả tool. Lệch thì trả lại model sửa, hoặc trả lời theo quy tắc.

### Chất lượng

17. Bộ câu hỏi chuẩn kèm đáp án chạy trong CI với model giả, và chạy định kỳ với model thật. Đổi prompt hoặc model phải đạt ngưỡng của bộ này.

## Đã có ở Giai đoạn 0

`internal/assistant/policy.go` phân loại model identifier (in-Region, cross-Region, không xác định) và áp dụng quy tắc 8 tới 12. `cmd/agent` từ chối khởi động khi chính sách không hợp lệ.

## Hệ quả

- Đổi model hay Region là thay đổi cấu hình, không phải sửa code.
- Khi Region yêu cầu không có model phù hợp, tính năng AI tắt cho deployment đó thay vì gửi dữ liệu ra ngoài Region.
- Đội phải tự bảo trì vòng lặp agent và lớp structured output. Đổi lại, toàn bộ hành vi nằm trong một module nhỏ, có test.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Agent framework của ngôn ngữ khác | Thêm runtime backend thứ hai (trái ADR-0009) |
| Tự xây framework agent tổng quát | Vượt nhu cầu; một vòng lặp đơn giản là đủ |
| Global inference làm mặc định | Dữ liệu có thể được xử lý ngoài Region đã duyệt |
| Amazon Bedrock AgentCore Runtime | Thêm phụ thuộc managed; cần đánh giá Region và chi phí. Xem lại sau Giai đoạn 5 |
