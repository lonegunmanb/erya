# 切片 091：L3 一次性原子 `Apply` Saga、冲突门禁与 Inbox 审批队列集成

> **所属阶段**：Stage 8 · Wave B（原子合入、崩溃恢复与治理闭环）  
> **前置依赖**：切片 `086`、`089`  
> **工作量预算**：`C=3, B=4, L=1 (handlers_inbox.go 799 + waveb_contracts.go 234 = 1033 LOC), S=4, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

实现描图纸到主空间底图的**一次性原子合并（$O(N)$ 单次全空间推理）**、**跨步骤崩溃幂等恢复 Saga** 以及 **Inbox 审批队列集成**（`server.go` 已由 `089` 将 `overlayStore` 透传至 `inboxHandlers`，本片无需修改 `server.go`）：

1. **`POST /api/v1/overlays/{overlayID}/apply`（强 CAS + 委托/治理门禁 + 冲突检测）**：
   - 统一经 `AuthContextFromContext` → `EffectiveActorPrincipal()` 鉴权：`OverlayStore == nil` → `503 OVERLAY_STORE_UNAVAILABLE`；缺 `PermRead` → `404 NOT_FOUND` 防枚举；若 `authCtx.Delegation != nil`，必须校验 `spacePathWithinPrefix(Delegation.SpacePrefix, overlay.SpacePath)`、拒绝 `DraftID != ""` 且强制要求 **`collab.DelegationScopeWikiPublish`**（防止 `draft:write`-only 受托 Agent 在 `AUTOPILOT` 空间越权直合）；
   - 请求体强制携带 `expected_overlay_rev`（以及可选 `operation_id`、`apply_summary`）；确定性默认 `operation_id = fmt.Sprintf("overlay-apply:%s:v%d", overlayID, expectedRev)`；
   - **恢复优先（防 Step 3 后自冲突）**：先查询 `GetOverlayApplySaga(ctx, overlayID)`——若已存在同 `OverlayRev` 的 `COMPLETED` Saga，直接幂等返回 `200 OK`；若存在活跃 Saga（`phase != FAILED` 且 `OverlayRev == expectedRev`），跳过 `DetectOverlayConflicts` 直接进入对应阶段续跑；
   - **前置门禁**（无活跃 Saga 时执行）：
     - 若存在未提交 Working Buffer（`len(workingOps) > 0`），fail-closed 返回 `409 OVERLAY_HAS_UNCOMMITTED_WORKING`（防止静默丢失暂存修改）；
     - 调用 `087` 的 `EvaluateOverlayApplyGate`：`expected_overlay_rev != current_rev` → `409 STALE_OVERLAY_REVISION`；`REVIEW_REQUIRED` 非目录 Owner → `403 OVERLAY_REVIEW_REQUIRED`；终态 → `409 OVERLAY_TERMINAL`；
     - 调用 `087` 的 `BuildOverlayApplyPlan`：若 `len(plan.PrincipleCards) > 0`，因 `SpaceActor`/`SpaceCatalogActor` 尚未提供 `PrincipleCard` 写路径，**Step 1 之前 fail-closed 拒绝并返回 `422 PRINCIPLE_CARD_APPLY_UNSUPPORTED`**（严禁静默丢弃原则卡）；
     - 调用 `DetectOverlayConflicts`：存在冲突返回 `409 OVERLAY_CONFLICT` 及 `conflicts[]`；仅软漂移则放行并记录 `soft_drift: true`、`base_rev_before`、`base_rev_after`。

2. **五步幂等 `Apply` Saga（持久化于 `overlay_apply_sagas`，崩溃可重入）**：
   - **Step 1（登记意图）**：调用 `UpsertOverlayApplySaga` 写入 `Phase = STARTED`（冻结 `overlay_rev`、`operation_id`、`soft_drift`、`base_rev_before`，由 `088` 原子栅栏互斥 `Discard`）；
   - **Step 2（批量幂等注册新建实体）**：按确定性顺序调用 `client.RegisterEntity(ctx, catalog.RegisterEntityReq{...})` 注册 `plan.Entities`（`EffectiveObjectKind()` 一致则幂等跳过），推进 `Phase = ENTITIES_REGISTERED`；
   - **Step 3（单次合并提交 `SpaceActor`）**：
     - 若 `!plan.Mutation.IsEmpty()`：合并为 **1 次 `ApplySpaceMutation`** 提交给 `SpaceActor`（配合 `086`，全空间 Mangle 求值与持久化**全程仅 1 次**），记录 `AppliedRevisionID` 并推进 `Phase = SPACE_MUTATED`；
     - 若 `plan.Mutation.IsEmpty()`（如纯 Wiki / 纯实体 / 纯 PeerLink 描图）：跳过 `ApplySpaceMutation`，直接推进 `Phase = SPACE_MUTATED`（`AppliedRevisionID = 0`）；
     - **失败边界铁律**：仅允许在 Step 2/3 终态拒写且 `AppliedRevisionID == 0` 时标记 `Phase = FAILED`；一旦 `Phase >= SPACE_MUTATED`（或 `AppliedRevisionID > 0`），**严禁回退为 `FAILED`**（保障 `092` `DiscardedNeverApplies`）；
   - **Step 4（批量写入 Wiki 文档 & 跨空间 `PeerLink`）**：
     - 对 `plan.WikiDocs` 逐项先查 `GetWikiDocument(ctx, entityID, 0)`：若 `current.Version == item.BaseVersion+1 && current.ContentMarkdown == expectedContent` 则视为崩溃重放幂等跳过，否则调用 `PutWikiDocument(ctx, item.BaseVersion, ...)`；对于 **`ItemWikiDoc.Deleted == true`**，通过 `PutWikiDocument` 追加空正文墓碑版本（`ContentMarkdown: ""`, `Summary: "deleted via overlay"`），保持 `wiki_documents` append-only 语义；
     - 幂等派发 `plan.PeerLinkProposes` 与 `plan.PeerLinkRevokes` 至 `SpaceCatalogActor`，推进 `Phase = WIKI_AND_LINKS_APPLIED`；
   - **Step 5（终态封口）**：原子调用 `TransitionOverlayStatus(..., expectedRev, [DRAFT,PENDING_REVIEW], APPLIED, appliedRevID)` 并标记 Saga `COMPLETED`。

3. **Inbox 审批队列集成（`handlers_inbox.go` + `waveb_contracts.go`）**：
   - 在 `internal/server/waveb_contracts.go` 新增 `InboxOverlay InboxKind = "OVERLAY"`，扩展 `InboxItem` 的描图字段（`OverlayID`、`Title`、`CurrentRev`、`DescriptionExcerpt`、`ChangeSummary`、`UnresolvedCommentCount`）并在 `InboxItem.MarshalJSON()` 中避免为 `OVERLAY` 输出无意义的 `null` 数组；
   - 在 `internal/server/handlers_inbox.go` 更新 `validInboxKind`（纳入 `InboxOverlay`）、`inboxItemSortID`（为 `InboxOverlay` 返回 `item.OverlayID`）、`filter.entity != ""` 时过滤不匹配实体的 `OVERLAY` 项，并在 `overlayStore == nil` 时优雅跳过描图聚合（不阻断常规审批队列）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/server.go`、`internal/cli/*`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/overlay_apply_saga.go` | 新增文件：五步幂等 `Apply` Saga、前置门禁（CAS/委托/冲突/空变更/原则卡拦截）与崩溃续跑恢复。 |
| `internal/server/handlers_overlay.go` | 在 `registerOverlayRoutes` 挂载 `POST /api/v1/overlays/{overlayID}/apply` 处理器。 |
| `internal/server/waveb_contracts.go` | 新增 `InboxOverlay`、`InboxItem` 描图字段与 `MarshalJSON` 清洁序列化（存量 234 LOC）。 |
| `internal/server/handlers_inbox.go` | 聚合 `PENDING_REVIEW` 描图至 `GET /api/v1/inbox` 并补齐 `validInboxKind`/`inboxItemSortID`（存量 799 LOC）。 |
| `internal/server/overlay_apply_saga_test.go` | 新增文件：单次提交断言、纯 Wiki 描图、崩溃续跑、委托/冲突门禁、Inbox 聚合与 `TestOverlayApply_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `apply_commits_entire_overlay_in_single_space_mutation`（`CE-23`）：含 50 个新建实体 + Wiki + 150 条声明与关系的描图执行 `Apply`，断言 `SpaceActor.ApplySpaceMutation` 仅调用 **1 次**，描图变为 `APPLIED` 并记录 `applied_revision_id`。
2. `wiki_only_and_deleted_wiki_overlay_apply_skips_empty_space_mutation`：仅含新建实体、Wiki 编辑与 `ItemWikiDoc.Deleted == true`（`plan.Mutation.IsEmpty() == true`）的描图成功 `Apply`（跳过 `ApplySpaceMutation`、`applied_revision_id == 0`、删除 Wiki 写入空正文墓碑版）。
3. `pending_review_overlay_appears_in_inbox_with_clean_json_and_clears_after_apply`：提审后 `GET /api/v1/inbox?kind=OVERLAY` 返回完整卡片（无多余 `null` 数组且排序稳定）；Owner `Apply` 或 `Discard` 后自动移除。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `stale_rev_working_buffer_and_principle_card_rejected_before_step1`（`CE-24`）：过期 `expected_overlay_rev` → `409 STALE_OVERLAY_REVISION`；非空 Working Buffer → `409 OVERLAY_HAS_UNCOMMITTED_WORKING`；含 `ItemPrincipleCard` → `422 PRINCIPLE_CARD_APPLY_UNSUPPORTED`（零副作用）。
2. `delegation_requires_wiki_publish_and_review_required_blocks_non_owner`（`CE-28`）：仅持 `draft:write` 委托凭据的 Agent 在 `AUTOPILOT` 空间调 `Apply` 被 `403` 拒绝；`REVIEW_REQUIRED` 空间非 Owner 调 `Apply` 返回 `403 OVERLAY_REVIEW_REQUIRED`。

### 3.3 对抗性与边界测试（`TestOverlayApply_Adversarial`）
- **Step 3 后崩溃重启零自冲突与幂等续跑（`CE-27`）**：Step 3 提交后注入崩溃，重发同 `Apply` 命中现有 Saga 跳过冲突检测、跳过重复 `ApplySpaceMutation`、幂等补齐 Step 4 Wiki（含已落库 Wiki 跳过）并封口 `APPLIED`；再次重发返回幂等 `200 OK`；
- **软漂移放行 vs 同 Wiki 冲突阻断（`CE-25`）**：底图新增无关实体放行并标 `soft_drift=true`；底图修改同一 Wiki 返回 `409 OVERLAY_CONFLICT` 且不建 Saga；
- **`overlayStore == nil` Inbox 优雅降级**：常规 `GET /api/v1/inbox` 在无 `OverlayStore` 时仍返回 `200 OK`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
