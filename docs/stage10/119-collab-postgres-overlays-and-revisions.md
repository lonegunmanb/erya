# 切片 119：`internal/collab` Overlay 与 OverlayRevision PostgreSQL 适配及双后端契约套件

> **所属阶段**：Stage 10 · Wave B（描图纸 Overlay 全量 PostgreSQL 化）  
> **前置依赖**：切片 `117`、`118`（`RunOverlayStoreContractSuite` 同步依赖 `118` 的 `ReviewCommentStore` PostgreSQL 适配）  
> **工作量预算**：`C=3, B=1, L=1 (overlay_store_sqlite.go 628 + overlay_revisions_sqlite.go 532 = 1160 LOC), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

完成 Stage 8/9 核心数据结构 `OverlayStore` SPI（5 张表：`overlays`、`overlay_working_items`、`overlay_revisions`、`overlay_revision_items`、`overlay_apply_sagas`；留言沿用 `118` 已适配的 `review_comments` / `ReviewCommentStore`）的 PostgreSQL 适配，并用**同一套存量 `RunOverlayStoreContractSuite`** 同时验证 SQLite 与 PostgreSQL 100% 语义等价（`CE-36`）：

1. **描图纸主表与 Apply Saga PostgreSQL 适配（`internal/collab/overlay_store_sqlite.go`，存量 628 LOC）**：
   - 适配全部真实方法：`CreateOverlay`、`GetOverlay`、`ListOverlays`、`UpdateOverlayDescription`、`TransitionOverlayStatus`、`UpsertOverlayApplySaga`、`GetOverlayApplySaga`（注：所有 upsert 均已使用标准 `ON CONFLICT (...) DO UPDATE SET ...`，无需重写 `INSERT OR REPLACE`）；
   - 将文件内包级 SQL 辅助函数（`loadOverlayMeta`、`disambiguateOverlayCAS`、`loadOverlayMetaByIdempotencyKey`、`disambiguateOverlayDescriptionCAS`、`ensureNoActiveOverlayApplySaga`、`updateOverlayStatusTx`、`disambiguateOverlayStatusCAS`、`loadOverlayApplySagaOptional`、`queryOverlayApplySaga`、`writeOverlayApplySaga`）重构为 `(s *sqliteStore)` 方法以统一接入 `s.rebind(...)`，并提供 `s.loadOverlayMetaTx(ctx, tx, overlayID, forUpdate bool)`；
   - **`CreateOverlay` 空间级幂等键并发安全**：保留 `overlay_store_sqlite.go:115-120` 在 `INSERT` 命中 `pgutil.IsUniqueViolation(err)`（SQLSTATE `23505`）时先 `_ = tx.Rollback()` 再经 `s.db` 回查 `s.loadOverlayMetaByIdempotencyKey` 的模式（天然规避 PostgreSQL `25P02` 中止事务错误），校验作者与载荷一致则复用返回 `created=false`，否则返回 `collab.ErrIdempotencyConflict`；
   - **`FOR UPDATE` 原子状态与 Saga 围栏（防 `READ COMMITTED` 竞态）**：
     - 在 `TransitionOverlayStatus`、`UpsertOverlayApplySaga` 与 `UpdateOverlayDescription` 中，PostgreSQL 事务入口必须**先**以 `forUpdate=true`（`SELECT ... FROM overlays WHERE overlay_id = $1 FOR UPDATE`）锁定父 `overlays` 行，再检查 `overlay_apply_sagas` 活跃记录或推进状态/描述版本，彻底串行化 `Discard` 与 `UpsertOverlayApplySaga` 并发围栏（`testOverlaySagaFence/concurrent_start_and_discard`）及 CAS 乐观锁；
   - **修复 `pgx` `int4`/`BIGINT` 类型推导陷阱（`overlay_store_sqlite.go:259,264`）**：`updateOverlayStatusTx` 中的 `CASE WHEN ? > 0 THEN ? ELSE applied_revision_id END` 在 PostgreSQL/`pgx` 下会将 `$2` 误推导为 `int4`；在持有 `FOR UPDATE` 行锁后直接于 Go 侧计算 `nextAppliedRev` 并绑定 `SET status = ?, applied_revision_id = ?, updated_at = ?`。

2. **描图纸暂存区、版本快照与回档 PostgreSQL 适配（`internal/collab/overlay_revisions_sqlite.go`，存量 532 LOC）**：
   - 适配全部真实方法：`StageWorkingOps`、`GetWorkingOps`、`ClearWorkingOps`、`CommitOverlayRevision`、`RollbackOverlayToRev`、`ListOverlayRevisions`、`LoadOverlayMaterializedItems`、`DiffOverlayRevisions`；
   - 将文件内包级 SQL 辅助（`loadOverlayWorkingOps`、`clearOverlayWorkingOpsTx`、`effectiveOverlayCommitOps`、`writeOverlayRevisionTx`、`insertOverlayRevisionItemsTx`、`materializeOverlayItems`、`loadOverlayRevisionDeltas`）重构为 `(s *sqliteStore)` 方法并接入 `s.rebind(...)`；
   - 在 `StageWorkingOps`、`ClearWorkingOps`、`CommitOverlayRevision`、`RollbackOverlayToRev` 事务入口对 PostgreSQL 锁定父 `overlays` 行（`forUpdate=true`），保证暂存、清空、提交版本与回档零竞态；保留 `LoadOverlayMaterializedItems` 的 `sql.LevelRepeatableRead, ReadOnly: true` MVCC 快照一致性。

3. **解除契约测试静默绕过并复跑双后端套件（`internal/collab/overlay_store_contract_test.go` + `internal/collab/overlay_store_postgres_test.go`）**：
   - **修复 `overlay_store_contract_test.go:670` 静默绕过陷阱**：将 `if _, ok := f.store.(*sqliteStore); ok` 收紧为 `if st, ok := f.store.(*sqliteStore); ok && st.dialect == pgutil.DialectSQLite`，确保 PostgreSQL 后端真实执行 `runOverlayMaterializeSnapshotRounds` 而非误入 SQLite 临时文件分支；
   - 新增 `internal/collab/overlay_store_postgres_test.go`，经 `pgtest.OpenTestSchemaDB(t)` 直接调用 `RunOverlayStoreContractSuite(t, factory)` 验证全套契约（含 `domain.ErrStaleOverlayRevision`、`domain.ErrOverlayTerminal`、`domain.ErrOverlayEmpty`、`collab.ErrIdempotencyConflict`、`collab.ErrNotFound`）。

**严禁触碰**：`internal/collab/overlay_store.go`（冻结 SPI 零签名改动）、`internal/domain/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/overlay_store_sqlite.go` | 重构包级 SQL 辅助为 `*sqliteStore` 方法、全量 `s.rebind`、`FOR UPDATE` 围栏与 Go 侧计算 `nextAppliedRev`（存量 628 LOC）。 |
| `internal/collab/overlay_revisions_sqlite.go` | 重构包级 SQL 辅助为 `*sqliteStore` 方法、全量 `s.rebind` 与写路径 `FOR UPDATE` 行锁（存量 532 LOC）。 |
| `internal/collab/overlay_store_contract_test.go` | 仅收紧第 670 行 `st.dialect == pgutil.DialectSQLite` 判断，防止 PostgreSQL 绕过 MVCC 快照并发契约测试（测试文件）。 |
| `internal/collab/overlay_store_postgres_test.go` | 新增文件：基于 `pgtest.OpenTestSchemaDB(t)` 复跑 `RunOverlayStoreContractSuite` 与 `TestOverlayPostgresStore_Adversarial`（`CE-36`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `overlay_postgres_passes_full_overlay_store_contract_suite`（`CE-36`）：经 `pgtest.OpenTestSchemaDB(t)` 运行 `RunOverlayStoreContractSuite`，覆盖 `CreateOverlay`、`StageWorkingOps`/`ClearWorkingOps`、`CommitOverlayRevision`、`RollbackOverlayToRev`、`LoadOverlayMaterializedItems`（含真实 PG `runOverlayMaterializeSnapshotRounds`）、`DiffOverlayRevisions`、`UpdateOverlayDescription`、`TransitionOverlayStatus`、`UpsertOverlayApplySaga` 与 `ReviewCommentStore` 线程全链路。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `overlay_postgres_idempotency_conflict_and_rollback_before_lookup`：同空间同 `idempotency_key` 并发创建（同载荷复用、异作者/异载荷返回 `collab.ErrIdempotencyConflict`），严格验证 `23505` 回滚后回查零 `25P02` 错误。

### 3.3 对抗性与边界测试（`TestOverlayPostgresStore_Adversarial`）
- **并发 `CommitOverlayRevision` / `TransitionOverlayStatus` CAS 竞争与 Saga 围栏**：多 goroutine 持相同 `expected_overlay_rev` 并发提交版本，断言 `FOR UPDATE` 下恰好 1 个成功、其余明确返回 `domain.ErrStaleOverlayRevision`；并发 `UpsertOverlayApplySaga` 与 `TransitionOverlayStatus(OverlayDiscarded)` 严格互斥，绝不出现 `DISCARDED` + 活跃 `STARTED` Saga。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
