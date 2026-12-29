# 切片 090：L3 描图叠影试跑 `Eval`、有界图谱 Diff、单实体叠加读取与旧 `case_id` 废弃头

> **所属阶段**：Stage 8 · Wave B（只读叠影视图、预检引擎与过渡废弃头）  
> **前置依赖**：切片 `089`  
> **工作量预算**：`C=4, B=2, L=1 (handlers_space.go 665 + handlers_v2_graph.go 739 = 1404 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

为图谱叠影界面、词条编辑页及 API/MCP 预检提供三个纯只读（底图零副作用）的叠加视图接口，并在 `handlers_overlay.go` 既有的 `registerOverlayRoutes(r chi.Router)` 内挂载（无需修改 `server.go`），同时收敛旧 `case_id` 的 HTTP `Deprecation: true` 响应头。全部 3 个只读描图接口统一复用 `089` 的只读鉴权门禁（`AuthContextFromContext` → `EffectiveActorPrincipal()`、`OverlayStore == nil` → `503 OVERLAY_STORE_UNAVAILABLE`、缺 `PermRead` → `404 NOT_FOUND` 防枚举、委托凭据校验 `spacePathWithinPrefix(Delegation.SpacePrefix, overlay.SpacePath)` + 拒绝 `DraftID != ""` + 需 `draft:read`）：

1. **描图叠影试跑推理（`POST /api/v1/overlays/{overlayID}/eval`）**：
   - 请求参数：可选 `rev`（`0` 读最新 `current_rev`）、`include_working`（默认 `false`）、`max_created_facts`（默认采用 `domain` 默认值 `10000`，服务端设硬上限）；当 `rev > current_rev` 或 `0 < rev < current_rev && include_working` 时返回 `400 INVALID_INPUT`；
   - 空描图（`current_rev == 0` 且无 working ops）直接返回底图快照与空 Diff；
   - 通过只读 `QuerySpace(QueryEvalSnapshot)`（同 `EvalOptions`）取得底图基准快照，再调用 `087` 的 `SynthesizeOverlaySpaceState` 在内存中构造合成态并执行 **1 次** `domain.EvaluateSpace` 合成求值（**底图零修改**）；
   - 按 `CanonicalFactKey` 对比 `baseSnap.Facts` 与 `overlaySnap.Facts`，复用 `domain.FactStatusDiff` 返回新增/消失/状态变迁的推导事实、告警与静态诊断；触发 `domain.ErrEvalFactLimitExceeded` 时返回 `200 OK` 并附带 `truncated: true`、`truncation_reason: "EVAL_FACT_LIMIT_EXCEEDED"`（不返回 500）。

2. **有界图谱叠影 Diff（`GET /api/v1/overlays/{overlayID}/graph-diff`）**：
   - 查询参数：`rev`、`include_working`（同 `/eval` 校验非法组合返回 `400 INVALID_INPUT`）、`diff_only`（默认 `true`）、`center_entity_id`（可选聚焦中心）、`max_nodes`（默认 `200`，硬上限 `500`）；
   - **精确四态分类规则**：
     - **节点**：`ADDED` = 描图 `ItemEntityReg` 新建且底图不存在；`REMOVED` = 底图已有实体且描图含 `ItemWikiDoc.Deleted == true`；`MODIFIED` = 底图已有实体且含未删 `ItemWikiDoc` 或关联了描图新增/撤回的声明/观测/关系；`BASE_UNCHANGED` = 上下文参照底图节点；附带变更计数（`wiki_changed`、`added_claims`、`retracted_claims`）；
     - **边（含跨空间 `PeerLink`）**：本地边通过对比 `baseSpace.Adjacency` 与 `synthesizedSpace.Adjacency` 归类；跨空间 `ItemPeerLinkPropose` 投影为 `ADDED` 候选边（带 `link_id`/`is_candidate: true`），`ItemPeerLinkRevoke` 投影为 `REMOVED` 边；跨空间对端实体严格经 `CanCallerReadObject` 过滤，无权读取的私有实体一律隐藏；
   - **超节点折叠与确定性截断**：沿用 `domain.DefaultSuperNodeDegreeThreshold`（`50`）标记 `folded_super_node` / `total_degree`；按「`center_entity_id` 优先 → 变更节点按 `EntityID` 升序 → 邻接上下文节点」确定性截断至 `max_nodes`，超限时置 `truncated: true` 与 `total_changed_entities`；
   - **未解决留言聚合**：从 `ReviewCommentStore.ListReviewComments` 按 `(CommentTargetOverlay, overlayID, overlay.SpacePath)` 仅统计 `Resolved == false` 且 `AnchorRef == "entity:" + entityID` 的数量写入 `comment_count`。

3. **单实体叠加读取与底图 Diff（`GET /api/v1/overlays/{overlayID}/entities/{entityID}`）**：
   - 查询参数：可选 `rev`（`0` 读最新 `current_rev`）与 `include_working`（默认 `false`，同 `/eval` 校验非法组合返回 `400 INVALID_INPUT`）；
   - 返回 `object_kind`（`EffectiveObjectKind()`）、`entity_kind`、`owner_space_path`、`visibility`、`in_overlay_space`、`overlay_status`（`ADDED` / `MODIFIED` / `REMOVED` / `BASE_UNCHANGED`）、叠加态 `content_markdown`、底图完整脱敏正文 `base_markdown` 与 `base_version`（底图可读实体尚无 Wiki 文档时视为 `base_version = 0`、空正文；`ItemWikiDoc.Deleted == true` 返回 `overlay_status = "REMOVED"`, `deleted = true`）；
   - **描图增强型脱敏策略**：构造合并了本描图 `ItemEntityReg`/`ItemObservation`/`ItemPeerLinkPropose` 与合成 `SpaceLedger` 的 `RedactionPolicy` 传入 `collab.RedactWikiMarkdown`，防止误脱敏同描图新建引用，同时对底图不可读私有实体保持严格脱敏；
   - **严格 `404` vs `in_overlay_space: false` 边界**：目标实体既不在本描图新建、调用者又无底图 `PermRead`（`!wikiReadableMeta`）时一律返回 `404 NOT_FOUND`；仅当调用者**有权读取**且 `meta.OwnerSpacePath != overlay.SpacePath` 时返回 `200 OK`、`overlay_status = "BASE_UNCHANGED"`、`in_overlay_space = false`。

4. **旧 `case_id` HTTP 废弃响应头**：
   - 在 `internal/server/handlers_space.go` 的 `handleApplyMutation`（检查 `strings.TrimSpace(req.Mutation.CaseID) != ""`）与 `handleQuerySpace`（检查 `strings.TrimSpace(req.CaseID) != ""`），以及 `internal/server/handlers_v2_graph.go` 的 `handleEval`（检查 `strings.TrimSpace(req.CaseID) != ""`）中，解码成功后在 `WriteJSON` 之前附加 `Deprecation: true` 响应头；未传或为空时不附加。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/server.go`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/overlay_eval.go` | 新增文件：内存叠影合成、只读 Mangle 试跑求值、`FactStatusDiff` 计算与超限截断处理。 |
| `internal/server/overlay_graph_diff.go` | 新增文件：有界图谱四态 Diff（含 `PeerLink` 与超节点折叠）、留言锚点聚合与单实体叠加脱敏读取。 |
| `internal/server/handlers_overlay.go` | 在 `registerOverlayRoutes` 注册 `/eval`、`/graph-diff` 与 `/entities/{entityID}` 处理器。 |
| `internal/server/handlers_space.go` | 在 `handleApplyMutation` 与 `handleQuerySpace` 非空 `case_id` 时输出 `Deprecation: true` 头（存量 665 LOC）。 |
| `internal/server/handlers_v2_graph.go` | 在 `handleEval` 非空 `case_id` 时输出 `Deprecation: true` 头（存量 739 LOC）。 |
| `internal/server/overlay_eval_graph_test.go` | 新增文件：叠影试跑、四态图谱 Diff、增强脱敏读取、`Deprecation` 头与 `TestOverlayReadViews_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `overlay_eval_computes_fact_status_diff_without_mutating_base`：描图纸添加新规则与 2 条声明后调 `/eval`，返回准确 `FactStatusDiff`，且底图 `SpaceState` 与 `NextRevID` 纹丝不动；空描图返回底图快照与空 Diff。
2. `graph_diff_classifies_four_states_peer_links_and_unresolved_comments`：同时包含新建实体、修改实体、`ItemWikiDoc.Deleted`（`REMOVED`）、本地边、`ItemPeerLinkPropose`/`Revoke` 边与已解决/未解决 `entity:<id>` 锚点留言，验证 `/graph-diff` 精确分类与仅计未解决留言。
3. `entity_overlay_read_handles_added_modified_removed_and_overlay_redaction`：验证 4 种状态读取，且 `RedactWikiMarkdown` 严格脱敏不可读底图私有引用，同时**不误脱敏**同描图新建实体引用。
4. `legacy_case_id_emits_deprecation_header_only_when_non_empty`：对 `handleApplyMutation`（`mutation.case_id`）、`handleQuerySpace`（`case_id`）、`handleEval`（`case_id`）分别验证非空时带 `Deprecation: true`、为空时不带该头。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `eval_fact_limit_returns_200_truncated_and_invalid_rev_working_returns_400`：触发 `ErrEvalFactLimitExceeded` 返回 `200` + `truncated=true, truncation_reason="EVAL_FACT_LIMIT_EXCEEDED"`；`rev < current_rev && include_working=true` 与 `rev > current_rev` 返回 `400 INVALID_INPUT`。
2. `unreadable_space_or_entity_masked_as_404`：无描图空间 `PermRead` 访问 3 个接口均返回 `404`；无目标实体读权限访问 `/entities/{id}` 返回 `404`，底图不可读对端在 `/graph-diff` 隐藏。

### 3.3 对抗性与边界测试（`TestOverlayReadViews_Adversarial`）
- **大批量有界截断与超节点折叠**：描图含 1,200 个新增实体，传 `max_nodes=100` 确定性返回 `<= 100` 节点（`truncated=true`、`total_changed_entities=1200`），度数 `>= 50` 节点标记 `folded_super_node=true`；
- **越界可读实体只读标记**：在 `/markets/us-sec` 描图上下文读取有权查看的 `/general` 实体返回 `200` + `in_overlay_space=false`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
