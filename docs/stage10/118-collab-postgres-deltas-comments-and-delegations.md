# 切片 118：`internal/collab` DraftDelta、SemanticPatch、Comment 与 Delegation PostgreSQL 行锁适配

> **所属阶段**：Stage 10 · Wave B（协同增量、语义补丁、评论与委托凭据 PostgreSQL 适配）  
> **前置依赖**：切片 `117`  
> **工作量预算**：`C=3, B=1, L=3 (utf16_delta.go 901 + semantic_patch.go 775 + comments.go 195 + delegation_store.go 510 = 2381 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

完成 `internal/collab` 中协同编辑 UTF-16 增量（`utf16_delta.go`）、语义补丁（`semantic_patch.go`）、审阅评论（`comments.go`）与委托凭据（`delegation_store.go`）的 PostgreSQL 方言与行级锁并发安全适配，确保 CodeMirror 6 多端协作、幂等回执、语义补丁、评论线程与委托令牌签发/吊销在 SQLite 与 PostgreSQL 上 100% 行为等价（`CE-36`）：

1. **协同编辑 UTF-16 增量与语义补丁行级锁适配（`internal/collab/utf16_delta.go` 901 LOC + `internal/collab/semantic_patch.go` 775 LOC）**：
   - 将 `utf16_delta.go` 中全部 `DraftCollabStore` 方法（**`SubmitDraftDelta`**、`PutUserDraftCAS`、`DeleteUserDraftCAS`、`ListDraftDeltas`、`GetDraftReceipt`）及其内部 SQL 辅助统一经 `s.rebind(...)` 适配；
   - 将包级辅助 `loadDraftByIDTx` 与 `loadContiguousDeltasTx` 重构为 `*sqliteStore` 方法 `s.loadDraftByIDTx(ctx, tx, draftID, forUpdate bool)` 与 `s.loadContiguousDeltasTx(...)`，并同步更新 `semantic_patch.go:229,235`（`ApplySemanticPatch`）的调用点，使其在 PostgreSQL 上正确完成 `rebind` 与行锁；
   - **修复 PostgreSQL `READ COMMITTED` 锁序竞态（防并发幂等回执丢失）**：
     - 在 **`SubmitDraftDelta`** 与 **`ApplySemanticPatch`** 事务内，必须**先**以 `forUpdate=true`（PostgreSQL 上执行 `SELECT ... FROM user_drafts WHERE draft_id = $1 FOR UPDATE`）锁定草稿行，**再**调用 `s.lookupIdempotencyReceiptTx(...)`，确保同一 `operation_id` 的并发请求严格串行、后到者命中已提交回执而不误报 `StaleDraftRevisionError` 或 `23505`；
     - 在 `loadDraftForCASTx`（`PutUserDraftCAS`）与 `DeleteUserDraftCAS` 上同步对 PostgreSQL 启用 `FOR UPDATE` 行锁；只读 `ListDraftDeltas` 保持无锁（`forUpdate=false`）；
   - **防 PostgreSQL `25P02`（aborted transaction）红线**：事务内任意 `INSERT` 捕获 `pgutil.IsUniqueViolation(err)`（`23505`，如并发 `PutUserDraftCAS` 建草稿或写增量/回执）时，必须立即返回映射错误并由 `defer tx.Rollback()` 回滚，**严禁**在未建 `SAVEPOINT` 的同一中止事务上继续执行后续查询；
   - 保持 `draft_idempotency_receipts` 过期清理（`expires_at <= $1`）与 RFC3339Nano 字典序比较在双后端完全一致。

2. **审阅评论（`internal/collab/comments.go`，存量 195 LOC）**：
   - 全部 4 个方法（`CreateReviewComment`、`ListReviewComments`、`SetReviewCommentResolved`、`CountUnresolvedReviewComments`）经 `s.rebind(...)` 适配双后端，整数布尔列（`resolved` `0`/`1`）与排序规则 100% 等价。

3. **委托凭据存储（`internal/collab/delegation_store.go`，存量 510 LOC）**：
   - 全部 `DelegationStore` 方法（`CreateDelegation`、`VerifyDelegationToken`、`ListDelegations`、`GetDelegation`、`RevokeDelegation`）经 `s.rebind(...)` 适配；
   - **`RevokeDelegation` 并发幂等防覆盖**：在 PostgreSQL 下加 `FOR UPDATE`（或在 `UPDATE` 条件附加 `AND revoked_at = ''`），防止并发吊销互相覆盖原始 `revoked_at` 时间戳。

**严禁触碰**：`internal/collab/store.go`、`internal/collab/overlay_store_sqlite.go`（归属 `119`）、`internal/collab/overlay_revisions_sqlite.go`（归属 `119`）、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/utf16_delta.go` | 全量 `s.rebind`、重构 `s.loadDraftByIDTx`/`s.loadContiguousDeltasTx`、先锁行再查幂等回执与防 `25P02`（存量 901 LOC）。 |
| `internal/collab/semantic_patch.go` | `ApplySemanticPatch` 接入 `s.loadDraftByIDTx(..., true)` 先行加锁与 `s.loadContiguousDeltasTx`（存量 775 LOC）。 |
| `internal/collab/comments.go` | 全部 4 个 `review_comments` 方法经 `s.rebind` 适配双后端（存量 195 LOC）。 |
| `internal/collab/delegation_store.go` | 全部 `DelegationStore` 方法经 `s.rebind` 适配与 `RevokeDelegation` 并发防覆盖（存量 510 LOC）。 |
| `internal/collab/collab_postgres_subsystems_test.go` | 新增文件：基于 `pgtest.OpenTestSchemaDB(t)` 的并发 `SubmitDraftDelta`/`ApplySemanticPatch`、评论与委托契约测试及 `TestCollabPostgresSubsystems_Adversarial`（`CE-36`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `collab_postgres_submit_delta_semantic_patch_and_idempotency_receipt`（`CE-36`）：经 `pgtest.OpenTestSchemaDB(t)` 在 PostgreSQL 上跑通 `SubmitDraftDelta`（含 Emoji UTF-16 代理对）、`ApplySemanticPatch`、`PutUserDraftCAS`、`DeleteUserDraftCAS`、`ListDraftDeltas`、`GetDraftReceipt`，验证重放相同 `operation_id` 命中幂等回执不重复递增 `draft_rev`。
2. `collab_postgres_comments_and_delegations_full_lifecycle`：跑通 `CreateReviewComment`/`ListReviewComments`/`SetReviewCommentResolved`/`CountUnresolvedReviewComments`，以及 `CreateDelegation` → `VerifyDelegationToken` → `GetDelegation`/`ListDelegations` → `RevokeDelegation` 后验证立即失效。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `collab_postgres_idempotency_payload_mismatch_and_expired_or_revoked_delegation`：同 `operation_id` 不同载荷返回冲突；过期或已吊销委托在 `VerifyDelegationToken` 被拒绝。

### 3.3 对抗性与边界测试（`TestCollabPostgresSubsystems_Adversarial`）
- **高并发 `SubmitDraftDelta` 同 `operation_id` 与同 `base_rev` 锁序验证**：8 个 goroutine 并发提交相同 `operation_id`（全部命中同一幂等结果、零 `StaleDraftRevisionError`/零 `23505`/零 `25P02`），另 8 个 goroutine 并发提交不同 `operation_id` 同 `base_rev`（严格恰好 1 个成功、其余明确返回版本冲突、无死锁）；
- **并发 `RevokeDelegation` 幂等**：多 goroutine 并发吊销同一委托，断言原始 `revoked_at` 不被覆盖且零报错。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/collab/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
