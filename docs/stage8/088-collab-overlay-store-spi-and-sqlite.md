# 切片 088：存储无关 `OverlayStore` SPI、ANSI SQLite 实现与可移植契约套件

> **所属阶段**：Stage 8 · Wave A（持久化 SPI 与可切换存储底座）  
> **前置依赖**：切片 `087`  
> **工作量预算**：`C=3, B=2, L=3 (store.go 1229 + contracts.go 309 = 1538 LOC), S=3, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/collab` 中设计**面向未来 PostgreSQL / 其他关系型数据库无缝切换**的独立 `OverlayStore` 接口与默认 SQLite 实现（零 CGo），不改动既有 `collab.Store` 接口签名（避免破坏 `internal/server` 中的 `draftAuthzStore` / `wikiManifestCommitStore` 等包装层）：

1. **独立 `OverlayStore` SPI 与 `ReviewCommentStore` 拆分（`overlay_store.go`）**：
   - `OverlayStore` 为**独立接口**（由 `*sqliteStore` 实现，调用方按 `server.go:resolveDelegationStore` 同款模式获取，绝不向 `collab.Store` 追加方法）；全部方法仅使用 `context.Context` + `internal/domain` / `internal/protocol` 纯值类型，严禁暴露 `*sql.DB`、SQLite 错误码或进程内内存锁；
   - 提取最小 `ReviewCommentStore` 接口（仅含既有 4 个评论方法：`CreateReviewComment`/`ListReviewComments`/`SetReviewCommentResolved`/`CountUnresolvedReviewComments`，已由 `collab.Store` 与 `*sqliteStore` 天然满足），供可移植契约套件统一验证留言能力；
   - 在 `internal/collab/contracts.go` 新增 `CommentTargetOverlay CommentTargetKind = "OVERLAY"`（复用既有 `reviewCommentTargetFilter` 按 `(target_kind='OVERLAY', target_id=overlay_id, space_path=overlay.SpacePath)` 空间隔离，零改动 `comments.go`）；
   - 核心方法与精确语义冻结：
     - `CreateOverlay(ctx, meta)`：初始化 `Status = DRAFT`、`CurrentRev = 0`、`DescriptionVersion = 1`（首次提交产生 `v1`）；
     - `GetOverlay` / `ListOverlays(ctx, spacePath, statusFilter)`；
     - `UpdateOverlayDescription(ctx, overlayID, expectedDescVer uint64, markdown string, editor string)`：显式 `description_version` CAS；
     - `StageWorkingOps(ctx, overlayID, ops []domain.OverlayItemOp, editor string)` / `GetWorkingOps` / `ClearWorkingOps`（Working Buffer 自动暂存）；
     - `CommitOverlayRevision(ctx, overlayID, expectedRev uint64, ops []domain.OverlayItemOp, author protocol.CallerPrincipal, summary string, clearWorking bool)`：
       - `clearWorking=true && len(ops)==0`（纯 Checkpoint）：单事务读取 `overlay_working_items` 作为本次变更并清空 Buffer；若 Buffer 为空返回 `domain.ErrOverlayEmpty` 且不递增 `current_rev`；
       - `clearWorking=true && len(ops)>0`：按「Working Buffer 在前、`ops` 在后」内存折叠并按 `ItemKey` 去重（防 `(overlay_id, rev, item_key)` 主键冲突），提交 `v(K+1)` 并清空 Buffer；
       - `clearWorking=false && len(ops)>0`：保持既有 Working Buffer 不动，对 `ops` 按 `ItemKey` 内存去重后提交 `v(K+1)`；
       - 对当前折叠态中不存在的 `ItemKey` 执行 `DELETE` 视为 no-op 过滤，过滤后无净变更返回 `domain.ErrOverlayEmpty`；
     - `RollbackOverlayToRev(ctx, overlayID, expectedRev, targetRev uint64, author protocol.CallerPrincipal, summary string)`：
       - 委托 `domain.ValidateOverlayRollback` 校验非终态、`expectedRev == current_rev`、`1 <= targetRev < expectedRev`；
       - 委托 `domain.MaterializeOverlayItems` + `domain.ComputeRollbackDelta` 计算净差分，在同事务内**原子清空 `overlay_working_items`**（防陈旧暂存污染回档态），生成非破坏性新版本 `v(N+1)`（记录 `restored_from_rev = targetRev`；即使净差分为空也记录 `item_count = 0` 的审计版本）；
     - `ListOverlayRevisions`、`LoadOverlayMaterializedItems(ctx, overlayID, upToRev uint64, includeWorking bool)`（`upToRev==0` 读最新 `current_rev`；`upToRev > current_rev` 报错；`0 < upToRev < current_rev && includeWorking` 报错）、`DiffOverlayRevisions(ctx, overlayID, fromRev, toRev uint64)`；
     - `TransitionOverlayStatus(ctx, overlayID, expectedRev uint64, fromStatuses []domain.OverlayStatus, toStatus domain.OverlayStatus, appliedRevID uint64)`：`expectedRev > 0` 强制 `current_rev` CAS，`expectedRev == 0` 仅校验状态（用于 `Discard`/`SubmitReview`）。

2. **幂等 `OverlayApplySaga` 模型与 `Discard`-vs-`Apply` 原子并发栅栏**：
   - 冻结 `OverlayApplySaga` 结构与 `OverlayApplySagaPhase` 枚举（`STARTED`、`ENTITIES_REGISTERED`、`SPACE_MUTATED`、`WIKI_AND_LINKS_APPLIED`、`COMPLETED`、`FAILED`），包含 `OverlayID`（PK）、`OperationID`、`SpacePath`、`OverlayRev`、`Phase`、`AppliedRevisionID`、`BaseRevBefore`、`SoftDrift`、`RegisteredEntityIDs`、`AppliedWikiEntities`、`LastError`、`CreatedAt`、`UpdatedAt`；
   - **单调防覆写**：`UpsertOverlayApplySaga` 严禁将已持久化的 `AppliedRevisionID > 0` 覆写为 `0` 或不同值，且当存在非 `FAILED` 活跃 Saga 时拒绝竞争性的不同 `OperationID`/`OverlayRev`；
   - **原子防竞争栅栏（支撑 `092` `DiscardedNeverApplies`）**：Step 1 创建 Saga 时在同事务内校验 `overlays.status IN ('DRAFT','PENDING_REVIEW') AND overlays.current_rev == saga.OverlayRev`；对称地，`TransitionOverlayStatus(..., toStatus=DISCARDED)` 若检测到 `overlay_apply_sagas` 存在 `phase != 'FAILED'` 的记录必须 fail-closed 拒绝。

3. **ANSI SQL 规范化表结构与 PostgreSQL 可移植铁律**：
   - 在 `internal/collab/store.go` 的 `collabSchema` 追加 5 张表：`overlays`、`overlay_revisions`、`overlay_revision_items`、`overlay_working_items`、`overlay_apply_sagas`；
   - **PostgreSQL 可移植禁令**：描图 DML 严禁使用 `INSERT OR REPLACE`（统一用标准 `INSERT ... ON CONFLICT (...) DO UPDATE SET ...`）、`AUTOINCREMENT`、`json_each`、`LIMIT -1`、`PRAGMA`；因 SQLite 连接未开启 `foreign_keys=ON`，所有引用完整性与 `overlay_working_items` 清理一律在显式 SQL 事务内完成，不依赖 `ON DELETE CASCADE`；所有时间戳归一化为既有定宽 UTC `storedTimeLayout`（`2006-01-02T15:04:05.000000000Z`）确保跨库词典序一致；
   - **精确错误区分**：当乐观锁 `UPDATE ... WHERE overlay_id = ? AND current_rev = ?` 返回 `RowsAffected == 0` 时，事务内显式回查区分 `collab.ErrNotFound`、`domain.ErrOverlayTerminal` 与 `domain.ErrStaleOverlayRevision`，严禁混为一谈。

4. **可移植存储契约测试套件（`overlay_store_contract_test.go`）**：
   - 导出 `RunOverlayStoreContractSuite(t *testing.T, factory func(t *testing.T) (OverlayStore, ReviewCommentStore))`，由 SQLite 跑通全量并发 CAS、1,000 条批写、回档、Saga 栅栏与多留言人断言，未来接 PostgreSQL 只需复用同一套件。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/cli/*`、`web/*`，以及既有 `collab.Store` 接口签名。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/store.go` | 在 `collabSchema` 追加 5 张 ANSI SQL 描图建表与索引语句（存量 1229 LOC）。 |
| `internal/collab/contracts.go` | 新增 `CommentTargetOverlay CommentTargetKind = "OVERLAY"` 常量，不改动 `Store` 接口（存量 309 LOC）。 |
| `internal/collab/overlay_store.go` | 新增文件：独立 `OverlayStore`、`ReviewCommentStore` 接口与 `OverlayApplySaga` 模型定义。 |
| `internal/collab/overlay_store_sqlite.go` | 新增文件：SQLite 描图元数据 CRUD、说明 CAS、状态流转与 Saga 原子栅栏实现。 |
| `internal/collab/overlay_revisions_sqlite.go` | 新增文件：SQLite Working Buffer、增量版本提交、非破坏回档、折叠与两版 Diff 实现。 |
| `internal/collab/overlay_store_contract_test.go` | 新增文件：可移植 `RunOverlayStoreContractSuite`（含并发 CAS、1,000 条批写、Saga 栅栏与 `TestOverlayStore_Adversarial`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `working_buffer_stage_then_checkpoint_creates_clean_revision`：建描图（`v0`）→ 提交初始 `v1` → 连续 3 次 `StageWorkingOps` 覆写同一实体不增加 `current_rev` → `CommitOverlayRevision(..., clearWorking=true)` 原子生成 `v2` 并清空 Working Buffer。
2. `rollback_to_earlier_rev_clears_working_and_preserves_history_and_comments`（`CE-26`）：`v1→v2→v3` 后写入未提交 Working Buffer，再回档至 `v1` 生成 `v4`（`restored_from_rev=1`），验证 Working Buffer 已清空、`LoadOverlayMaterializedItems(v4)` 与 `v1` 一致、且历史 `v2/v3` 与挂在 `CommentTargetOverlay` 上的多条留言完好。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `concurrent_commit_and_error_disambiguation`（`CE-24`）：并发提交相同 `expectedRev` 恰有 1 个成功、另 1 个返回 `ErrStaleOverlayRevision`；不存在的 `overlay_id` 返回 `collab.ErrNotFound`；终态返回 `domain.ErrOverlayTerminal`。
2. `discard_vs_active_apply_saga_atomic_fence`（`CE-27`）：Step 1 已创建 `STARTED` Saga 时调用 `TransitionOverlayStatus(..., DISCARDED)` 必被拒；已 `DISCARDED` 的描图调用 `UpsertOverlayApplySaga` 必被拒。

### 3.3 对抗性与边界测试（`TestOverlayStore_Adversarial`）
- **1,000 条批写与增量存储验证**：单事务批写 1,000 条目后仅改 1 条提交新版本，验证新版本 `overlay_revision_items` 仅增 1 行且同批重复 `ItemKey` 正确去重不触发 PK 冲突；
- **空 Checkpoint 与非法 `includeWorking` 边界**：空 Buffer 调纯 Checkpoint 返回 `ErrOverlayEmpty` 不增版；`LoadOverlayMaterializedItems(upToRev=1, includeWorking=true)`（当 `current_rev=3`）明确报错；
- **Saga `AppliedRevisionID` 单调性与多留言人**：二次 `UpsertOverlayApplySaga` 传 `AppliedRevisionID=0` 绝不覆写已落盘的 `AppliedRevisionID=42`；人类与 Agent 交替追加 5 条带 `anchor_ref` 留言按时间序完整返回。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
