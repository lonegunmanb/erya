# 切片 111b：CLI（`erya overlay ingest*`）与 MCP 抽取触发工具

> **所属阶段**：Stage 9 · Wave C（L3 CLI 与 MCP 投递客户端表面，从 `111` 独立拆分以严控 `SWU <= 12`）  
> **前置依赖**：切片 `111a`  
> **工作量预算**：`C=2, B=2, L=1 (overlay_cmd.go 369 + mcpserver/server.go 180 = 549 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `111a` 冻结的 `/api/v1/overlays/ingest*` REST 契约之上，补齐 1:1 透传的 CLI 命令与 MCP 工具（零重复实现上传逻辑、严格遵守 `110a`/`111a` 禁止委托递归规则）：

1. **CLI 命令 `erya overlay ingest*`（`internal/cli/overlay_ingest_cmd.go` + `internal/cli/overlay_cmd.go`）**：
   - 在 `internal/cli/overlay_cmd.go`（369 LOC）的 `newOverlayCmd(rt)` 注册 3 条子命令：
     - `erya overlay ingest --space <path> [--file <path> ...] [--url <https://...> ...] [--title "..."] [--mode single|batch] [--wait] [--poll-interval <dur>]`：
       - 传入 `--file` 时**直接复用同包既有 `uploadBlob(ctx, client, filePath, spacePath, title)`**（`internal/cli/blob_cmd.go:108`），绝不重复实现 multipart 上传；
       - 汇总 `sources[]` 并**复用 `overlayRequest(...)`**（`internal/cli/overlay_cmd.go:22`）调 `POST /api/v1/overlays/ingest`；
       - 指定 `--wait` 时按可注入 `--poll-interval`（默认 `1s`，单测可设为 `10ms`）轮询 `GET /api/v1/overlays/ingest/{taskID}` 直至终态：`SUCCEEDED` 时打印 `overlay_id` 与 WebUI 审批链接并返回退出码 `0`；终态为 `FAILED` 或 `CANCELED` 时输出错误摘要并**返回非零退出码**；
     - `erya overlay ingest-status <task-id>` 与 `erya overlay ingest-cancel <task-id>`；
     - 全部支持 `--json`（遵循 `110a`/`111a` 规则，若传入 `--delegation-token` 服务端将返回 `403 FORBIDDEN`，CLI 忠实透传错误退出码，不声明支持委托调用）。

2. **MCP 1:1 透传工具（`internal/mcpserver/tools_ingest.go` + `internal/mcpserver/server.go`）**：
   - 新增 `internal/mcpserver/tools_ingest.go`，实现 `registerIngestTools(mcpSrv, api)` 注册 3 个 1:1 透传工具：`overlay_ingest_submit`、`overlay_ingest_status`、`overlay_ingest_cancel`（复用 `api.callTool` 鉴权头透传，零改动 `tools_v2.go`）；
   - 在 `internal/mcpserver/server.go`（180 LOC）仅加 1 行 `registerIngestTools(mcpSrv, api)` 注册。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/overlay_cmd.go` | 在 `newOverlayCmd(rt)` 注册 `ingest`、`ingest-status`、`ingest-cancel` 子命令（存量 369 LOC）。 |
| `internal/cli/overlay_ingest_cmd.go` | 新增文件：复用 `uploadBlob` 与 `overlayRequest` 实现 `ingest`（含 `--wait`/`--poll-interval`）、`ingest-status`、`ingest-cancel`。 |
| `internal/mcpserver/server.go` | 增加 1 行 `registerIngestTools(mcpSrv, api)`（存量 180 LOC）。 |
| `internal/mcpserver/tools_ingest.go` | 新增文件：`overlay_ingest_submit`/`overlay_ingest_status`/`overlay_ingest_cancel` MCP 工具实现。 |
| `internal/cli/overlay_ingest_cmd_test.go` | 新增文件：CLI 自动上传 Blob、`--wait` 成功/失败退出码、`--json` 与 `TestOverlayIngestCLI_Adversarial`。 |
| `internal/mcpserver/tools_ingest_test.go` | 新增文件：MCP `tools/call` 透传 `overlay_ingest_submit`/`status`/`cancel` 与错误映射测试（`TestMCPIngest`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `cli_overlay_ingest_uploads_local_files_and_waits_for_overlay_id`：CLI 传入 `--file report.md --url https://example.com/doc --wait --poll-interval 10ms --json`，验证复用 `uploadBlob` 上传再调 `/overlays/ingest` 并轮询至输出 `overlay_id`（退出码 `0`）。
2. `mcp_ingest_tools_passthrough_submit_status_and_cancel`：通过 MCP `tools/call` 依次调用 `overlay_ingest_submit`、`overlay_ingest_status`、`overlay_ingest_cancel` 成功透传至 REST 控制面。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cli_overlay_ingest_wait_returns_nonzero_on_failed_or_canceled_task`：`--wait` 轮询到 `FAILED` 或 `CANCELED` 终态时返回明确非零退出码并输出脱敏错误摘要。
2. `cli_and_mcp_propagate_400_ssrf_and_403_delegation_errors`：服务端返回 `400 FORBIDDEN_EXTERNAL_URL` 或 `403 FORBIDDEN`（含携带委托令牌调用）时 CLI 与 MCP 忠实向上透传结构化错误。

### 3.3 对抗性与边界测试（`TestOverlayIngestCLI_Adversarial`）
- **空输入快速失败**：既未传 `--file` 也未传 `--url` 时客户端立即报错不发网络请求；
- **上传部分失败中止**：多文件 `--file` 中第 2 个文件读取失败时立即中止，绝不发起残缺的 `POST /overlays/ingest`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/cli -run TestOverlayIngest ./internal/mcpserver -run TestMCPIngest` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode` 零孤立函数）。
