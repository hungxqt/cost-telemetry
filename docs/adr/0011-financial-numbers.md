# ADR-0011: Số tài chính dùng decimal chính xác và PostgreSQL NUMERIC

- Trạng thái: Chấp nhận (2026-12-28)
- Ngày: 2026-12-24

## Bối cảnh

- Chi phí AWS có tới 10 chữ số thập phân. Tổng theo năm của một tổ chức lớn, khi quy đổi sang VND, có thể vượt 10^11. Gộp cả hai yêu cầu cần hơn 19 chữ số có nghĩa.
- `float64` không biểu diễn chính xác số thập phân (0,1 + 0,2 ≠ 0,3), và mất chữ số khi giá trị lớn. Sai lệch nhỏ cộng dồn qua hàng triệu dòng sẽ làm đối soát và khoá kỳ sai.
- Mỗi nghiệp vụ cần một quy tắc làm tròn rõ ràng: làm tròn ngân hàng (half-even) cho tổng hợp, hoặc theo quy định của hoá đơn.

## Quyết định

1. **Không dùng `float32`/`float64`** cho tiền, đơn giá, tỷ giá, tỷ lệ phân bổ hay bất kỳ giá trị nào tham gia tính tiền.
   - `internal/archtest` fail khi thấy kiểu số thực trong `cmd/` và `internal/`.
   - Ngoại lệ (ví dụ metric CPU từ CloudWatch) phải được thêm vào danh sách cho phép kèm lý do.
2. **Go:** kiểu `money.Decimal` (`internal/platform/money`), bọc `shopspring/decimal`.
   - Cộng, trừ, nhân là phép chính xác.
   - `Div(b, scale, mode)` và `Round(scale, mode)` luôn nhận scale và chế độ làm tròn tường minh: `HalfEven`, `HalfAwayFromZero`, `TowardZero`. Không dùng độ chính xác toàn cục.
   - JSON xuất số dưới dạng **chuỗi** (`"1234.56"`), để client JavaScript không đổi sang số thực. Khi đọc JSON, số dạng literal được parse từ văn bản, không qua `float64`.
   - `Scan` từ chối giá trị `float64` đến từ driver.
3. **PostgreSQL:**
   - Số tiền là `NUMERIC(38, 10)`. Tổng hợp dùng `NUMERIC` không giới hạn scale, rồi làm tròn ở bước trình bày.
   - Dữ liệu đi qua pgx ở dạng văn bản (`sql.Scanner` / `driver.Valuer`).
   - sqlc ánh xạ `numeric` sang `money.Decimal`.
4. **DuckDB và Parquet:** dùng `DECIMAL(38, 10)` cho cột tiền. Khi đọc file nguồn có kiểu số thực (một số export dùng `double`), ép kiểu sang decimal ngay ở bước transform (bronze → gold, xem ADR-0004) và ghi lại cột nguồn để đối soát.
5. **Quy tắc làm tròn** của từng phép tính (phân bổ, quy đổi tiền tệ, chargeback) được ghi trong semantic layer cùng với định nghĩa chỉ số và có test với giá trị biên (.5).
6. **Phân bổ phần dư:** khi chia một số tiền cho nhiều bên, tổng các phần sau làm tròn phải bằng số gốc. Phần dư được gán theo quy tắc xác định (largest remainder), có test.

## Hệ quả

- Phép tính chậm hơn số thực, nhưng không đáng kể vì phần lớn tổng hợp chạy trong SQL.
- Lập trình viên không thể vô tình dùng `float64`: CI chặn ở tầng mã nguồn.
- Ánh xạ sqlc cho `numeric` sẽ được kiểm khi bảng đầu tiên có cột tiền xuất hiện (Giai đoạn 1).

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Số nguyên theo đơn vị nhỏ nhất (micro-cent) | Không đủ chỗ cho 10 chữ số thập phân cộng giá trị lớn trong `int64`; khó với tỷ giá |
| `cockroachdb/apd` | Chặt chẽ nhưng API nặng hơn; `shopspring/decimal` bọc trong một package nhỏ là đủ |
| `govalues/decimal` | Giới hạn 19 chữ số có nghĩa |

## Chuyển double của nguồn sang decimal (Giai đoạn 1)

CUR 2.0 giao cột tiền dạng IEEE double. Quy tắc duy nhất, áp dụng trong SQL của transform (`ct_dec`):

1. Đổi double sang **chuỗi ngắn nhất đọc lại đúng giá trị đó** (shortest round-trip, như `strconv.FormatFloat(v, 'g', -1, 64)`), ví dụ `0.1` chứ không phải `0.1000000000000000055…`.
2. Ép chuỗi đó sang `DECIMAL(38,10)`, làm tròn half away from zero ở chữ số thập phân thứ 10. NULL thành 0.
3. Mọi phép cộng sau đó là decimal chính xác (DuckDB, PostgreSQL `NUMERIC(38,10)`, `money.Decimal`).

Golden test `internal/transform` tính lại tổng billed, effective và list bằng `money.Decimal` từ dữ liệu nguồn theo đúng quy tắc này và so bằng (không dung sai) với tổng do DuckDB ghi ra. Cost Explorer trả số dạng chuỗi decimal và được đọc thẳng bằng `money.Parse`. SPA định dạng số tiền từ chuỗi, không qua `Number`.
