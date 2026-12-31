# 切片 106：`CreateOverlay` 空间级幂等键与既有库兼容迁移

> **所属阶段**：Stage 9 · Wave A（纯净仓前置底座，零外部依赖）  
> **前置依赖**：Stage 8 完工（与 `103`–`105`、`106b` 可并行）  
> **工作量预算**：`C=3, B=2, L=3 (overlay_types.go 257 + collab/store.go 1288 + overlay_store.go 65 + overlay_store_sqlite.go 570 + overlay_service.go 632 + handlers_overlay.go 588 = 3400 LOC), S=3, G=0 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

消除 `nib` Worker 崩溃重跑制造孤儿描图纸的隐患（修复对抗审查 **F9**；外链防 SSRF 守卫独立拆至切片 `106b` 保障两片均严格 `SWU <= 11`）：

1. **领域模型与严格格式校验（`internal/domain/overlay_types.go`）**：
   - 在 `domain.OverlayMeta`（`:28-42`）新增可选字段 `IdempotencyKey string` (`json:"idempotency_key,omitempty"`)；
   - 提供纯校验函数 `ValidateOverlayIdempotencyKey(key string) error`：空串合法（表示不启用去重）；非空时长度上限 `128`，仅允许 `[A-Za-z0-9:_-]`（零 `reflect`/I/O，100% `hookspurity` 纯度）。

2. **ANSI SQL 兼容迁移与存储层单事务幂等创建（`collab/store.go` + `overlay_store.go` + `overlay_store_sqlite.go`）**：
   - **修复迁移顺序陷阱（防旧库启动报 `no such column`）**：
     - 效仿 `delegation_store.go:188`，**严禁**将 `idx_overlays_space_idempotency` 放进先于列迁移执行的 `collabSchema`；
     - 在 `initCollabSchema` 中追加 `ensureOverlayIdempotencyColumn(db)`：先检查并按需执行 `ALTER TABLE overlays ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT ''`，**之后**再创建标准部分唯一索引 `CREATE UNIQUE INDEX IF NOT EXISTS idx_overlays_space_idempotency ON overlays(space_path, idempotency_key) WHERE idempotency_key <> ''`（SQLite 与 PostgreSQL 均原生支持）；
   - **SPI 签名与全量调用点同步**：
     - `OverlayStore.CreateOverlay(ctx, meta domain.OverlayMeta) (domain.OverlayMeta, bool, error)` 返回 `(meta, created, err)`；
     - 在 `overlay_store_sqlite.go` 更新 `overlayMetaSelectColumns`（`:18-20`）与 `scanOverlayMeta`（`:31-58`）持久化/读取 `idempotency_key`，并将 `CreateOverlay` 完整包入 `BeginTx` 事务：
       - `meta.IdempotencyKey == ""`：直接插入返回 `(createdMeta, true, nil)`；
       - `meta.IdempotencyKey != ""`：若同 `(space_path, idempotency_key)` 尚不存在则插入返回 `(createdMeta, true, nil)`；若命中已有行（含并发唯一约束冲突后回查）：
         - **防跨主体劫持与载荷一致性校验**：仅当 `existing.AuthorPrincipal == meta.AuthorPrincipal && existing.Title == meta.Title && existing.DescriptionMarkdown == meta.DescriptionMarkdown` 时返回 `(existing, false, nil)`（即使 `existing.Status` 已进入 `APPLIED` 或 `DISCARDED` 终态，也精确返回 `(existing, false, nil)`，让重试 Worker 观测到终态并安全停机，绝不新建第二张描图）；
         - 任何主体或标题/说明不一致一律返回 **`collab.ErrIdempotencyConflict`**。

3. **L3 服务层与 REST 处理器（`overlay_service.go` + `handlers_overlay.go`）**：
   - 在 `overlayCreateReq`（`handlers_overlay.go:63-67`）与 `overlayCreateRequest`（`overlay_service.go:81-85`）透传 `idempotency_key`；非法格式返回 `400 INVALID_INPUT`；
   - 在 `overlayStoreFailure`（`overlay_service.go:613-632`）显式映射 `collab.ErrIdempotencyConflict` → `409 Conflict`（`ErrCodeIdempotencyConflict = "IDEMPOTENCY_CONFLICT"`）；
   - `OverlayService.CreateOverlay` 返回 `(OverlayDetail, bool, *overlayError)`：当 `!created` 时**必须调用 `s.detailFor(ctx, meta)`** 补齐准确的 `RevisionCount`/`ItemCount`/`HasWorkingChanges`（避免返回全零陈旧计数）；
   - `handleCreateOverlay`（`handlers_overlay.go:172-194`）按 `created` 返回 `201 Created`（首次）或 `200 OK`（幂等复用）。

**严禁触碰**：`internal/actor/*`、`internal/cli/*`、`internal/mcpserver/*`、`internal/ingest/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/overlay_types.go` | 为 `OverlayMeta` 增加 `IdempotencyKey` 与纯函数 `ValidateOverlayIdempotencyKey`（存量 257 LOC）。 |
| `internal/collab/store.go` | 新增 `ensureOverlayIdempotencyColumn`（先 `ALTER TABLE` 再建部分唯一索引 `idx_overlays_space_idempotency`）（存量 1288 LOC）。 |
| `internal/collab/overlay_store.go` | 更新 `CreateOverlay` 签名为 `(domain.OverlayMeta, bool, error)`（存量 65 LOC）。 |
| `internal/collab/overlay_store_sqlite.go` | 更新 `overlayMetaSelectColumns`/`scanOverlayMeta` 与 `BeginTx` 幂等创建/冲突判定（存量 570 LOC）。 |
| `internal/collab/overlay_store_contract_test.go` | 适配新 `CreateOverlay` 签名并在 `RunOverlayStoreContractSuite` 增补幂等复用/冲突/终态/并发/旧库升级测试（存量 1152 LOC）。 |
| `internal/server/overlay_service.go` | 透传 `IdempotencyKey`、`overlayStoreFailure` 映射 `409 IDEMPOTENCY_CONFLICT`、`!created` 调 `s.detailFor`（存量 632 LOC）。 |
| `internal/server/handlers_overlay.go` | 在 `overlayCreateReq` 加 `idempotency_key` 并在 `handleCreateOverlay` 区分 `201 Created` / `200 OK`（存量 588 LOC）。 |
| `internal/server/overlay_api_test.go` | 新增 REST 幂等复用 `201`→`200`、跨主体 `409`、非法 key `400` 与并发测试（存量 890 LOC）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `create_overlay_idempotency_reuses_same_id_and_returns_accurate_detail`（`CE-34`）：以 `(space_path="/markets/us-sec", idempotency_key="ingest:task-001")` 首次 `POST /api/v1/overlays` 返回 `201 Created`（分配 `ov_<12hex>`），提交 `v1` 后再以同载荷重发返回 `200 OK`、同一 `ov_<12hex>` 且 `revision_count == 1`；不同空间可用同 key，空 key 每次新建。
2. `legacy_sqlite_db_without_idempotency_column_upgrades_cleanly`：先用旧版无 `idempotency_key` 列的 `overlays` 表建库并插入 1 行，再调 `OpenSQLiteStore` 断言迁移与部分唯一索引创建 100% 成功且旧行完好。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cross_principal_or_mismatched_payload_returns_409_idempotency_conflict`：Principal B 用 Principal A 的 `(space_path, idempotency_key)` 创建，或 Principal A 用同 key 但不同 `title`/`description_markdown` 创建，一律返回 `409 IDEMPOTENCY_CONFLICT`。
2. `invalid_idempotency_key_returns_400`：含空白、特殊符号或超过 128 字符返回 `400 INVALID_INPUT`。

### 3.3 对抗性与边界测试（`RunOverlayStoreContractSuite` & `overlay_api_test.go`）
- **终态（`APPLIED`/`DISCARDED`）幂等重放**：已有描图已 `DISCARDED` 或 `APPLIED` 后，同主体同载荷重发 `CreateOverlay` 返回 `200 OK` + 该终态 `OverlayMeta`（绝不新建第二张）；
- **10 协程并发 `CreateOverlay` 竞态**：10 个 goroutine 并发携带同一 `idempotency_key` 调用 `CreateOverlay`，断言全部成功且返回同一个 `ov_<12hex>`（恰 1 个 `created=true`、9 个 `created=false`）。

---

## 4. 验收门禁

1. `go test -race -count=1 -run 'TestOverlayStore|TestOverlayAPI' ./internal/collab ./internal/server` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `tools/hookspurity` 与 `deadcode` 零告警）。
