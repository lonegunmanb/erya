# 切片 063：L3 个人绑定委托凭据鉴权与私有草稿三重权限交集门禁

> **所属阶段**：Stage 7 · Wave C（私有草稿安全与委托鉴权）  
> **前置依赖**：Stage 6（`040`–`043`）完工  
> **工作量预算**：`C=3, B=2, L=0 (auth.go 65 LOC), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

落实《评审稿》第 3、9、10.4 节关于私有草稿安全的核心不变量——**草稿是用户的私有工作空间，Agent 必须持有与特定个人用户绑定的有效委托凭据方可访问，彻底消除 `internal/server/auth.go:54-65` 仅凭明文 `OnBehalfOfUser` 头访问草稿的安全缺口**：
1. **服务端 `AuthContext` 与可验证委托凭据**：
   - 新增服务端 `AuthContext`（领域层 `protocol.CallerPrincipal` 保持不变），携带已核实的 `OwnerUserID`、`ActualPrincipal`、`DelegationID`、凭据操作集（`draft:read` / `draft:write` / `wiki:publish` 严格分离）、资源范围（限定单个 `draft_id` 或目录前缀）、`ExpiresAt` 与吊销状态；
   - 提供个人用户签发/查询/吊销委托凭据的 SQLite 存储与 REST/CLI 管理端点（仅用户本人可为自己签发和吊销委托凭据，严禁 Agent 自签或转委托）。
2. **三重权限交集统一授权入口**：
   - 统一草稿访问判定函数 `AuthorizeDraftAccess(authCtx, catalogSnap, targetDraft, action)`：有效权限 = **该用户私有草稿集合（`owner_user_id`） ∩ 委托凭据授权范围 ∩ Agent 自身权限上限（`AgentCeiling` 及 `wikiCanReadEntity`）**；
   - 无用户绑定有效委托凭据的独立 `AGENT` 一律返回 `403` 拒绝访问任何草稿；
   - 按 `draft_id` 与按 `entity_id` 的读写、列表（`GET /api/v1/drafts`）、删除、`HasUserDraft` 标记和 WebSocket 草稿通知订阅全部统一走该授权函数——**限定单份草稿的凭据绝不可通过列表、`HasUserDraft`、删除或 WS 通知获知该用户其他草稿的存在**。

   - **删稿重建必须换发全新 `draft_id`**：用户删除草稿后对同一 `entity_id` 重新建稿时，服务端必须生成全新 `draft_id`（严禁复用已删 `draft_id`），确保绑定旧 `draft_id` 的单草稿委托凭据与 `focus_ref` 天然永久失效。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/delegation_store.go` | 新增文件：个人绑定委托凭据表（签发、哈希校验、过期与吊销）。 |
| `internal/server/auth.go` | 扩展认证中间件产出服务端 `AuthContext`，草稿入口禁止信任裸 `OnBehalfOfUser` 头（存量 65 LOC）。 |
| `internal/server/draft_authz.go` | 新增文件：三重权限交集统一授权器与委托凭据管理 REST 端点。 |
| `internal/cli/delegation_cmd.go` | 新增文件：`erya auth delegation create/list/revoke` CLI 命令。 |
| `internal/server/draft_authz_test.go` | 新增文件：三重交集矩阵、侧信道零泄漏与 `TestDraftAuthz_Adversarial` 对抗测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `user_issues_scoped_delegation_and_agent_accesses_draft`：用户签发限定单份 `draft_id` 的只读/读写委托凭据 -> Agent 持凭据在 `AgentCeiling` 范围内访问成功，且审计上下文完整保留 `delegation_id` 与 `agent:<id>`。
2. `revoking_delegation_immediately_blocks_subsequent_calls`：用户吊销凭据后，Agent 后续读写与 WS 订阅立即返回 `401/403`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `unbonded_agent_or_raw_on_behalf_of_header_rejected`（`CE-15`）：无有效委托凭据仅带明文 `X-Erya-On-Behalf-Of` 头的 Agent 访问草稿一律被拒。
2. `agent_ceiling_narrower_than_delegation_wins`：凭据授权写目录 `/sales`，但 `AgentCeiling` 仅允许只读 -> 写请求被拒（严格取交集）。

### 3.3 对抗性与边界测试（`TestDraftAuthz_Adversarial`）
- **单草稿委托零侧信道泄漏（`CE-15`）**：用户有草稿 A 和 B，Agent 仅持草稿 A 凭据 -> `GET /api/v1/drafts` 仅返回 A、对 B 的 `HasUserDraft` 返回 false、删除 B 返回 404/403、WS 绝不推送 B 的变更；
- **草稿写凭据与发布权限隔离**：仅含 `draft:write` 的凭据调用发布端点被拒，绝不能借草稿写权绕过目录审批；
- **禁 Agent 自签/转委托**：Agent 尝试调用签发凭据接口返回 `403`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
