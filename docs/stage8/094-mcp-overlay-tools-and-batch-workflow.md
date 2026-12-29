# 切片 094：MCP 描图纸工具集与 Agent 批导/协同闭环

> **所属阶段**：Stage 8 · Wave C（L3-3 MCP 控制面对齐）  
> **前置依赖**：切片 `089`、`090`、`091`  
> **工作量预算**：`C=4, B=2, L=0 (server.go 179 LOC < 500), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/mcpserver` 中注册与 `/api/v1/overlays/*` 严格 **1:1 对齐的 20 个描图纸 MCP Tools**（沿用 `tools_v2.go` 的领域前缀 `overlay_*` 透传命名约定，复用既有 `api.callTool` / `api.invoke` 与 `mcpAuthMiddleware` 鉴权头透传，**零改动 `tools_v2.go` 与 `internal/server/server.go`**），使外部 AI Agent 能够原生走描图纸工作流并彻底替代逐条 `PUT /wiki/{id}`：

1. **完整 20 个 MCP Tools（按两文件分组，保持 REST/CLI/MCP 1:1 契约一致）**：
   - **`tools_overlay.go`（CRUD/生命周期 + 暂存/批导/版本控制）**：
     - CRUD/生命周期：`overlay_create`、`overlay_list`、`overlay_get`、`overlay_update_description`、`overlay_submit_review`、`overlay_apply`、`overlay_discard`；
     - 暂存/批导/版本控制：`overlay_working_put`（`PUT /working`）、`overlay_working_discard`（`DELETE /working`，避免 `stage_only=true` 暂存脏数据后被 `409 OVERLAY_HAS_UNCOMMITTED_WORKING` 死锁）、`overlay_batch_write`（`POST /items:batch`，支持 `stage_only`）、`overlay_checkpoint`、`overlay_revisions`、`overlay_diff`、`overlay_rollback`；
   - **`tools_overlay_views.go`（只读叠影视图 + 多人留言）**：
     - 只读叠影视图：`overlay_eval`、`overlay_graph_diff`、`overlay_entity_get`（`GET /entities/{entityID}`）；
     - 多人留言三件套（对齐 `tools_v2.go` `pending_comment_*`）：`overlay_comment_list`、`overlay_comment_add`、`overlay_comment_resolve`。

2. **严格 `*uint64` 指针 CAS 参数校验（防 Go 零值误判）**：
   - 效仿 `tools_draft.go` `ExpectedRev *uint64`，在以下 5 个工具的输入结构中使用 **`*uint64`** 区分「未传（`nil`）」与「显式传 `0`（新建描图 `current_rev == 0` 合法值）」：
     - `overlay_checkpoint`（必填 `expected_overlay_rev`，允许 `*ptr == 0`）
     - `overlay_batch_write`（当 `!stage_only` 时必填 `expected_overlay_rev`，允许 `*ptr == 0`）
     - `overlay_rollback`（必填 `expected_overlay_rev` 与 `target_rev`）
     - `overlay_apply`（必填 `expected_overlay_rev`，可选 `operation_id`、`apply_summary`）
     - `overlay_update_description`（必填 `expected_description_version`）
   - 缺失必需指针（`nil`）在 MCP 参数校验层直接返回结构化错误，不发出下游 HTTP 请求。

3. **Agent 权限、委托凭据与防伪造红线**：
   - 所有工具透传 `Authorization`、`X-Erya-Delegation-Token` 与主体头至 `internal/server`：
     - `REVIEW_REQUIRED` 空间下 Agent 调 `overlay_apply` 必返回 `OVERLAY_REVIEW_REQUIRED`；
     - `AUTOPILOT` 空间下仅持 `draft:write` 委托凭据的 Agent 调 `overlay_apply` 必因缺少 `wiki:publish` 被 `403` 拒绝；
     - 绑定单草稿的委托凭据（`Delegation.DraftID != ""`）与越界 `space_prefix` 凭据在所有描图工具上均被拒绝；
     - `overlay_comment_add` 类型化输入结构体不包含 `author_principal` 字段，即使原始 JSON-RPC `tools/call` 参数中夹带伪造 `"author_principal"` 亦被忽略，服务端强制从鉴权上下文派生真实主体。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`internal/cli/*`、`internal/mcpserver/tools_v2.go`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/mcpserver/tools_overlay.go` | 新增文件：描图 CRUD/生命周期与 Working/批导/版本控制 14 个 MCP Tools 及 `registerOverlayTools(mcpSrv, api)`。 |
| `internal/mcpserver/tools_overlay_views.go` | 新增文件：描图只读叠影视图（`eval`/`graph_diff`/`entity_get`）与留言三件套 6 个 MCP Tools。 |
| `internal/mcpserver/server.go` | 在 `New(opts Options)` 中薄注册 `registerOverlayTools(mcpSrv, api)`（存量 179 LOC）。 |
| `internal/mcpserver/tools_overlay_test.go` | 新增文件：Agent 批导闭环、`*uint64` CAS 边界、委托权限拦截与 `TestMCPOverlayTools_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `mcp_agent_batch_import_eval_describe_comment_and_submit_review`：受托 Agent 依次调用 `overlay_create` → 2 批 `overlay_batch_write(stage_only=true)` → `overlay_checkpoint(expected_overlay_rev=0)` → `overlay_entity_get` → `overlay_eval` → `overlay_graph_diff` → `overlay_update_description` → `overlay_comment_add` → `overlay_comment_resolve` → `overlay_submit_review`，人类 Owner 通过审批合入成功。
2. `mcp_agent_working_discard_revisions_diff_rollback_and_discard`：验证 `overlay_working_put` + `overlay_working_discard` 解除 Working Buffer 阻塞、`overlay_revisions`/`overlay_diff` 查历史、以及 `overlay_rollback` / `overlay_discard` 零底图污染。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `mcp_agent_blocked_by_review_required_read_only_and_missing_wiki_publish`（`CE-28`）：`REVIEW_REQUIRED` 空间调 `overlay_apply` 返 `OVERLAY_REVIEW_REQUIRED`；`AUTOPILOT` 空间仅持 `draft:write` 委托凭据调 `overlay_apply` 被 `403` 拒绝；`READ_ONLY` 空间拒绝建描图与写入。
2. `mcp_delegation_draft_pinned_and_space_prefix_rejected`：`DraftID`-pinned 凭据与越界 `space_prefix` 凭据调用任意描图工具被拒绝。

### 3.3 对抗性与边界测试（`TestMCPOverlayTools_Adversarial`）
- **`*uint64` CAS `nil` 拦截 vs 合法 `0` 放行**：`overlay_checkpoint`、`overlay_batch_write(stage_only=false)`、`overlay_rollback`、`overlay_apply`、`overlay_update_description` 缺失 CAS 字段（`nil`）在参数校验层直接拒绝；而 `overlay_checkpoint(expected_overlay_rev=0)` 与 `overlay_batch_write(stage_only=false, expected_overlay_rev=0)` 在新建描图上合法放行；
- **原始 JSON-RPC 伪造 `author_principal` 免疫**：向 `tools/call` 的 `overlay_comment_add` 注入伪造 `"author_principal": "user:admin"`，断言落库留言仍记录真实受托 Agent 身份。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
