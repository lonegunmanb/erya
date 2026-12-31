# 切片 104：描图纸 `$possibly_same` 候选标记透传、免注册 `ScopedMention` 节点渲染与零空壳足迹守卫

> **所属阶段**：Stage 9 · Wave A（纯净仓前置底座，零外部依赖）  
> **前置依赖**：切片 `103`  
> **工作量预算**：`C=4, B=1, L=3 (overlay_graph_diff.go 1490 + adjacency.go 707 = 2197 LOC), S=4, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

补齐 `internal/domain/adjacency.go` 的 `SurfaceOnly` 零空壳足迹守卫与 `internal/server/overlay_graph_diff.go` 的未消歧候选投影缺口（修复对抗审查 **F3** 与 `CE-30`），使 Stage 9 知识编译器在不注册 `ItemEntityReg` 的前提下，既能在图谱叠影渲染未注册候选节点与 `$possibly_same` 虚线，又能在“带疑批准入库（D5）”后保证 `CatalogState.EntityRegistry` 零空壳污染：

1. **`SyncCatalogFootprint` 零空壳足迹守卫（`internal/domain/adjacency.go:625-645`）**：
   - 更新 `collectNativeMentionFootprints`：跳过 `mention.SurfaceOnly == true` 的提及（以及 `MentionPossiblySame` 中规范提及为 `SurfaceOnly == true` 且未被底图正式注册/未被活跃 `Claim` 引用的端点），使其**绝不写入 `FootprintNative`**，从而阻止 `syncCatalogEntityIndex` → `ensureEntityRegistry` 在 `Apply` 后向 `CatalogState.EntityRegistry` 自动插入重复空壳实体；
   - 保持 `RebuildSpaceAdjacency`（`adjacency.go:130-136, 263-284`）继续为合法 `MentionPossiblySame` 链接（端点均满足 `isValidScopedMentionID` 含 `:`）发射 `predicate = "$possibly_same"`、`IsCandidate = true` 的邻接边。

2. **修复 `overlayGraphEdge` 新增与撤回双路径 `IsCandidate` 透传（`overlay_graph_diff.go:679-710`）**：
   - 在 `appendSyntheticGraphEdges`（`:679-688`）与 **`appendRemovedGraphEdges`（`:701-706`）** 两处同时补齐 `IsCandidate: edge.IsCandidate`（覆盖新增与被撤回的 `$possibly_same` 边及 `PeerLink` 候选提案边）；
   - `/graph-diff` 边响应严格使用既有 JSON 字段 `status`（`"ADDED"` / `"REMOVED"` / `"BASE_UNCHANGED"`）与 `is_candidate`。

3. **免注册 `ScopedMention` 候选节点投影与全生命周期状态（`overlay_graph_diff.go`）**：
   - 在既有结构体 **`overlayGraphNode`**（`:28-37`，JSON 状态字段为 `status`）新增可选字段：
     - `IsUnregisteredMention bool` (`json:"is_unregistered_mention,omitempty"`)
     - `SurfaceText string` (`json:"surface_text,omitempty"`)
     - `EntityKind string` (`json:"entity_kind,omitempty"`)
   - 同步更新 `graphEntityReadable`、`overlayChangeCollector.markReferenced`（`:880-891`）与 `annotateOverlayGraphNodes`（`:591-606`，覆盖 `changedNodes` 与 `contextNodes`）：
     - **空间读权限门禁**：仅当调用者对 `overlay.SpacePath` 具备 `PermRead` 且该 `ScopedMention` 的来源 `Observation.SpacePath == overlay.SpacePath` 且观测有效（未撤回）时才允许投影；
     - **精确区分 4 种生命周期状态**：
       - 描图新加入（`!inBase && inSynthetic` 且观测活跃）→ 进 `changedNodes`，`status = "ADDED"`；
       - 底图已存在（先前带疑入库，位于 `baseState.Ledger.Mentions` 但不在 `EntityRegistry`）且被本描图变更（如新增/撤回 `MentionLink`）→ 进 `changedNodes`，`status = "MODIFIED"`；
       - 底图已存在且本描图未改（在 `diff_only=false` 或作为变更节点邻接上下文拉入）→ 进 `contextNodes`，`status = "BASE_UNCHANGED"`；
       - 观测已撤回/失效 → 不投影为活跃 `ADDED` 节点；
     - 与底图不可读 `PRIVATE` 实体存在 `POSSIBLY_SAME` 边时，对端私有实体与边严格隐藏不泄漏。

4. **本地 `mention:` 锚点留言计数与有界截断（`overlay_graph_diff.go:292-316`）**：
   - 在 `overlayUnresolvedComments` 中增加局部辅助函数同时解析 `"entity:<id>"` 与 `"mention:<id>"` 前缀（保持 `internal/server/overlay_eval.go` 零改动），聚合未解决留言数至 `overlayGraphNode.CommentCount`；
   - 未注册候选节点纳入既有 `max_nodes` 确定性排序与超节点折叠体系，不破坏 `090` 截断契约。

**严禁触碰**：`internal/actor/*`、`internal/collab/*`、`internal/server/overlay_eval.go`、`internal/cli/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/adjacency.go` | 在 `collectNativeMentionFootprints` 跳过 `SurfaceOnly` 提及以防 `SyncCatalogFootprint` 制造空壳实体（存量 707 LOC）。 |
| `internal/server/overlay_graph_diff.go` | 补齐新增/撤回边 `IsCandidate` 透传，并在 `overlayGraphNode`/`markReferenced`/`annotateOverlayGraphNodes`/`overlayUnresolvedComments` 落地免注册候选节点投影与 `mention:` 锚点计数（存量 1490 LOC）。 |
| `internal/domain/adjacency_surface_only_test.go` | 新增文件：验证 `SyncCatalogFootprint` 对 `SurfaceOnly` 提及零插入 `EntityRegistry` 且 `RebuildSpaceAdjacency` 仍产出 `$possibly_same` `IsCandidate=true` 边。 |
| `internal/server/overlay_graph_diff_candidate_test.go` | 新增文件：`IsCandidate` 增/撤透传、免注册候选节点 4 态生命周期、`mention:` 留言聚合、私有对端遮蔽与 `TestOverlayGraphCandidate_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `possibly_same_added_and_removed_edges_propagate_is_candidate`（`CE-30`）：使用合法冒号 ID（`"mention:ambig-1"` 与 `"org:xinghai"`），描图纸仅写 `ItemObservation` + `ItemMention(SurfaceOnly: true, ID: "mention:ambig-1", SurfaceText: "星海")` + `ItemMentionLink(MentionPossiblySame, "mention:ambig-1", "org:xinghai")`（零 `ItemEntityReg`），调 `/graph-diff?include_working=true` 断言：`overlayGraphNode` 含 `entity_id: "mention:ambig-1"`、`status: "ADDED"`、`is_unregistered_mention: true`、`surface_text: "星海"`；`overlayGraphEdge` 含 `predicate: "$possibly_same"`、`status: "ADDED"`、`is_candidate: true`；撤回该边后断言 `status: "REMOVED"` 且 `is_candidate: true`。
2. `candidate_node_aggregates_entity_and_mention_prefix_unresolved_comments`：给 `"mention:ambig-1"` 分别挂 `"entity:mention:ambig-1"` 与 `"mention:mention:ambig-1"` 未解决留言各 1 条 + 1 条已解决留言，断言 `comment_count == 2`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `unreadable_private_target_hidden_and_no_perm_read_404`：`"mention:ambig-1"` 连向另一目录 `PRIVATE` 实体 `"org:secret"`，无权读者调 `/graph-diff` 绝不暴露该私有目标或边；无空间 `PermRead` 仍返回 `404 NOT_FOUND`。
2. `base_applied_unregistered_mention_not_misclassified_as_added`：已通过先前描图合入底图的 `"mention:ambig-1"`，在后续新描图中未改动时按 `status: "BASE_UNCHANGED"`（`is_unregistered_mention: true`）投影；追加新链接时按 `status: "MODIFIED"` 投影；来源观测被撤回时不投影为活跃 `ADDED`。

### 3.3 对抗性与边界测试（`TestOverlayGraphCandidate_Adversarial`）
- **带疑批准合入后 `EntityRegistry` 零空壳（`CE-30`）**：对含 `"mention:ambig-1"` 与 `MentionPossiblySame` 的描图执行真实 `Apply` 并触发 `SyncCatalogFootprint`，断言 `CatalogState.EntityRegistry["mention:ambig-1"]` **不存在**，而账本保留 `ScopedMention` 与 `$possibly_same` 边；
- **大批量候选节点有界截断**：300 个 `"mention:ambig-..."` 候选节点在 `max_nodes=50` 下确定性返回 `<= 50` 节点并置 `truncated == true`。

---

## 4. 验收门禁

1. `go test -race -count=1 -run 'TestAdjacencySurfaceOnly|TestOverlayGraph|TestOverlayReadViews' ./internal/domain ./internal/server` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `tools/hookspurity` 与 `deadcode` 零告警）。
