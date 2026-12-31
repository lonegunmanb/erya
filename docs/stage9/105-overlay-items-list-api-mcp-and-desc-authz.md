# 切片 105：描图纸条目明细脱敏只读 API / `overlay_items_list` MCP 工具与委托说明门禁

> **所属阶段**：Stage 9 · Wave A（纯净仓前置底座，零外部依赖）  
> **前置依赖**：Stage 8 完工（与 `103`/`104` 可并行）  
> **工作量预算**：`C=4, B=2, L=1 (handlers_overlay.go 588 + overlay_service.go 632 + tools_overlay_views.go 211 = 1431 LOC), S=4, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

解决审批期交互式 Agent / 审稿人无法读取描图纸内非百科条目明细、以及受托 Agent 无法更新未决描图说明的缺口（修复对抗审查 **F5**），同时堵死跨空间隐私泄漏与委托越权提权（Confused-Deputy）风险：

1. **新增脱敏只读明细接口 `GET /api/v1/overlays/{overlayID}/items`（新增 `internal/server/overlay_items.go` + `handlers_overlay.go` 路由挂载）**：
   - 将处理器 `handleListOverlayItems` 与脱敏/分页逻辑置于纯新增文件 `internal/server/overlay_items.go`（作为 `*overlayHandlers` 方法直接复用 `overlay_graph_diff.go` 与 `overlay_eval.go` 包内辅助函数 `h.overlayBaseState`、`h.loadOverlayWikiView`、`overlayRedactionPolicy`、`overlayReadParamsFromQuery`、`validateOverlayReadRevision`，**零修改 `overlay_graph_diff.go` 与 `overlay_eval.go`**）；
   - **查询参数与严格错误校验**：可选 `rev`（`0` 读最新）、`include_working`（默认 `false`）、`kind`（严格校验为 `domain.OverlayItemKind` 合法大写枚举如 `CLAIM`/`OBSERVATION`/`MENTION_LINK`/`TERM_DEF`/`WIKI_DOC`）、`limit`（默认 `200`，硬上限 `500`，非整数或 `<= 0` 报 `400 INVALID_INPUT`）、`offset`（默认 `0`，负值或非整数报 `400 INVALID_INPUT`）；非法 `kind` 或非法 `rev`/`include_working` 组合一律返回 `400 INVALID_INPUT`；
   - **鉴权门禁**：复用 `089` 只读门禁（`EffectiveActorPrincipal()`、缺 `PermRead` → `404 NOT_FOUND` 防枚举、委托凭据需 `draft:read` + `spacePathWithinPrefix(Delegation.SpacePrefix, overlay.SpacePath)` + 拒绝 `DraftID != ""`）；
   - **全 12 类 `OverlayItem` 跨空间脱敏与过滤契约（`CE-33` 铁律）**：
     - `ItemPeerLinkPropose`：**严格过滤隐藏（直接省略该条目）**，当任一端点（`SourceEntityID`/`TargetEntityID`）不满足 `scope.edgeReadable` 或 `EvidenceOriginSpace` 对调用者不可读时，绝不暴露 `LinkID`/路径/实体 ID；
     - `ItemPeerLinkRevoke`：先查 `link, ok := access.catalog.PeerLinks[req.LinkID]`，若 `!ok`（fail-closed）或 `!scope.edgeReadable(link.SourceEntityID, link.TargetEntityID)`，**严格过滤隐藏**该条目；
     - `ItemWikiDoc`：`ContentMarkdown` 经 `overlayRedactionPolicy` + `collab.RedactWikiMarkdown` 脱敏；同步过滤/脱敏 `RetractLinks` 中 `LinkID != ""` 且不可见（`!overlayPolicy.CanSeeActiveLink(rl.LinkID)`）的项，并标 `redacted: true`；
     - `ItemObservation`：逐项校验 `CitesObsIDs`，不可读（`!overlayPolicy.CanReadObservation(obsID)`）的引用替换为 `"[REDACTED]"` 并标 `redacted: true`；
     - `ItemTombstone`：若撤回目标指向调用者不可读的跨空间实体/链接/观测，则过滤隐藏或将 `TargetID`/`Reason` 脱敏并标 `redacted: true`；
     - `ItemClaim` 与 `ItemMentionLink`：对 `Claim.ArgMentionIDs[i]` **跳过标量参数（`ScalarArgIndexes`）**，仅当非标量参数（或 `MentionLink.LeftMentionID`/`RightMentionID`）命中底图 `cat.EntityRegistry[id]`（或经 `CanonicalByMention` 归并命中）且不满足 `scope.graphEntityReadable(id)` 时替换为 `"[REDACTED]"` + `redacted: true`（杜绝误脱敏标量或本地 `ScopedMention`）；
   - **精确响应信封与过滤后 `total` 不变式**：
     - 返回 JSON：`{ "items": [{ "item_key": "...", "redacted": false, "item": { ... } }], "total": N, "limit": L, "offset": O, "rev": R, "include_working": B }`；
     - `total` 计数与 `offset`/`limit` 切片**必须在过滤掉不可读 `PeerLink` 等条目之后计算**，绝不通过 `total` 泄漏隐藏 `/vault` 边数量。

2. **防提权委托说明更新门禁（`internal/server/overlay_service.go:loadOverlayForDescription`）**：
   - 保持 `expected_description_version` CAS 强校验与终态（`APPLIED`/`DISCARDED`）`409 OVERLAY_TERMINAL` 拒绝；
   - 在非终态（`DRAFT` / `PENDING_REVIEW`）下，除「创建者本人」与「目录 `PermGovern` Owner」外，允许受托 Agent（`authCtx.Delegation != nil && principal.Kind == protocol.PrincipalAgent`）在**同时满足以下全部条件**时更新说明：
     1. 凭据具备 `draft:write`、`spacePathWithinPrefix(Delegation.SpacePrefix, meta.SpacePath)`、`DraftID == ""`，且 Agent 自身在目标空间具备 `PermWrite`（自动受 `AgentCeiling` 与非 `READ_ONLY` 约束）；
     2. **防 Confused-Deputy 提权铁律**：委托人 `owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: authCtx.Delegation.OwnerUserID}` 本身必须有权编辑该说明——即 `owner` 为该描图创建者（`meta.AuthorPrincipal == owner || meta.AuthorPrincipal.OnBehalfOfUser == owner.IdentityID`）**或** `domain.EffectivePermissions(cat, owner, meta.SpacePath).Has(domain.PermGovern)`；
   - 落盘 `OverlayMeta.UpdatedBy` 写入字符串 `principal.IdentityID`（`principal = authCtx.EffectiveActorPrincipal()`，对齐 `overlay_service.go:373`）。

3. **新增第 21 个描图 MCP 工具 `overlay_items_list`（`internal/mcpserver/tools_overlay_views.go`）**：
   - 在 `tools_overlay_views.go` 注册 `overlay_items_list`（参数：`overlay_id` 必填，可选 `rev`、`include_working`、`kind`、`limit`、`offset`），经既有 `api.callTool` 1:1 透传至 `GET /api/v1/overlays/{overlayID}/items`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/server.go`、`internal/server/overlay_graph_diff.go`、`internal/server/overlay_eval.go`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/overlay_items.go` | 新增文件：`handleListOverlayItems`、全 12 类 `OverlayItem` 跨空间脱敏/过滤与过滤后确定性分页信封。 |
| `internal/server/handlers_overlay.go` | 在 `registerOverlayRoutes` 挂载 `GET /overlays/{overlayID}/items`（存量 588 LOC）。 |
| `internal/server/overlay_service.go` | 仅更新 `loadOverlayForDescription`：在满足委托人同权（防 Confused-Deputy）条件下放行 `draft:write` 受托说明更新（存量 632 LOC）。 |
| `internal/mcpserver/tools_overlay_views.go` | 新增 `overlay_items_list` MCP Tool 定义与 REST 透传分发（存量 211 LOC）。 |
| `internal/server/overlay_items_api_test.go` | 新增文件：全种类脱敏、过滤后 `total`、防 Confused-Deputy 提权与 `TestOverlayItemsAPI_Adversarial`。 |
| `internal/mcpserver/tools_overlay_items_test.go` | 新增文件：`overlay_items_list` MCP 透传与跨空间脱敏回归测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `list_overlay_items_supports_kind_filter_pagination_and_include_working`：描图含 `ENTITY_REG`/`WIKI_DOC`/`CLAIM`（含标量参数）/ `OBSERVATION`/`TERM_DEF` 与 Working Buffer 未提交项，验证 `kind=CLAIM`、`include_working=true`、`limit`/`offset` 确定性分页与响应信封（且标量与本地提及不被误脱敏）。
2. `delegated_agent_of_creator_or_owner_updates_pending_description`：描图创建者或目录 Owner 签发的 `draft:write` 受托 Agent 调 `PATCH /description`（带 `expected_description_version`）更新 `PENDING_REVIEW` 说明成功，`updated_by == principal.IdentityID`。
3. `mcp_overlay_items_list_passthrough_returns_structured_items`：MCP `tools/call` 调用 `overlay_items_list` 准确返回脱敏信封。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cross_space_vault_items_filtered_and_redacted_with_post_filter_total`（`CE-33`）：描图内含指向 `/vault/secret` 的 `ItemPeerLinkPropose`、`ItemPeerLinkRevoke`、`ItemWikiDoc.RetractLinks`、`ItemObservation.CitesObsIDs` 与 `ItemClaim` 引用，无 `/vault` 读权限调用者调 `/items` 与 MCP `overlay_items_list`：响应体零泄漏私密 ID/路径/链接 ID，且 `total` 仅计过滤后可见条目数。
2. `invalid_kind_limit_offset_rev_working_and_terminal_desc_rejected`：非法 `kind`、`limit<=0`、`offset<0`、非法 `rev`/`include_working` 组合一律返回 `400 INVALID_INPUT`；终态改说明返回 `409 OVERLAY_TERMINAL`。

### 3.3 对抗性与边界测试（`TestOverlayItemsAPI_Adversarial`）
- **防 Confused-Deputy 提权拦截**：普通非创建者、非 `PermGovern` 人类用户（仅有 `PermRead|PermWrite`）签发 `draft:write` 委托令牌给 Agent，该 Agent 调 `PATCH /description` 必返回 **`403 FORBIDDEN`**；
- **404 防枚举、`DraftID`-pinned 拦截与 `limit` 钳制**：无 `PermRead` 调 `/items` 返回 `404`；`DraftID != ""` 凭据被 `403` 拒绝；`limit=5000` 自动钳制至 `500`。

---

## 4. 验收门禁

1. `go test -race -count=1 -run 'TestOverlayItems|TestMCPOverlay' ./internal/server ./internal/mcpserver` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
