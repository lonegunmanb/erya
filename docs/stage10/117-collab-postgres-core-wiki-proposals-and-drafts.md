# 切片 117：`internal/collab` PostgreSQL 底座与 Wiki/Proposal/Saga/Draft 适配

> **所属阶段**：Stage 10 · Wave B（`internal/collab` PostgreSQL 基础设施与核心表适配）  
> **前置依赖**：切片 `114`、`114b`  
> **工作量预算**：`C=3, B=2, L=3 (store.go 1324 + delegation_store.go 510 + utf16_delta.go 901 = 2735 LOC), S=3, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在不破坏既有 `collab.Store` 接口与 `OpenSQLiteStore` / `OpenSQLiteStoreWithOptions(ctx, dbPath, opts SQLiteStoreOptions)` 源码兼容性的前提下，为 `internal/collab` 引入 PostgreSQL 底座（`OpenPostgresStore` / `OpenPostgresStoreWithOptions`）、接入 `114b` `dbmigrate` 版本化迁移，并完成 `store.go` 核心实体（Wiki 文档、修订提案、Saga 操作日志、用户私有草稿）的双后端方言适配（其余 Delta/Comment/Delegation 归属 `118`，Overlay 归属 `119`）：

1. **PostgreSQL 全量 13 表 Schema、部分唯一索引与事务化 `v1` 迁移（`internal/collab/schema_postgres.go`）**：
   - 导出 `Migrations() []dbmigrate.Migration`（归属 `dbmigrate.ComponentCollab`，`v1`）：
     - **`UpPostgres`**：完整覆盖 `collabSchema` 全部 **13 张表、6 个常规索引与 2 个部分唯一索引**：
       - `idx_overlays_space_idempotency ON overlays(space_path, idempotency_key) WHERE idempotency_key <> ''`；
       - **`idx_user_drafts_draft_id ON user_drafts(draft_id) WHERE draft_id != ''`**（对齐 `delegation_store.go:188`）；
       - 全部大整数/版本/修订号列统一声明为 **`BIGINT`**：`wiki_documents.version`、`wiki_proposals.base_version`、`wiki_saga_operations.{base_version, target_version, revision_id}`、`user_drafts.draft_rev`、`draft_deltas.{rev, base_rev}`、`draft_idempotency_receipts.result_rev`、`overlays.{description_version, base_rev_id, current_rev, applied_revision_id}`、`overlay_revisions.{rev, parent_rev, restored_from_rev}`、`overlay_revision_items.rev`、`overlay_apply_sagas.{overlay_rev, applied_revision_id, base_rev_before}`；
     - **`UpSQLite` + 事务安全 `UpFunc`（防 SQLite `SetMaxOpenConns(1)` 死锁）**：
       - `UpSQLite` 执行 `collabSchema` 幂等建表；
       - 因 `dbmigrate` `UpFunc` 运行于活跃 `*sql.Tx` 事务内且 SQLite 固定 `SetMaxOpenConns(1)`，严禁在 `UpFunc` 内调用 `*sql.DB` 或 `db.BeginTx`；将原 `ensureProposalLeaseExpiryColumn`、`ensureOverlayIdempotencyColumn` 及从 `delegation_store.go:146-254` 迁出的 `ensureUserDraftMetadataColumns`（含 `backfillLegacyDraftIDs` 与 `normalizeLegacyDraftNewlines`）全部改造为接收 `tx *sql.Tx` 的 `ensure*Tx` 并在 `UpFunc` 中仅对 `DialectSQLite` 执行，实现存量 Stage 1–9 `collab.sqlite` 零死锁平滑接管。

2. **向后兼容 `StoreOptions`、`OpenPostgresStore*` 与核心 SQL 双后端适配（`internal/collab/store.go` + 最小范围 `utf16_delta.go`/`delegation_store.go`）**：
   - **零破坏扩展选项**：在既有 `SQLiteStoreOptions`（`store.go:218`）增加 `AutoMigrate *bool`（`nil` 默认 `true`，保留 `DeltaRingLimit`/`ReceiptTTL`/`ReceiptMaxPerDraft`），并定义同构 `PostgresStoreOptions` 供 `OpenPostgresStore(ctx, dsn)` 与 `OpenPostgresStoreWithOptions(ctx, dsn, opts PostgresStoreOptions)` 使用；
   - **SQLite `!autoMigrate` 防空文件守卫**：当 `opts.AutoMigrate != nil && !*opts.AutoMigrate && dbPath != ":memory:"` 时，**先 `os.Stat(dbPath)`**，文件不存在直接返回 `dbmigrate.ErrSchemaNotInitialized`（绝不创建空 `collab.sqlite`）；
   - **PostgreSQL 连接池与脱敏**：经 `114` `pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})` 打开连接池（**严禁**调用 `db.SetMaxOpenConns(1)`），执行 `dbmigrate.Migrate` / `dbmigrate.CheckReady`，全部返回错误经 `pgutil.SanitizeError(err, dsn)` 脱敏（`CE-35`）；
   - **双后端方言辅助与核心方法适配（严格对齐 `contracts.go:271-318` 真实方法名）**：
     - 在 `sqliteStore` 新增 `dialect pgutil.Dialect`、`s.rebind(q)` 与 `s.beginWriteTx(ctx)`；
     - 适配 `store.go` 全部真实方法：`GetWikiDocument`、`PutWikiDocument`、`CreateWikiProposal`、`GetWikiProposal`、`ListWikiProposals`、`ListWikiProposalCandidates`、`AcquireProposalApproval`、`ReleaseProposalApproval`、`ReclaimStaleProposalApproval`、`CommitProposalApproval`、`RejectWikiProposal`、`PutWikiSagaOperation`、`GetWikiSagaOperation`、`GetUserDraft`、`GetUserDraftByID`、`ListUserDrafts`、`PutUserDraft`、`UpdateUserDraftByID`、`DeleteUserDraft`、`DeleteUserDraftByID`；
     - **修复两处 SQLite 专有 SQL 陷阱**：
       1. `ListWikiProposals`（`store.go:643`）与 `wikiProposalCandidatesQuery`（`store.go:681`）中的 **`json_each(?)`** 在 PostgreSQL 仅接受 JSON 对象（对数组报 `22023`）→ PostgreSQL 分支改用 **`jsonb_array_elements_text($N::jsonb)`**（或 `ANY($N::text[])`），SQLite 分支完整保留原查询以确保 `wiki_candidates_plan_test.go:27` `EXPLAIN QUERY PLAN` 命中 `idx_wiki_proposals_entity_status` 零回归；
       2. `ListWikiProposals`（`store.go:646`）与 `wikiProposalCandidatesQuery`（`store.go:685`）中的 **`LIMIT CASE WHEN ? > 0 THEN ? ELSE -1 END`** 在 PostgreSQL 报 `2201W`（`LIMIT must not be negative`）→ 改为 **`LIMIT CASE WHEN $N > 0 THEN $N ELSE NULL END`**（或 `limit <= 0` 省略 `LIMIT`）；
     - **PostgreSQL `READ COMMITTED` 并发安全**：`putDocumentTx` / `insertNewUserDraftTx` 命中 `pgutil.IsUniqueViolation(err)`（`23505`）映射为 `ErrStaleWikiVersion` / `ErrStaleDraftRevision`；`getProposalTx`、`upsertUserDraftTx`、`UpdateUserDraftByID` 在 PostgreSQL 事务内使用 `SELECT ... FOR UPDATE`；
     - **跨文件最小化写依赖闭环**：`store.go:1221`（`updateExistingDraftWithDeltaTx`）调用 `utf16_delta.go:681-715` 的两个私有函数 `insertDraftDeltaTx` 与 `pruneDraftDeltasTx`；本片仅对这 2 个私有函数接入 `s.rebind(...)`（其余 `utf16_delta.go` 逻辑留归切片 `118`），确保 `PutUserDraft`/`UpdateUserDraftByID` 在 PostgreSQL 上 100% 闭环可测。

**严禁触碰**：`internal/collab/comments.go`（归属 `118`）、`internal/collab/overlay_store_sqlite.go`（归属 `119`）、`internal/collab/overlay_revisions_sqlite.go`（归属 `119`）、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/schema_postgres.go` | 新增文件：`Migrations()`（`ComponentCollab` `v1` 全量 13 表 + 2 部分唯一索引 + `BIGINT` DDL）与 `*sql.Tx` 事务安全 SQLite 旧库补列接管。 |
| `internal/collab/store.go` | 新增 `AutoMigrate`/`PostgresStoreOptions`/`OpenPostgresStore*`/`rebind`/`beginWriteTx`，适配全部 Wiki/Proposal/Saga/Draft SQL 及 `json_each`/`LIMIT -1` 陷阱（存量 1324 LOC）。 |
| `internal/collab/delegation_store.go` | 仅移除已迁入 `schema_postgres.go` 的 `ensureUserDraftMetadataColumns`（146–254 行，防死锁；存量 510 LOC）。 |
| `internal/collab/utf16_delta.go` | 仅对 `insertDraftDeltaTx` 与 `pruneDraftDeltasTx`（681–715 行）接入 `s.rebind` 闭环草稿更新（存量 901 LOC）。 |
| `internal/collab/store_postgres_test.go` | 新增文件：Tier 1（`Migrations()`/`AutoMigrate=false`/旧库接管/`rebind` 可达，满足 `deadcode -test`）+ `pgtest.OpenTestSchemaDB` PostgreSQL 全量核心契约测试与 `TestCollabPostgresCore_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `collab_postgres_wiki_document_and_cas_conflict`（`CE-36`）：经 `pgtest.OpenTestSchemaDB(t)` 调用 `PutWikiDocument` / `GetWikiDocument`（含 `BIGINT` 版本号），验证并发 `baseVersion=0` 命中 `23505` 正确映射为 `ErrStaleWikiVersion`。
2. `collab_postgres_proposal_approval_saga_and_user_draft_lifecycle`：在 PostgreSQL 上完整跑通 `CreateWikiProposal` → `ListWikiProposals`（测试 `limit <= 0` 与非空状态数组 `jsonb_array_elements_text`）→ `ListWikiProposalCandidates` → `AcquireProposalApproval` → `PutWikiSagaOperation`/`GetWikiSagaOperation` → `CommitProposalApproval`/`RejectWikiProposal`，以及 `PutUserDraft` → `UpdateUserDraftByID`（含 `insertDraftDeltaTx`）→ `GetUserDraft`/`GetUserDraftByID`/`ListUserDrafts` → `DeleteUserDraft`/`DeleteUserDraftByID`。
3. `collab_sqlite_auto_migrate_false_and_legacy_adoption`（Tier 1 必跑，满足 `deadcode -test`）：调用 `collab.Migrations()`、`OpenSQLiteStoreWithOptions(ctx, path, SQLiteStoreOptions{AutoMigrate: &falseVal})` 对空路径返回 `ErrSchemaNotInitialized` 且零创建空文件；对存量无版本 `collab.sqlite`（含缺失 `draft_id`/`lease_expires_at`/`idempotency_key` 旧列）在事务内平滑接管零死锁；验证 `wiki_candidates_plan_test.go` 零回归。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `collab_open_postgres_store_rejects_empty_and_redacts_unreachable_dsn`：空 DSN 与不可达含密码 DSN 经 `pgutil.SanitizeError` 脱敏返回。

### 3.3 对抗性与边界测试（`TestCollabPostgresCore_Adversarial`）
- **幂等重复打开**：对同一 PostgreSQL Schema 连续两次 `OpenPostgresStore` 100% 成功无报错、不丢存量数据；
- **并发 `AcquireProposalApproval` 互斥**：多 goroutine 并发争抢同一提案审批租约，严格保证仅 1 个调用者成功。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/...` 全绿（含 `wiki_candidates_plan_test.go` 与全部存量 SQLite 测试零回归）。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test`）。
