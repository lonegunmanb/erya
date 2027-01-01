# 阶段十（Stage 10）开发总纲：全栈 PostgreSQL 存储引擎支持（`114`–`121`）

> **前提假设与面向开发 Agent 的强制阅读说明**：
> Stage 1–9（`001`–`113`）已全线完工并合入 `main`。现状中，仅 Dapr 核心 `statestore` 支持 `--store postgresql`；而 `nib-statestore`、`internal/blob`（`blobmeta.sqlite`）、`internal/collab`（`collab.sqlite`，含 Wiki/草稿/增量/评论/委托/描图纸）与 `internal/search`（SQLite FTS5）仍硬编码使用 SQLite。
>
> **目标**：让 `erya` 中**所有支持 SQLite 的存储层 100% 同步支持 PostgreSQL**。当用户通过 `erya server --store postgresql --postgres-dsn "<dsn>"`（或 `ERYA_STORE=postgresql` + `ERYA_POSTGRES_DSN`）启动时，全部应用数据层统一切换至 PostgreSQL，零本地 `.sqlite` / `.db` 应用数据文件；同时默认 `--store sqlite` 保持 100% 零回归。
>
> **铁律**：
> 1. 严格遵循 `.specify/memory/constitution.md`（`v0.1.0`）与 `.agents/skills/slice-sizing`（**全部 10 个切片实测 `SWU <= 12`**）；
> 2. 全程坚持 **`CGO_ENABLED=0` 纯 Go 构建**：选用纯 Go 驱动 **`github.com/jackc/pgx/v5`**（`stdlib` 适配 `database/sql`），严禁引入任何 CGO 依赖（如 `lib/pq` C 封装或 CGo SQLite）；
> 3. 任意单个切片完成后，全仓库必须 100% 编译通过并通过 **`go run ./scripts/check-go-quality.go`**。

---

## 1. Stage 10 六项核心架构决策与红线

1. **纯 Go `pgx/v5` + 轻量方言层（`internal/pgutil`）**：
   - 引入 `github.com/jackc/pgx/v5`（纯 Go，兼容 `CGO_ENABLED=0`），通过 `pgx/v5/stdlib` 暴露标准 `*sql.DB`；
   - `internal/pgutil` 统一提供连接池打开与超时探活（`OpenDB`）、SQL 占位符安全改写（`?` → `$1, $2, ...`，词法安全跳过单引号/`E'...'`/`$$...$$`/双引号标识符与嵌套注释）、错误分类（`IsUniqueViolation` `23505`、`IsForeignKeyViolation` `23503`、`IsRetryable` `40001`/`40P01`），以及独立测试子包 `internal/pgutil/pgtest` 的连接池级 `search_path` 隔离 Schema 夹具（`ERYA_TEST_POSTGRES_DSN`）。
2. **Dapr 单 `actorStateStore` 不变量 + `nib-statestore` 独立表隔离**：
   - `--store postgresql` 时，`statestore` 继续作为唯一 `actorStateStore: "true"`（默认 `state` / `dapr_metadata` 表）；
   - `nib-statestore.yaml`（`sofa-statestore`，`EnableEmbeddedNib == true`）同步切换为 `state.postgresql` v2（`actorStateStore: "false"`），显式配置 **`tablePrefix: "nib_"`** 与 `metadataTableName: "nib_metadata"`，避免与 `statestore` 发生表名冲突；
   - 说明：`dapr-nameresolution.db` 属 Dapr 本地单机 sidecar 进程发现缓存（非应用数据，Dapr 无 `postgresql` nameResolution 组件），仍保留在本地 sidecar 目录。
3. **附件元数据（`internal/blob`）PostgreSQL 化**：
   - `blob` 的 SQLite 使用仅限于 `blobmeta.sqlite`（`blobs` 元数据表），二进制实体文件仍保持本地内容寻址目录 `<stateDir>/blobs`（非 SQLite）；
   - `--store postgresql` 下通过 `blob.OpenStoreWithOptions` 将 `blobs` 表落入 PostgreSQL（`BIGINT` 时间戳与字节数），零创建 `blobmeta.sqlite`。
4. **协作与描图纸存储（`internal/collab`）全量方言化 + 行级锁并发安全**：
   - 保留统一 `collab.Store` 与 `collab.OverlayStore` 接口，新增 `collab.OpenPostgresStore(ctx, dsn)`；
   - PostgreSQL DDL 严格对齐字段类型（`BIGINT` 对应 `uint64`/`int64`、`ON CONFLICT` 替代 `INSERT OR REPLACE/IGNORE`、`ADD COLUMN IF NOT EXISTS` 替代 `PRAGMA table_info`、保留 `WHERE idempotency_key != ''` 部分唯一索引）；
   - 用 `SELECT ... FOR UPDATE` 显式行锁替代 SQLite 的 `BEGIN IMMEDIATE` 写锁，保障高并发 `SubmitDraftDelta`、`CheckpointOverlay`、`ApplyOverlay` 与 `CreateOverlay(idempotency_key)` 零竞态、零幻读。
5. **全文检索投影（`internal/search`）原生 PostgreSQL 后端（`BackendPostgresHybrid`）**：
   - 直接实现既有 `search.ProjectionBackend` SPI（`internal/search/spi.go` 已冻结 `BackendPostgresHybrid` 常量），并通过 `migrations.go` 与 `OpenSQLiteFTS5WithOptions` 将双后端建表统一纳入 `dbmigrate`；
   - 使用 `search_documents`（含 `stemmed_text` 与 `tsvector` `GIN` 索引）与 `projection_checkpoint` 表，结合英文词干 `to_tsvector('simple', stemmed_text)` 与多词元 `AND` 子串回退，保障中英文混合查询、`AllowedSpacePrefixes`/`DeniedVaultFencePrefixes` 安全裁剪与游标读写与 SQLite FTS5 100% 契约等价。
6. **版本化数据库迁移引擎与一次性启动子命令（`internal/dbmigrate` + `erya db migrate` / `erya db status`）**：
   - 统一维护 `erya_schema_migrations` 版本表（按 `blob` / `collab` / `search` 组件独立记录版本、名称、SHA-256 校验和与时间），PostgreSQL 侧通过 `pg_advisory_lock` 串行化多副本并发迁移；
   - 提供免运行中 `erya server` 的一次性任务子命令 `erya db migrate`（未初始化则初始化、版本低于当前二进制则增量升级、版本超前则 fail-closed 拦截）与纯只读探测 `erya db status`；
   - `erya server` 支持 `--auto-migrate`（默认 `true` 开箱即用；多副本生产环境配 `--auto-migrate=false` 仅做 `CheckReady` 版本强校验，前置由 `erya db migrate` 完成一次性迁移）。
7. **统一启动装配、DSN 脱敏与零 SQLite 文件门禁**：
   - `erya server --store postgresql --postgres-dsn <dsn>` 一次性将 Dapr `statestore`、`nib-statestore`、`blob`、`collab`、`search` 全部切换至 PostgreSQL，启动期执行连通性探活（失败 fail-closed 且日志/错误信息严格脱敏 DSN 密码），并拒绝 `--in-memory` 与 `--store postgresql` 冲突组合。

---

## 2. 五大新增 CI 反例（`CE-35`..`CE-39`）与验收映射

| 反例 ID | 名称 | 核心验收要求 | 落地与验证切片 |
| :---: | :--- | :--- | :---: |
| **`CE-35`** | 零 SQLite 应用文件、DSN 密码脱敏与冲突参数 fail-closed | `--store postgresql` 模式下 `--state-dir` 零生成 `erya-state.db`/`nib-kv-state.db`/`blobmeta.sqlite`/`collab.sqlite`/`search.sqlite`；连接失败报错与 `stderr` 日志零明文密码；`--in-memory --store postgresql` 启动期拒绝 | `114`, `115`, `120`, `121` |
| **`CE-36`** | `collab` + `overlay` + `blob` SQLite/PostgreSQL 双后端并发与契约等价 | 同一套 `collab`/`overlay`/`blob` 契约测试在 SQLite 与 PostgreSQL 100% 等价通过；并发 `SubmitDraftDelta`、`CreateOverlay(idempotency_key)` 冲突 `409` 与 `FOR UPDATE` CAS `409 STALE_OVERLAY_REVISION` 零竞态 | `115`, `117`, `118`, `119`, `121` |
| **`CE-37`** | PostgreSQL `SearchProjection` 中英文词干、Vault Fence 裁剪与游标等价 | `BackendPostgresHybrid` 对 CJK/英文词干混合检索、`AllowedSpacePrefixes`/`DeniedVaultFencePrefixes` 裁剪、`UpsertDocuments`/`ReplaceSpaceDocuments`/`LoadCheckpoint`/`SaveCheckpoint`/`ResetAll` 与 `SQLiteFTS5` 100% 行为等价 | `116`, `121` |
| **`CE-38`** | 全栈 PostgreSQL 重启持久化与 Stage 8/9 端到端闭环 | 在 `ERYA_TEST_POSTGRES_DSN` 上执行附件上传 → 描图编译/修改 → 审批 `Apply` → 全文检索 → 进程重启后二次百科编辑保存，零数据丢失且零本地 SQLite 依赖 | `120`, `121` |
| **`CE-39`** | 版本化 DB 迁移初始化、增量升级、超前拦截与 `--auto-migrate=false` 门禁 | 空库先 `erya db status` 返回未初始化且零建表；`erya db migrate` 初始化 `0 -> vN`、增量升级 `v1 -> v2`、重复执行幂等、并发 `pg_advisory_lock` 零竞态；库版本高于二进制 fail-closed；`erya server --auto-migrate=false` 拦截未初始化/落后库直至迁移完成 | `114b`, `120`, `120b`, `121` |

---

## 3. 三波次 10 切片依赖图与实测 SWU 审计表（每片实测 `SWU <= 12`）

```mermaid
flowchart LR
    subgraph WaveA["Wave A: pgx 底座、迁移引擎、Dapr nib 组件、Blob 与 Search (114-116)"]
        S114["114: pgx/v5 驱动、internal/pgutil 方言与 nib-statestore PG 化"]
        S114b["114b: 版本化数据库迁移引擎 (internal/dbmigrate)"]
        S115["115: internal/blob PostgreSQL 元数据后端 + 迁移注册"]
        S116["116: internal/search PostgreSQL 投影后端 + 迁移注册"]
        S114 --> S114b
        S114b --> S115
        S114b --> S116
    end
    subgraph WaveB["Wave B: internal/collab 全量 PostgreSQL 适配 (117-119)"]
        S117["117: collab 核心 Wiki/Proposal/Saga/Draft + 迁移注册"]
        S118["118: collab DraftDelta/Comment/Delegation PostgreSQL 与行锁"]
        S119["119: collab Overlay 与 OverlayRevision PostgreSQL 化"]
        S114b --> S117
        S117 --> S118
        S118 --> S119
    end
    subgraph WaveC["Wave C: 统一装配、迁移 CLI 与全栈双后端验收 (120-121)"]
        S120["120: erya server 全存储层 PG 装配、--auto-migrate 与零 SQLite 守卫"]
        S120b["120b: 一次性任务子命令 erya db migrate / status"]
        S121["121: Stage 10 反例 (CE-35..39) 与双后端等价 E2E 收官"]
        S115 --> S120
        S116 --> S120
        S118 --> S120
        S119 --> S120
        S120 --> S120b
        S120b --> S121
    end
```

| 波次 | 分片 | C | B | L | S | G | SWU | 等级 | 实测存量总行数依据与核心验收闭环 |
| :---: | :---: | :-: | :-: | :-: | :-: | :-: | :-: | :---: | :--- |
| **A** | **`114`** | 3 | 2 | 0 | 2 | 0 | **7** | S | `daprhost/components.go`(419<500)+纯新增 `internal/pgutil/*`+`go.mod`；`pgx/v5` 纯 Go 方言与 `nib-statestore` PG 渲染 |
| **A** | **`114b`** | 3 | 2 | 0 | 3 | 0 | **8** | S | 纯新增 `internal/dbmigrate/{types,runner}.go`；`erya_schema_migrations`、PG 咨询锁、存量接管与版本超前拦截 |
| **A** | **`115`** | 2 | 2 | 1 | 3 | 0 | **8** | S | `blob/contracts.go`(69)+`blob/store.go`(511)=580；`blobs` 表 PostgreSQL 元数据后端、`dbmigrate` 注册与零 `blobmeta.sqlite` |
| **A** | **`116`** | 3 | 2 | 1 | 3 | 0 | **9** | M | `sqlite_fts5.go`(946)+新增 `migrations.go`/`postgres_fts.go`；`ProjectionBackend` 全 7 方法、词干/CJK、Vault Fence 裁剪与双后端迁移 |
| **B** | **`117`** | 3 | 2 | 3 | 3 | 0 | **11** | M | `store.go`(1324)+`delegation_store.go`(510)+`utf16_delta.go`(901)=2735+`schema_postgres.go`；`OpenPostgresStore*`、`dbmigrate` 事务安全接管与 Wiki/Proposal/Saga/Draft |
| **B** | **`118`** | 3 | 1 | 3 | 3 | 0 | **10** | M | `utf16_delta.go`(901)+`semantic_patch.go`(775)+`comments.go`(195)+`delegation_store.go`(510)=2381；`FOR UPDATE` 锁序与防 `25P02` 适配 |
| **B** | **`119`** | 3 | 1 | 1 | 3 | 0 | **8** | S | `overlay_store_sqlite.go`(628)+`overlay_revisions_sqlite.go`(532)=1160；描图纸 CAS 行锁、部分唯一索引与双后端契约测试 |
| **C** | **`120`** | 3 | 3 | 1 | 3 | 0 | **10** | M | `cli/server_cmd.go`(1402)；`--store postgresql` 全层装配、`--auto-migrate`、探活脱敏与零 SQLite 守卫 |
| **C** | **`120b`** | 2 | 2 | 0 | 3 | 0 | **7** | S | `cli/root.go`(342)+新增 `db_migrate_cmd.go`；免 Server 一次性 `erya db migrate` / `erya db status` 子命令 |
| **C** | **`121`** | 3 | 2 | 0 | 3 | 2 | **10** | M | 纯新增 `stage10_postgres_counterexamples_test.go` + `stage10_postgres_integration_test.go`；`CE-35`..`CE-39` 全栈收官 |

---

## 4. 全阶段分片文档索引

- **Wave A**：
  - [切片 114：纯 Go `pgx/v5` 驱动、`internal/pgutil` 方言底座与 `nib-statestore` PostgreSQL 化](./114-pg-driver-dialect-and-dapr-nib-statestore.md)
  - [切片 114b：版本化数据库迁移引擎（`internal/dbmigrate`，SQLite + PostgreSQL 双后端）](./114b-db-migration-engine-and-versioned-schema.md)
  - [切片 115：`internal/blob` PostgreSQL 附件元数据后端](./115-blob-postgres-metadata-store.md)
  - [切片 116：`internal/search` PostgreSQL 全文检索投影后端（`BackendPostgresHybrid`）](./116-search-postgres-projection-backend.md)
- **Wave B**：
  - [切片 117：`internal/collab` PostgreSQL 底座与 Wiki/Proposal/Saga/Draft 适配](./117-collab-postgres-core-wiki-proposals-and-drafts.md)
  - [切片 118：`internal/collab` DraftDelta、Comment 与 Delegation PostgreSQL 行锁适配](./118-collab-postgres-deltas-comments-and-delegations.md)
  - [切片 119：`internal/collab` Overlay 与 OverlayRevision PostgreSQL 适配及双后端契约套件](./119-collab-postgres-overlays-and-revisions.md)
- **Wave C**：
  - [切片 120：`erya server` 全存储层 PostgreSQL 统一装配、探活脱敏与零 SQLite 守卫](./120-server-unified-postgres-wiring-and-zero-sqlite-guard.md)
  - [切片 120b：一次性数据库迁移子命令（`erya db migrate` / `erya db status`）与 `--auto-migrate`](./120b-cli-db-migrate-subcommand-and-auto-migrate-flag.md)
  - [切片 121：Stage 10 五大反例（`CE-35`..`CE-39`）与全栈 PostgreSQL 等价收官](./121-stage10-postgres-counterexamples-and-parity-e2e.md)
