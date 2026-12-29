# 切片 087：L1 纯领域核 — 描图纸全要素模型、叠影合成与冲突裁决

> **所属阶段**：Stage 8 · Wave A（纯 Go 领域核，100% `hookspurity`）  
> **前置依赖**：无（与 `086` 可并行）  
> **工作量预算**：`C=5, B=1, L=0 (纯新增), S=4, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯 Go `internal/domain`（严格满足 `tools/hookspurity`：`[HP002]` 零 `reflect`、`[HP003]` 零可变包变量、`[HP004]` 零 `time.Now()`/`crypto/rand`（仅提供 `ValidateOverlayID`，不生成 ID）、`[HP005]` 含 map/slice 的结构体一律使用值接收者，且零 `internal/collab` 循环依赖）冻结描图纸（Overlay）的完整数据模型、增量折叠/回档、叠影合成器、冲突检测器与生命周期状态机纯裁决：

1. **全要素描图纸模型与领域本地结构（`overlay_types.go`）**：
   - `OverlayStatus`：`DRAFT`、`PENDING_REVIEW`、`APPLIED`、`DISCARDED`；
   - `OverlayMeta`：`OverlayID`（`ov_<12hex>`，提供纯校验 `ValidateOverlayID`）、`SpacePath`、`Title`、`DescriptionMarkdown`、`DescriptionVersion uint64`、`AuthorPrincipal protocol.CallerPrincipal`、`BaseRevID uint64`、`Status OverlayStatus`、`CurrentRev uint64`、`AppliedRevisionID uint64`、`CreatedAt string` / `UpdatedAt string`（RFC3339 确定性字符串，兼容 ANSI SQL / PostgreSQL）、`UpdatedBy string`；
   - 定义领域本地 `OverlayRetractLink{Kind, ClaimID, LinkID, Reason}`（禁止引用 `internal/collab.RetractLinkSpec`）；
   - `OverlayItemKind` 与统一载荷 `OverlayItem`（确定性 `ItemKey` 去重覆盖与深拷贝函数 `CloneOverlayItem`）：
     - `ItemEntityReg`（`EntityMeta`，含 5 种 `ObjectKind`）
     - `ItemWikiDoc`（`EntityID`、`BaseVersion uint64`、`ContentMarkdown`、`Summary`、`RetractLinks []OverlayRetractLink`、`Deleted bool`）
     - `ItemObservation`、`ItemClaim`、`ItemMention`、`ItemMentionLink`、`ItemTombstone`
     - `ItemPeerLinkPropose`（`ProposePeerLinkReq`）、`ItemPeerLinkRevoke`（`RevokePeerLinkReq`）
     - `ItemTermDef`、`ItemRuleDef`、`ItemPrincipleCard`
   - `OverlayRevision`：`Rev`、`ParentRev`、`RestoredFromRev`（非破坏回档来源版本）、`AuthorPrincipal protocol.CallerPrincipal`、`Summary`、`ItemCount`、`CreatedAt string`；
   - `OverlayItemOp`：`UPSERT` / `DELETE`（支持单实体还原回底图状态）。

2. **增量版本折叠与非破坏回档计算（`overlay_materialize.go`）**：
   - `MaterializeOverlayItems(revisions []OverlayRevisionDelta, working []OverlayItemOp) (map[string]OverlayItem, error)`：校验 `revisions` 按 `Rev` 严格升序后依次折叠，叠加可选 Working Buffer，输出深拷贝的确定性变更集；
   - `ComputeRollbackDelta(current, target map[string]OverlayItem) []OverlayItemOp`：按排序后的 `ItemKey` 为 `current` 有而 `target` 无的键产出 `DELETE`，为 `target` 新增或载荷变更的键产出 `UPSERT`（零 `reflect`，纯字段比对）。

3. **合入计划构造与内存叠影合成器（`overlay_plan.go`）**：
   - `BuildOverlayApplyPlan(spacePath string, baseSpace SpaceState, baseCatalog CatalogState, items map[string]OverlayItem) (OverlayApplyPlan, error)`：
     - 空净变更（`len(items) == 0`）返回 `ErrOverlayEmpty`；
     - **严格确定性发射顺序**：本体 `TermEntityKind` 必须排在 `TermPredicate` 之前（组内按 `Name` 升序，防止 `RegisterTerm` 报 `ErrUnknownEntityKind`），其次 `Rules`、`Observations`、`Mentions`、`Claims`、`MentionLinks`、`Tombstones`；
     - **`PrincipleCard` 独立承载**：`WriteMutation` 无 `Principles` 字段，因此 `OverlayApplyPlan` 保留独立切片 `PrincipleCards []PrincipleCard`（同步执行 `validatePrincipleCard`），与单次合并的 `Mutation WriteMutation`、待注册实体 `Entities`、待写 `WikiDocs`、`PeerLinkProposes`、`PeerLinkRevokes` 并列；
     - **全要素跨空间边界校验**：`ItemEntityReg.OwnerSpacePath == spacePath`、`ItemObservation.SpacePath == spacePath`、`ItemTermDef`/`ItemRuleDef.OriginSpace` 归一化且匹配 `spacePath`、`ItemWikiDoc` 若在底图存在必须归属 `spacePath` 且未归档（否则必由同描图 `ItemEntityReg` 注册）、`ItemPeerLinkPropose.SourceSpacePath == spacePath`、`ItemPeerLinkRevoke` 须在底图 `PeerLinks` 中满足 `SourceSpacePath == spacePath || TargetSpacePath == spacePath`、`ItemTombstone` 拒绝保留 `ArchiveTombstonePrefix` 与非空 `ArchiveBatchID`。
   - `SynthesizeOverlaySpaceState(baseSpace SpaceState, anc []OntologyLayer, items map[string]OverlayItem) (SpaceState, error)`：
     - 深拷贝 `baseSpace.Clone()`（零修改底图）；
     - 分配合成 `seq = max(next.NextSeq, 1)` 并推进 `next.NextSeq`；
     - 按 `TermEntityKind -> TermPredicate -> Rules -> PrincipleCards -> Ledger` 顺序合入本体与账本，并按 `mergeMissingTerms(&onto, footprintOntology(next))` 重建 `next.Adjacency = RebuildSpaceAdjacency(onto, next)` 供下游 `090` 图谱叠影与试跑只读使用。

4. **软漂移、全量冲突检测与版本间 Diff（`overlay_conflict.go`）**：
   - `DetectOverlayConflicts(baseRevID uint64, currentSpace SpaceState, currentCatalog CatalogState, currentWikiVersions map[string]uint64, items map[string]OverlayItem) OverlayDriftReport`：
     - **安全防 `uint64` 下溢**：`currentRevID := uint64(0); if currentSpace.NextRevID > 0 { currentRevID = currentSpace.NextRevID - 1 }; SoftDrift = currentRevID > baseRevID`；
     - **全覆盖冲突矩阵（fail-closed）**：
       1. `CONFLICT_WIKI_VERSION`：无条件比较 `currentWikiVersions[entityID] != item.BaseVersion`（同时捕获并发修改、并发新建 `0 vs 1` 与并发删除 `2 vs 0`）；
       2. `CONFLICT_ENTITY_EXISTS`：底图已注册同实体 ID 且归属不同空间、已归档（`existing.Archived`）或 `existing.EffectiveObjectKind() != item.EffectiveObjectKind()`；
       3. `CONFLICT_LEDGER_ID`：覆盖全部 5 张账本表（`Observations`/`Mentions`/`Claims`/`MentionLinks`/`Tombstones`），使用既有无反射 `ev*PayloadEqual` 判定冲突；
       4. `CONFLICT_TARGET_MISSING`：撤回目标经 `IsObservationActive` / `IsClaimActive` / `IsMentionLinkActive` / `IsTombstoneEffective` 判定已失效且非同描图新建；
       5. `CONFLICT_PEER_LINK`：`ItemPeerLinkPropose` 撞已有 `PeerLinks[LinkID]`，或 `ItemPeerLinkRevoke` 目标缺失/已 `PeerLinkRevoked`；
       6. `CONFLICT_ONTOLOGY`：不兼容 `TermDef`（如 arity 冲突）、`RuleDef` 或 `PrincipleCard` 受保护终态（`APPROVED`/`ONE_SHOT_GRANT`/`REVOKED`）覆盖冲突。
   - `DiffOverlayItemMaps(from, to map[string]OverlayItem) OverlayItemDiff`：输出确定性排序的 `Added`、`Modified`、`Removed` 键与摘要，供版本对比 API 使用。

5. **生命周期状态机与权限纯裁决（`overlay_lifecycle.go`）**：
   - `EvaluateOverlayApplyGate(cat CatalogState, meta OverlayMeta, principal protocol.CallerPrincipal, expectedRev uint64, itemCount int) error`：
     - 校验非终态、`expectedRev == meta.CurrentRev`（`ErrStaleOverlayRevision`）、`itemCount > 0`（`ErrOverlayEmpty`）与目标空间未归档（`ErrSpaceArchived`）；
     - **委托复用 `EvaluateV2WriteGate(cat, principal, meta.SpacePath)`**（杜绝越权提升）：`WriteGateReject` → `writeGateRejectionError(decision)`（`ErrAgentModeReadOnly` / `ErrPermissionDenied`）；`WriteGatePending` → `ErrOverlayReviewRequired`；`WriteGateDirect` → 放行；
   - 提供纯状态流转校验函数：`ValidateOverlayWriteOrCheckpoint`（`DRAFT`/`PENDING_REVIEW` 允许，`APPLIED`/`DISCARDED` 拒绝）、`ValidateOverlayRollback`（同上且 `expectedRev == meta.CurrentRev`、`1 <= targetRev < meta.CurrentRev`）、`ValidateOverlaySubmitReview`（仅 `DRAFT` 允许）、`ValidateOverlayDiscard`（非终态允许）。

**严禁触碰**：`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`web/*`，以及 `internal/domain/governance.go` / `internal/domain/revision.go`（保障与 `086` 100% 并行）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/overlay_types.go` | 新增文件：全要素模型、`OverlayRetractLink`、`ValidateOverlayID`、深拷贝与错误哨兵。 |
| `internal/domain/overlay_materialize.go` | 新增文件：`MaterializeOverlayItems` 增量版本折叠与 `ComputeRollbackDelta` 回档差分计算。 |
| `internal/domain/overlay_plan.go` | 新增文件：`BuildOverlayApplyPlan`（含 `TermEntityKind` 先行排序与全要素跨空间校验）与 `SynthesizeOverlaySpaceState`（含邻接重建）。 |
| `internal/domain/overlay_conflict.go` | 新增文件：`DetectOverlayConflicts`（6 类冲突与防下溢软漂移）与 `DiffOverlayItemMaps` 版本对比。 |
| `internal/domain/overlay_lifecycle.go` | 新增文件：`EvaluateOverlayApplyGate`（复用 `EvaluateV2WriteGate`）与 4 个生命周期流转纯校验器。 |
| `internal/domain/overlay_test.go` | 新增文件：折叠回档、排序合成、6 类冲突矩阵、权限防越权与 `TestOverlayDomain_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `materialize_revisions_and_compute_rollback_delta_exact_roundtrip`：`v1 -> v2 -> v3` 经 `ComputeRollbackDelta(v3, v1)` 生成 `v4` 折叠后与 `v1` 完全等价，且 `v3` 仍可被再次回档恢复。
2. `build_apply_plan_orders_entity_kinds_before_predicates_and_separates_principles`：谓词名 `"assigns"` 字典序小于实体类型 `"task"` 时仍先发射 `TermEntityKind` 再发射 `TermPredicate`，`PrincipleCard` 进入独立切片，500 条实体/观测/声明合并为单一 `WriteMutation`。
3. `synthesize_overlay_space_state_rebuilds_adjacency_without_mutating_base`：合成后底图 `baseSpace` 字节级不变，合成态 `Adjacency` 包含描图新增关系边。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `soft_drift_zero_rev_safe_vs_six_conflict_categories`（`CE-25`）：验证零值 `SpaceState{}`（`NextRevID==0`）不发生 `uint64` 下溢；分别触发 `CONFLICT_WIKI_VERSION`（含并发删除 `2 vs 0`）、`CONFLICT_ENTITY_EXISTS`（含已归档实体）、`CONFLICT_LEDGER_ID`（全部 5 张账本表）、`CONFLICT_TARGET_MISSING`（含级联撤回）、`CONFLICT_PEER_LINK`、`CONFLICT_ONTOLOGY`。
2. `apply_gate_delegates_to_v2_write_gate_blocking_perm_read_human_in_autopilot`（`CE-24`, `CE-28`）：`AUTOPILOT` 空间中仅有 `PermRead` 的人类用户直调 `Apply` 返回 `ErrOverlayReviewRequired`（杜绝提权）；`REVIEW_REQUIRED` 非 Owner 返回 `ErrOverlayReviewRequired`；过期 `expectedRev` 返回 `ErrStaleOverlayRevision`；已归档空间返回 `ErrSpaceArchived`。

### 3.3 对抗性与边界测试（`TestOverlayDomain_Adversarial`）
- **全要素跨空间越权拦截**：分别夹带越界 `ItemEntityReg`、`ItemObservation`、`ItemWikiDoc`（底图归属他空间）、`ItemPeerLinkPropose`/`Revoke` 与保留前缀 `ArchiveTombstone` -> 一律拒绝；
- **终态全操作拦截**：`APPLIED` / `DISCARDED` 下 `ValidateOverlayWriteOrCheckpoint`、`ValidateOverlayRollback`、`ValidateOverlaySubmitReview`、`ValidateOverlayDiscard`、`EvaluateOverlayApplyGate` 全部 fail-closed；
- **空描图与 `PENDING_REVIEW` 编辑兼容**：净变更为空返回 `ErrOverlayEmpty`；`PENDING_REVIEW` 允许继续 `WriteOrCheckpoint` / `Rollback`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿（含 `tools/hookspurity` 100% 纯度通过与 `deadcode` 零告警）。
