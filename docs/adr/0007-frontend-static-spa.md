# ADR-0007: Frontend là SPA tĩnh

- Trạng thái: Chấp nhận (2026-12-28, với điều chỉnh ở Giai đoạn 2: API phục vụ SPA ở mọi mô hình)
- Ngày: 2026-12-24

## Bối cảnh

- Giao diện là ứng dụng nội bộ có đăng nhập, không cần SEO. Mọi dữ liệu đến từ API.
- Một server frontend riêng là thêm một thành phần phải chạy, scale và vá lỗi. Nếu server đó còn làm proxy cho API, upload file lớn và request dài sẽ bị ảnh hưởng.
- Customer-Hosted Cell có thể không dùng được CloudFront, và có thể nằm trong mạng hạn chế Internet.

## Quyết định

1. SPA viết bằng React + TypeScript, build thành file tĩnh bằng Vite.
2. **Nơi phục vụ file tĩnh:**
   - Dedicated Cell và SaaS: S3 + CloudFront (Origin Access Control), WAF trên CloudFront.
   - Customer-Hosted Cell không có CloudFront: `cmd/api` phục vụ thư mục `dist` qua cùng ALB, với cache header phù hợp. Tính năng này thêm ở Giai đoạn 1.
3. SPA gọi API cùng origin qua `/api/*`, dùng cookie phiên HttpOnly, Secure, SameSite=Lax.
4. Client và type sinh từ OpenAPI (`npm run gen:api`). CI fail nếu type lệch hợp đồng.
5. Header bảo mật (CSP, HSTS, `frame-ancestors 'none'`, nosniff, Referrer-Policy, Permissions-Policy) đặt ở CloudFront response headers policy, hoặc ở API khi API phục vụ file tĩnh.
6. Tiếng Việt và tiếng Anh có từ đầu. Branding (tên, logo, màu) lấy theo tenant từ API.
7. Phiên bản công cụ: TypeScript 5.9. TypeScript 7 chưa được `typescript-eslint` (≤ 6.0) và `openapi-typescript` (^5) hỗ trợ.

## Hệ quả

- Không có server frontend để vận hành.
- Kiểm tra đăng nhập ở client chỉ dùng để điều hướng; backend vẫn kiểm mọi request.

## Phương án đã cân nhắc

| Phương án | Lý do không chọn |
|---|---|
| Framework có server (SSR) | Thêm service; proxy API qua server frontend; không cần SSR |
| Server-rendered templates từ Go | Trải nghiệm tương tác kém với màn phân tích có biểu đồ và lọc động |

## Điều chỉnh ở Giai đoạn 2

- **Mặc định ở mọi mô hình triển khai: API phục vụ SPA.** Image backend build SPA (stage Node) và nhúng `web/dist` vào binary `api` bằng build tag `webui`. File dưới `/assets/` có hash trong tên nên được cache một năm; `index.html` và các route của client trả `no-cache`. SPA có CSP riêng: chỉ script, style và kết nối tới chính origin (`internal/httpapi/spa.go`).
- **Lý do:** một đường phục vụ cho cả Dedicated và Customer-Hosted; không cần dịch vụ toàn cầu (NFR-RES), không cần WAF ở `us-east-1`, không thêm bucket và distribution cho mỗi cell. WAF regional đã đứng trước ALB.
- **CloudFront** chỉ thêm khi đo thấy cần cache ở edge cho người dùng ở xa Region; không chặn MVP.
- **File người dùng tải lên** (template ngân sách) đi qua API với giới hạn kích thước và giải nén (ADR-0008), không qua presigned URL.
- Phiên dùng cookie `ct_session` (HttpOnly, Secure, SameSite=Lax). Mọi request ghi kèm header `X-CT-Request: 1` để chống CSRF.
