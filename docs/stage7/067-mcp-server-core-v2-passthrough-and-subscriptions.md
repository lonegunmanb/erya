# 切片 067：L3-3 MCP Server 核心框架（`/mcp` + `erya mcp stdio` + 全量 REST 透传与 `subscriptions/listen`）

> **所属阶段**：Stage 7 · Wave D（MCP 控制面基座）  
> **前置依赖**：Stage 6 完工、切片 `061`（Stage 7 Wave B REST）、切片 `063`（委托鉴权）  
> **工作量预算**：`C=3, B=3, L=0, S=2, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

按 `docs/architecture-contract.md` §4.3 正式立项 L3-3 `internal/mcpserver`，基于上游 `modelcontextprotocol/go-sdk` 交付统一 MCP 服务层与 `erya mcp stdio` 入口（**零私有本地状态，所有 `stdio` 进程必须接入同一个权威服务端**）：
1. **双传输宿主与单一权威接入**：
   - 在 `erya server` 上挂载 `/mcp` Streamable HTTP 端点，复用 `063` 的 `AuthContext` 与三重权限交集；
   - 在 `cmd/erya` 新增 `erya mcp stdio --server <url> --token <delegation_token>` 子命令，将本地 MCP stdio 桥接至权威 `erya server`（严禁 `cmd/` 新增第二二进制，严禁 stdio 进程直连本地 SQLite 绕过权威定序）。
2. **Stage 6 v2 + Stage 7 Wave B 1:1 透传与 SEP-3415 正式事件**：
   - 以 thin adapter 1:1 透传 Stage 6 冻结的检索、图谱、求值、词条、审批、Blob 元数据、归档能力，以及 Stage 7 Wave B 的 `/wiki/{id}/validate`、`/processes/{id}/replay`、`/processes/{id}/diff-upgrade`，保障 **API / CLI / WebUI / MCP 四端零语义分叉**；
   - 对接 L2 `EventJournalActor` 提供 SEP-3415 正式认知事件订阅（`events/list`、`poll`、`stream`），与 L3 瞬态草稿通知通道严格隔离。
3. **MCP `2026-07-28` 订阅协议版本适配层（落实 11.5）**：
   - 内部保持独立的通知分发接口，在 MCP 适配层按协商协议版本自动转换：支持 MCP `2026-07-28` 统一 `subscriptions/listen`（`notifications.resourceSubscriptions` + 首帧 `notifications/subscriptions/acknowledged` + `_meta["io.modelcontextprotocol/subscriptionId"]`），同时向下兼容旧版 `resources/subscribe`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/mcpserver/server.go` | 新增文件：基于 `modelcontextprotocol/go-sdk` 的 MCP Server 装配、鉴权桥接与 Streamable HTTP 挂载。 |
| `internal/mcpserver/subscriptions.go` | 新增文件：协议版本协商与 `subscriptions/listen` / 旧版 `resources/subscribe` 适配层。 |
| `internal/mcpserver/tools_v2.go` | 新增文件：Stage 6 v2 + Stage 7 Wave B REST 契约 1:1 透传工具与 SEP-3415 桥接。 |
| `internal/cli/mcp_cmd.go` | 新增文件：`erya mcp stdio` 桥接子命令并注册至 `internal/cli/root.go`。 |
| `internal/mcpserver/server_test.go` | 新增文件：HTTP/stdio 线缆级测试与 `TestMCPServer_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `mcp_streamable_http_and_stdio_bridge_share_single_authority`：启动 `erya server` 与两个 `erya mcp stdio` 桥接进程，验证工具调用（含 `process replay` 与 `wiki validate`）均经同一权威服务端执行且鉴权一致。
2. `subscriptions_listen_acknowledges_and_tags_subscription_id`：模拟 `2026-07-28` 客户端发起 `subscriptions/listen`，断言首帧必为 `acknowledged` 且后续通知携带精确 `subscriptionId`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `legacy_subscribe_client_fallback_works`：旧版客户端调用 `resources/subscribe` 兼容工作，且未订阅资源绝不误推送。
2. `unauthorized_mcp_token_rejected_before_tool_dispatch`：无效或已吊销凭据在传输鉴权层立即拒绝。

### 3.3 对抗性与边界测试（`TestMCPServer_Adversarial`）
- **多订阅隔离**：单条 `stdio` 通道并发开启两个 `subscriptions/listen` 时，`subscriptionId` 严格隔离零串帧；
- **纯 Tools 零依赖**：不发任何订阅请求的客户端可完整调用所有查询/写入工具。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿（确认 `cmd/` 下仍仅存 `cmd/erya`）。
