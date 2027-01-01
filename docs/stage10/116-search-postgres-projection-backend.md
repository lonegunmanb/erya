# 切片 116：`internal/search` PostgreSQL 全文检索投影后端（`BackendPostgresHybrid`）与双后端迁移

> **所属阶段**：Stage 10 · Wave A（全文检索投影 PostgreSQL 后端与迁移版本化）  
> **前置依赖**：切片 `114`、`114b`  
> **工作量预算**：`C=3, B=2, L=1 (sqlite_fts5.go 946 LOC + 新增 migrations.go / postgres_fts.go), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

实现 `internal/search/spi.go` 预留的 `BackendPostgresHybrid` 投影后端（完整实现 `search.ProjectionBackend` SPI），同时将 SQLite FTS5 与 PostgreSQL 建表统一纳入 `114b` 的 `internal/dbmigrate` 版本化管理，保障 `--store postgresql` 下零本地 `search.sqlite` 且与 `SQLiteFTS5Backend` 100% 检索/安全裁剪/游标契约等价（`CE-37`）：

1. **双后端版本化迁移与 SQLite `AutoMigrate` 适配（`internal/search/migrations.go` + `internal/search/sqlite_fts5.go`）**：
   - 新增 `internal/search/migrations.go` 导出 `Migrations() []dbmigrate.Migration`（归属 `dbmigrate.ComponentSearch`，`v1`）：
     - **`UpSQLite`**：沿用 `sqlite_fts5.go:22-41` 原有 `documents_meta`、`documents_fts` 与 `projection_checkpoint` 幂等 DDL（平滑接管存量 Stage 4–9 `search.sqlite`）；
     - **`UpPostgres`**：创建 `search_documents`（`doc_id TEXT PRIMARY KEY`、`space_path TEXT NOT NULL`、`kind TEXT NOT NULL`、`entity_id TEXT NOT NULL DEFAULT ''`、`title TEXT NOT NULL`、`body TEXT NOT NULL`、`stemmed_text TEXT NOT NULL DEFAULT ''`、`rev_id BIGINT NOT NULL DEFAULT 0`、`updated_cursor BIGINT NOT NULL DEFAULT 0`、`search_tsv TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple', stemmed_text)) STORED`）、索引 `idx_search_documents_tsv`（`GIN (search_tsv)`）与 `idx_search_documents_space_kind`（`(space_path, kind)`），以及 **`projection_checkpoint`**（`id INTEGER PRIMARY KEY CHECK (id = 1)`、`journal_epoch BIGINT NOT NULL`、`last_cursor BIGINT NOT NULL`）；
   - 在 `internal/search/sqlite_fts5.go`（存量 946 LOC）新增 `OpenSQLiteFTS5WithOptions(ctx context.Context, dbPath string, autoMigrate bool) (*SQLiteFTS5Backend, error)`（保留 `OpenSQLiteFTS5(ctx, dbPath)` 为 `autoMigrate=true` 的零破坏包装）：
     - 当 `!autoMigrate && dbPath != ":memory:"` 时，**先 `os.Stat(dbPath)`**，文件不存在直接返回 `dbmigrate.ErrSchemaNotInitialized`（绝不创建空 `search.sqlite`）；
     - 以 `dbmigrate.Migrate` / `dbmigrate.CheckReady` 替换原内联建表语句。

2. **完整实现 `search.ProjectionBackend` SPI（`internal/search/postgres_fts.go`，`spi.go:61-69`）**：
   - 导出 `OpenPostgresProjection(ctx context.Context, dsn string) (*PostgresBackend, error)` 与 `OpenPostgresProjectionWithOptions(ctx context.Context, dsn string, autoMigrate bool) (*PostgresBackend, error)`：
     - 经 `114` 的 `pgutil.OpenDB` 打开连接池并调用 `dbmigrate.Migrate` 或 `dbmigrate.CheckReady`；所有错误经 `pgutil.SanitizeError(err, dsn)` 脱敏（`CE-35`）；
   - **严格实现 `ProjectionBackend` 全部 7 个接口方法（零编造方法名）**：
     - `UpsertDocuments(ctx, docs)`：调用 `normalizeDocument` 与 `uint64ToInt64Checked`（拒绝 `uint64 > math.MaxInt64`），计算 `stemmed_text = stemSearchText(title) + " " + stemSearchText(body)`，单事务 `INSERT ... ON CONFLICT (doc_id) DO UPDATE`；
     - `ReplaceSpaceDocuments(ctx, spacePath, docs)`：经 `domain.NormalizeSpacePath` 校验并拒绝 `doc.SpacePath != spacePath`，单事务先删该空间旧文档再批量 Upsert；
     - `ResetAll(ctx)`：单事务清空 `search_documents` 与 `projection_checkpoint`；
     - `LoadCheckpoint(ctx)` / `SaveCheckpoint(ctx, cp)`：读写 `projection_checkpoint`（`JournalEpoch`、`LastCursor`），严格复用 `int64ToUint64Checked` / `uint64ToInt64Checked`（拒绝负值与溢出）；
     - `Query(ctx, q SearchQuery) (SearchResponse, error)`：
       - **安全裁剪（100% 复用 `sqlite_fts5.go` 同包纯逻辑，零前缀混淆）**：严格按 `q.AllowedSpacePrefixes`、`q.DeniedVaultFencePrefixes`、`q.SpacePrefix`、`q.Kinds`、`clampLimit(q.Limit)`（默认 `20`、上限 `200`）裁剪；`len(q.AllowedSpacePrefixes) == 0` 直接 fail-closed 返回非 nil 空切片 `SearchResponse{Hits: []SearchHit{}}`；复用 `normalizeScopePrefixes`、`buildScopeClause`、`withinClause`、`rowInQueryScope`（含 Vault Fence 与子空间重授权语义）并经 `pgutil.Rebind(pgutil.DialectPostgres, ...)` 改写；
       - **中英文与 Porter 词干双路等价匹配**：英文词干经 `plainto_tsquery('simple', stemSearchText(q.Query))` 匹配 `search_tsv`（`ts_rank` 评分），叠加与 `buildSubstringClause` 等价的多分词 `AND` 子串回退（对空格拆分后的每个词元执行 `STRPOS(LOWER(title || ' ' || body), LOWER($n)) > 0` 或转义 `ILIKE ... ESCAPE '\'`），覆盖跨标题/正文的 CJK 与符号词条；
       - **确定性排序与摘要**：严格 `ORDER BY score DESC, doc_id ASC`（对齐 `sqlite_fts5.go:336,353`），复用 `makeSnippet`；
     - `Close() error`：安全幂等关闭连接池。

**严禁触碰**：`internal/search/spi.go`、`internal/search/indexer.go`、`internal/domain/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/search/migrations.go` | 新增文件：导出 `Migrations() []dbmigrate.Migration`（`ComponentSearch` `v1`，含 `UpSQLite` 与 `UpPostgres` `stemmed_text`/`search_tsv`/`projection_checkpoint`）。 |
| `internal/search/sqlite_fts5.go` | 新增 `OpenSQLiteFTS5WithOptions` 接入 `dbmigrate` 与 `!autoMigrate` `os.Stat` 防空文件守卫（存量 946 LOC）。 |
| `internal/search/postgres_fts.go` | 新增文件：`OpenPostgresProjection*` 与 `ProjectionBackend` 全部 7 方法实现（复用同包词干/裁剪/摘要纯函数 + `pgutil.Rebind`）。 |
| `internal/search/postgres_fts_test.go` | 新增文件：Tier 1（`Migrations()`/`OpenSQLiteFTS5WithOptions`/`OpenPostgresProjection*` 校验与查询构建可达，满足 `deadcode -test`）+ `pgtest.OpenTestSchemaDB` 双后端等价测试与 `TestPostgresSearch_Adversarial`（`CE-37`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `postgres_search_parity_with_sqlite_fts5_for_cjk_english_stems_and_vault_fence`（`CE-37`）：经 `pgtest.OpenTestSchemaDB(t)` 向 `SQLiteFTS5Backend` 与 `PostgresBackend` 灌入同一批文档（含中文「星海科技财报重述」、英文词干 `"running"`/`"studies"`、符号 `"Form 10-K/A"` 及 `/internal` + `/internal/hr` + `/internal/hr/public_jobs`），断言 `Query` 命中集合、`ORDER BY score DESC, doc_id ASC` 顺序、Vault Fence 重授权裁剪与 `LoadCheckpoint`/`SaveCheckpoint` 100% 等价。
2. `postgres_search_replace_space_and_reset_all_atomic`：验证 `ReplaceSpaceDocuments` 原子替换单空间且拒绝 `doc.SpacePath != spacePath`，`ResetAll` 清空文档与 `projection_checkpoint`。
3. `search_sqlite_auto_migrate_false_and_migrations_reachability`（Tier 1 必跑，满足 `deadcode -test`）：调用 `search.Migrations()`、空路径 `OpenSQLiteFTS5WithOptions(ctx, path, false)` 返回 `ErrSchemaNotInitialized` 且零创建空文件、存量旧 `search.sqlite` 平滑接管 `v1`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `postgres_search_empty_allowed_prefixes_fails_closed_and_redacts_dsn`：`AllowedSpacePrefixes` 为空返回非 nil 空 `Hits`；空/不可达含密码 DSN 报错经 `pgutil.SanitizeError` 脱敏。
2. `postgres_search_rejects_uint64_overflow_and_negative_checkpoint`：超过 `math.MaxInt64` 的 `RevID`/`UpdatedCursor`/`LastCursor` 写入拒绝；负值加载拒绝。

### 3.3 对抗性与边界测试（`TestPostgresSearch_Adversarial`）
- **多词元与通配符转义**：查询含 `%`、`_`、`\`、`'` 及跨 `title`/`body` 多词元时精确匹配，绝不退化为全表通配；
- **前缀混淆防护**：`AllowedSpacePrefixes: ["/sales"]` 绝不命中 `/sales_archive`，`DeniedVaultFencePrefixes: ["/internal/hr"]` 精确排除且允许重授权子空间 `/internal/hr/public_jobs`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/search/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test`）。
