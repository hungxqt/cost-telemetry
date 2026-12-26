# Báo cáo Giai đoạn 5: trợ lý AI

Ngày: 2026-12-25. Phạm vi theo `docs/roadmap.md`, Giai đoạn 5, với lựa chọn D3 đã thống nhất:

- Model: Claude Sonnet 5, gọi in-Region ở `ap-southeast-1`.
- Không gọi cross-Region hay Global nếu chưa có phê duyệt bằng văn bản.
- AI là tuỳ chọn và mặc định tắt.

## 1. Tóm tắt

Phần hỏi đáp đã xong và được kiểm ở local và CI với model giả. Chưa gọi Bedrock thật. Embedding và hybrid search (ADR-0005) để sau. Ba tiêu chí hoàn thành:

| Tiêu chí | Trạng thái |
|---|---|
| Bộ đánh giá đạt ngưỡng | **Đạt một phần.** Bộ 14 câu (tiếng Việt và tiếng Anh) chạy trong CI với model giả: các câu bị lớp kiểm chặn đạt mà không gọi model; cách chấm điểm có test. Lệnh `agent eval` chạy bộ này với model thật, ngưỡng 90%. **Chưa chạy với model thật** vì cần account đã bật model |
| Không câu trả lời nào có số không đến từ tool | Đạt trong test. Mọi con số trong câu trả lời phải trùng một số trong kết quả tool. Lệch thì gửi lại model (tối đa 2 lần), rồi từ chối. Test có model bịa số: lần đầu bị gửi lại, lần cuối bị từ chối |
| Không gọi model ngoài Region đã cấu hình | Đạt. Chính sách Region chặn profile cross-Region và Global khi thiếu phê duyệt. Identifier có tiền tố profile (`global.`, `apac.`, `eu.`, …) luôn bị coi là cross-Region; `agent` và `api` từ chối khởi động khi cấu hình sai. IAM chỉ cho `bedrock:InvokeModel` trên ARN của model in-Region đã chọn (test Terraform). Cell không có NAT gọi Bedrock qua endpoint `bedrock-runtime` trong VPC |

## 2. Đã làm

| Hạng mục | Nội dung | Vị trí |
|---|---|---|
| Schema | Migration `00006`: `assistant_conversations`, `assistant_messages` (giữ quyền của người hỏi trên tin nhắn `pending`), `assistant_usage`; đều có RLS | `internal/db/migrations` |
| Lớp kiểm tất định | Chạy trước mọi lời gọi model. Chặn prompt injection, yêu cầu SQL hoặc schema, secret, hỏi về tenant khác, câu rỗng, câu dài quá 2.000 byte. Có mẫu tiếng Việt và tiếng Anh | `internal/assistant/guard.go` |
| Tool | `cost_query`, `cost_compare`, `dimension_values`, `list_anomalies`, `budget_status`, `list_findings`. Đọc qua semantic layer và service sẵn có, trong tenant của job. Mỗi tool kiểm quyền của người hỏi; tool bị từ chối trả lỗi cho model | `internal/assistant/tools.go` |
| Vòng lặp agent | Converse với `ToolChoice` = Any. Câu trả lời cuối qua tool `submit_answer` có schema. `Temperature` 0, tối đa 6 vòng tool, timeout 90 giây. Retry throttling và 5xx tối đa 3 lần. Guardrail của cell áp cho mọi lời gọi | `internal/assistant/agent.go` |
| Kiểm số | Đọc số theo cách viết tiếng Anh và tiếng Việt; bỏ qua ngày, năm 2000–2100 và số nguyên 0–10 | `internal/assistant/guard.go` |
| Giới hạn | Số câu mỗi người mỗi ngày (mặc định 50); trần chi phí ước tính mỗi tenant mỗi tháng (cần giá token). Chạm giới hạn thì API trả 429. Job trả lời chỉ thử lại 1 lần vì mỗi lần tốn token | `internal/assistant/service.go` |
| Đo và audit | Mỗi câu hỏi ghi model, Region, prompt version, token, chi phí ước tính (decimal), độ trễ, số vòng, tool đã gọi, kết quả. Tool đã gọi được lưu làm trích dẫn của câu trả lời. Audit `assistant.question_blocked` và `assistant.<kết quả>` | `ct.assistant_usage`, `internal/audit` |
| Bộ đánh giá | 14 câu, nhúng vào binary; `agent eval -tenant <tenant-id> [-min-pass 90]` | `internal/assistant/testdata/eval.yaml`, `cmd/agent` |
| Quyền | `assistant:use` cho mọi vai trò; `assistant:usage` cho `tenant_admin` | `internal/rbac` |
| API | `GET /assistant/status`, `POST /assistant/questions` (202, hoặc 200 khi từ chối ngay, 429 khi chạm giới hạn), `GET /assistant/conversations`, `GET /assistant/conversations/{id}`, `GET /admin/assistant/usage` | `internal/httpapi/assistant.go`, OpenAPI 0.6.0 |
| SPA | Màn Trợ lý: danh sách hội thoại, hỏi, chờ câu trả lời, hiện tool đã dùng; báo rõ khi AI chưa bật | `web/src/pages/AssistantPage.tsx` |
| Terraform | Biến `ai_*` (mặc định tắt). Khi bật: guardrail mã hoá bằng key của cell, ECS service `agent`, endpoint `bedrock-runtime` khi không có NAT, quyền Bedrock tối thiểu. `stg` và `prod` không cho tắt guardrail. Stack có biến `ai`; workflow deploy nhận `CT_AI` | `infra/modules/cell/ai.tf`, `infra/stacks/cell` |
| Tài liệu | Runbook bật AI, chạy đánh giá, giới hạn, xử lý sự cố; ghi chú triển khai trong ADR-0006 | `docs/runbooks/assistant.md`, `docs/adr/0006-llm-access.md` |

## 3. Kiểm thử

| Kiểm thử | Nội dung |
|---|---|
| Integration trợ lý | PostgreSQL thật, model giả theo kịch bản: (1) hỏi tạo tin nhắn `pending` và job; (2) worker gọi `cost_compare` và `list_findings`; người hỏi là viewer không có quyền finding nên tool thứ hai trả lỗi; câu trả lời có số tiếng Việt `1.234,57` khớp kết quả tool; (3) giao lại job lần hai không gọi model thêm; (4) usage ghi đúng token và chi phí `0.0018`; (5) người khác không đọc được hội thoại; (6) câu injection bị chặn ngay; (7) trần câu mỗi ngày; (8) trần chi phí tháng; (9) AI tắt trả `ErrDisabled`; (10) audit đủ |
| Unit trợ lý | Lớp kiểm theo từng lý do; đọc số tiếng Anh và tiếng Việt; câu trả lời đúng có model ID, guardrail và `ToolChoice` đúng; model bịa số bị gửi lại rồi bị từ chối; chạm trần vòng; guardrail chặn; giá và ngôn ngữ; bộ đánh giá hợp lệ và bản nhúng trùng file; chấm điểm |
| API | Trạng thái khi AI tắt; 202 và 200; 429 khi chạm giới hạn; quyền xem usage; quyền của phiên được chuyển cho tool |
| Web | Hỏi và hiện câu trả lời kèm nguồn; ẩn trợ lý khi AI tắt |
| Terraform | Mặc định không có service, role hay guardrail và `CT_AI_ENABLED=false`; khi bật: một service `agent`, endpoint `bedrock-runtime`, quyền chỉ trên ARN model in-Region, guardrail mã hoá bằng key của cell, không có biến cross-Region, chỉ `agent` gọi được model; thiếu model ID bị từ chối; `prod` không tắt được guardrail |

Kết quả chạy cụ thể ở mục 6.

## 4. Quyết định đã áp dụng

| Quyết định | Lý do |
|---|---|
| Claude Sonnet 5 in-Region; model ID là cấu hình | Theo D3: model mạnh duy nhất có in-Region ở `ap-southeast-1`. Đổi model không cần sửa code |
| `ToolChoice` = Any và tool `submit_answer` | Model không trả lời tự do được; câu trả lời luôn có cấu trúc và đi qua bước kiểm |
| Kiểm số trong Go thay vì contextual grounding của guardrail | Đối chiếu chính xác với kết quả tool, chạy được trong test, không tốn thêm lời gọi |
| Lớp kiểm tất định trước model | Chặn các trường hợp rõ ràng mà không tốn token, và ghi audit |
| Trả lời bất đồng bộ qua job, SPA đọc lại hội thoại | Dùng lại hàng đợi PostgreSQL (ADR-0003); API không giữ kết nối trong lúc model chạy |
| Job trả lời chỉ thử lại 1 lần | Mỗi lần chạy tốn token; lỗi lặp lại cần người xem |
| Quyền của người hỏi lưu trên tin nhắn `pending` | Tool chạy sau, ngoài request, nhưng vẫn theo đúng quyền lúc hỏi |
| Guardrail mã hoá bằng key của cell | Theo baseline ADR-0008; role của `agent` có `kms:Decrypt` trên key đó, như Bedrock yêu cầu |

## 5. Còn tồn tại

| Vấn đề | Hướng xử lý |
|---|---|
| Chưa chạy với Bedrock thật | Cần account đã bật model (lần gọi đầu cần quyền AWS Marketplace) và giá token của Region; rồi chạy `agent eval` (runbook mục 3) |
| Embedding và hybrid search (ADR-0005) chưa làm | Cần spike với ít nhất 100 câu hỏi thật có đáp án. Tool hiện chỉ đọc số liệu có cấu trúc, nên hỏi đáp chi phí, anomaly, ngân sách và finding không cần tìm văn bản |
| Chưa có span OpenTelemetry riêng cho từng lời gọi model và tool | Log và `assistant_usage` đã có token, độ trễ và tool; thêm span khi bật tracing ở cell |
| Lịch sử gửi 10 tin nhắn gần nhất, chưa cắt theo token | Đủ với câu trả lời ngắn; cắt theo token khi hội thoại dài gây lỗi |
| Chưa trả lời dạng stream | SPA đọc lại hội thoại; thêm `ConverseStream` khi người dùng cần |
| Chưa có hạn giữ hội thoại | Chốt cùng chính sách giữ dữ liệu (NFR-AUD); thêm vào job `maintenance.cleanup` |
| Giá token nhập tay | Đổi khi AWS đổi giá; ghi ở runbook |

## 6. Kết quả chạy

Lần chạy cuối ở local, trước khi commit. CI chạy lại toàn bộ trên commit của giai đoạn này.

| Kiểm tra | Kết quả |
|---|---|
| `gofmt`, `go vet` (thường và tag `integration`) | Không lỗi |
| Unit test Go | 23 package đạt |
| Integration test Go (`-p 1`, PostgreSQL trong Docker) | 27 package đạt, gồm `assistant` và `db` (migration `00006`) |
| Test DuckDB và pipeline (target `test` của `ingest.Dockerfile`, Linux) | Đạt |
| golangci-lint | 0 lỗi trên Windows và trên Linux có CGO |
| Web | lint, typecheck, 16 test, build đạt; `gen:api` không đổi `schema.d.ts` |
| Terraform | `fmt` đạt; module `cell` 14/14 test; `validate` đạt cho mọi module và stack |
| Trivy `fs` và `config` (HIGH, CRITICAL), denylist, `sqlc diff`, actionlint | Đạt |
| Chạy thử trên Compose | Migration `00006` áp dụng (schema version 6); `GET /api/v1/assistant/status` trả `enabled: false`; hỏi ở chế độ `local` trả 403 `user_required` như các thao tác cần người dùng thật. Image `backend`: `agent` thoát 0 khi AI tắt; thoát 1 với profile `global.` khi thiếu phê duyệt, và khi thiếu guardrail ở `prod` |
