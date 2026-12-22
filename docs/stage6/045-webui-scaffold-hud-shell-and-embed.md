# 切片 045：WebUI 工程骨架、`DESIGN.md` HUD 壳层、只读会话登录、`⌘K`、`/api/v1/ws` 抽屉与 `go:embed`

> **所属阶段**：Stage 6 · Wave C（Embedded WebUI，Google Stitch 设计门禁已通过，1:1 遵循 `docs/design/webui/DESIGN.md` v2.0）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `040`、`041`、`042`、`044`（Wave B 全部后端 API 与只读会话 Cookie 已就绪）

---

## 1. 目标与边界

初始化 `web/` 前端工程并打通与 `cmd/erya` 单二进制的零依赖内嵌集成，交付全部 4 大工作区共享的**全局战术 HUD 壳层、强类型 API/WS 客户端与浏览器只读会话鉴权桥接**：
1. **Vue 3 + TypeScript + Vite + Vitest 工程与构建卫生（修补 m2）**：
   - `web/vite.config.ts` 配置输出至 `../internal/webui/dist`（`emptyOutDir: true`）；
   - `.gitignore` 忽略生成的哈希资源 `internal/webui/dist/assets/`，同时**仓库保留极简受追踪占位 `internal/webui/dist/index.html`**，确保无 Node 环境下全新克隆仍可 100% 通过 `CGO_ENABLED=0 go build ./cmd/erya` 与 `go test ./...`！
2. **Go 控制面安全静态托管与 `/api/*` 硬隔离（修补 m3）**：
   - `internal/webui/embed.go`（`//go:embed all:dist`）挂入 `internal/server/server.go`；
   - **同时在 `chi` 的 `NotFound` 与 `MethodNotAllowed` 中守卫 `/api` 前缀与 `/healthz`**：任何 `GET`/`POST`/`PUT`/`DELETE /api/...` 未匹配路径均严格返回 JSON `404`/`405`，**绝不回退渲染 `index.html`**！并验证 `internal/cli/server_cmd.go` 中的 `wrapEventStreams` 仍正确放行 `/api/v1/ws` 与 `/api/v1/events/stream`；
   - 响应头强制 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`；
3. **浏览器安全鉴权闭环（修补 B1/B2）**：
   - 登录/切换身份时，前端通过普通 `fetch` 带 `X-Erya-*` + 可选 `Authorization: Bearer` 调用 **`POST /api/v1/auth/session`** 获取只读 `HttpOnly; SameSite=Strict` Cookie；
   - 随后浏览器原生 **`new WebSocket("/api/v1/ws")`** 与后续 `<audio>`/`<video>`/`<a>` 请求 `/api/v1/blobs/{id}` 自动携同源 `HttpOnly` Cookie 完成鉴权（**URL 中绝不携带明文 Token！**），而所有 REST 写操作继续使用 Header 鉴权（零 CSRF）；登出时调用 `DELETE /api/v1/auth/session`；
4. **全局战术 HUD 壳层（1:1 对齐 `DESIGN.md`）**：
   - `44px` 顶栏（`▲ ERYA // 尔雅`、`⌘K` 检索触发槽、4 大工作区路由 `/wiki`、`/inbox`、`/graph`、`/spaces`、身份切换器与 WS 连接胶囊）；
   - `⌘K` 全局权限裁剪检索弹窗（`GET /api/v1/search`，支持 `Cmd+K`/`Ctrl+K`/`Esc`/上下回车）；
   - 底部可折叠 `/api/v1/ws` 实时遥测抽屉（默认收起 `34px` / 展开 `176px`，维护 `(cursor, epoch)` 自动重连并向全局 Store 广播 `erya.eval.delegation_completed` 与目录变更事件）；
   - 严格落实 ≤ 6 边几何图元库（`ShapeIcon.vue`）、字重 ≥ 400、`prefers-reduced-motion` 与全人话中文。

- **严禁触碰**：不编写 `new-01`–`new-04` 四个业务工作区（留给 `046`–`050`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `web/package.json` & `vite.config.ts` & `tsconfig.json` & `vitest.config.ts` & `.gitignore` | Vue 3 + TS + Vite + Vitest 配置及 `internal/webui/dist/assets/` 忽略规则。 |
| `web/src/styles/tokens.css` & `base.css` | 1:1 复刻 `DESIGN.md` 深海夜航蓝颜色 Token、字体排版、四角靶框与 `prefers-reduced-motion`。 |
| `web/src/api/client.ts` & `types.ts` & `ws.ts` & `session.ts` | 强类型 REST 客户端（解析 `APIError{code, message, details}`）、`POST/DELETE /api/v1/auth/session` 会话管理与同源 Cookie `/api/v1/ws` 重连客户端。 |
| `web/src/components/GlobalTopHud.vue` & `CommandSearchModal.vue` & `EventTelemetryDrawer.vue` & `ShapeIcon.vue` | 顶栏、⌘K 检索、底部 WS 抽屉与 ≤ 6 边几何图元库。 |
| `web/src/router/index.ts` & `App.vue` & `web/src/**/*.spec.ts` | 4 大工作区路由占位与 Vitest 三层测试。 |
| `internal/webui/embed.go` & `dist/index.html` & `embed_test.go` & `internal/server/server.go` | `go:embed` SPA 托管、`NotFound` + `MethodNotAllowed` `/api` 守卫与 Go 安全测试。 |

---

## 3. 绵密测试矩阵（Go + Vitest 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `TestWebUIEmbed_ServesSPAAndPreservesAPIAndWS`（Go）：`GET /` 与 `/wiki/ent:1` 返回 `200 text/html`；`POST /api/v1/auth/session` 后同源浏览器 WS 连接成功接收事件；`GET /healthz` 与 `/api/v1/catalog` 正常命中。
2. `CommandSearchModal.spec.ts` & `EventTelemetryDrawer.spec.ts`（Vitest）：`Cmd+K` 检索跳转、WS 游标更新与断线续传。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestWebUIEmbed_NonGetAndUnknownAPIRoutesNeverServeHTML`（Go）：`GET /api/v1/nope`、`POST /api/v1/nope`、`DELETE /api/v1/catalog` 全部严格返回 JSON `404`/`405`，绝不返回 `index.html`。
2. `client.spec.ts`（Vitest）：准确解析 `409 PREDICATE_CONFLICT`（含 `details.conflicts`）、`409 SNAPSHOT_CONFLICT`、`409 STALE_LINK_VERSION`、`409 STALE_WIKI_VERSION`、`409 PATH_CONFLICT`。

### 3.3 对抗性与安全边缘测试（Go `TestWebUIEmbed_Adversarial` + Vitest）
- **路径穿越防线**：`GET /../../etc/passwd` 与 `/%2e%2e/main.go` 严禁越出 `embed.FS`；
- **安全响应头**：必含 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`；
- **零 URL Token 泄漏**：WS 与 REST 请求 URL 绝不含明文 Bearer Token；
- **XSS 安全**：检索命中与 WS 摘要中的 `<img onerror=...>` 全部安全文本转义。

---

## 4. 验收门禁

1. `cd web && npm ci && npm run typecheck && npm run test && npm run build` 全绿；
2. `CGO_ENABLED=0 go build ./cmd/erya` 与 `go run ./scripts/check-go-quality.go` 全量通过。
