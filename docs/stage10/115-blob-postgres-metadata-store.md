# 切片 115：`internal/blob` PostgreSQL 附件元数据后端

> **所属阶段**：Stage 10 · Wave A（附件元数据 PostgreSQL 化）  
> **前置依赖**：切片 `114`、`114b`  
> **工作量预算**：`C=2, B=2, L=1 (blob/contracts.go 69 + blob/store.go 511 = 580 LOC), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

消除 `internal/blob` 对本地 `blobmeta.sqlite` 的唯一硬编码依赖，使 `--store postgresql` 下附件元数据完全持久化至 PostgreSQL（二进制文件体仍保留在本地内容寻址目录 `<stateDir>/blobs`），并将 SQLite 与 PostgreSQL 建表统一纳入 `114b` 的 `internal/dbmigrate` 版本化管理，同时保持存量 `OpenStore(stateDir)` 签名与行为 100% 向后兼容：

1. **版本化迁移注册与防 32 位溢出 DDL（`internal/blob/migrations.go`）**：
   - 新增并导出 `Migrations() []dbmigrate.Migration`（归属 `dbmigrate.ComponentBlob`），定义 `v1` 幂等建表迁移：
     - **`UpSQLite`**：沿用 `CREATE TABLE IF NOT EXISTS blobs (...)`（保持与存量 Stage 1–9 `blobmeta.sqlite` 100% 兼容并自动平滑接管）；
     - **`UpPostgres`**：`CREATE TABLE IF NOT EXISTS blobs (...)` 显式使用 **`size_bytes BIGINT NOT NULL`** 与 **`created_at_ns BIGINT NOT NULL`**（**严禁**沿用 `INTEGER`，否则 PostgreSQL 32 位 `int4` 会在写入 `UnixNano()` ~`1.7e18` 时直接报 SQLSTATE `22003` 溢出），主键 `blob_id TEXT PRIMARY KEY`（与 SQLite 一致，按需仅建与查询匹配的索引或零冗余索引）。

2. **双后端可配置入口与全生命周期对齐（`internal/blob/contracts.go` + `internal/blob/store.go`）**：
   - 在 `internal/blob/contracts.go`（69 LOC）新增 `StoreOptions`：`StateDir string`、`Backend string`（`""` / `"sqlite"` / `"postgresql"`，空默认 `"sqlite"`）、`PostgresDSN string`、`AutoMigrate *bool`（`nil` 默认 `true`）；
   - 在 `internal/blob/store.go`（511 LOC）新增 `OpenStoreWithOptions(ctx context.Context, opts StoreOptions) (BlobStore, error)`（`ctx == nil` 回退 `context.Background()`），保留 `OpenStore(stateDir string)` 作为 `OpenStoreWithOptions(context.Background(), StoreOptions{StateDir: stateDir, Backend: "sqlite"})` 的零破坏包装；
   - **前置参数校验（零文件/锁泄漏）**：在 `os.MkdirAll(stateDir)` 与 `acquireStoreLock(stateDir)` **之前**先校验 `StateDir != ""`、合法 `Backend`、`Backend == "postgresql"` 时 `PostgresDSN != ""`，失败立即 fail-closed 返回，绝不创建目录或残留锁；
   - **SQLite 路径**：
     - 当 `AutoMigrate != nil && !*AutoMigrate` 时，**在 `ensurePrivateFile(dbPath)` 与 `sql.Open("sqlite", dbPath)` 之前先执行 `os.Stat(dbPath)`**，文件不存在直接返回 `dbmigrate.ErrSchemaNotInitialized`（绝不创建空 `blobmeta.sqlite`，对齐 `114b`/`120b`）；
     - 保留 `ensurePrivateFile`、`SetMaxOpenConns(1)`、`PRAGMA busy_timeout = 5000`、`tightenSQLiteSidecars`，并以 `dbmigrate.Migrate` / `dbmigrate.CheckReady` 替换原内联 `CREATE TABLE`；
   - **PostgreSQL 路径**：
     - 保留 `acquireStoreLock(stateDir)` 与 `os.OpenRoot(filepath.Join(stateDir, "blobs"))` 保护本地内容寻址目录，**严格跳过** `ensurePrivateFile`、`sql.Open("sqlite", ...)`、`db.SetMaxOpenConns(1)`、`PRAGMA busy_timeout = 5000` 与 `tightenSQLiteSidecars`（零创建 `blobmeta.sqlite` 及其 sidecar 文件）；
     - 经 `114` 的 `pgutil.OpenDB(ctx, opts.PostgresDSN, pgutil.PoolOptions{})` 打开连接池，执行 `dbmigrate.Migrate`（`AutoMigrate == nil || *AutoMigrate`）或 `dbmigrate.CheckReady`（`!*AutoMigrate`）；若任一步失败，立即关闭 `db`/`root` 并释放 `lockRelease()`，且所有返回错误经 `pgutil.SanitizeError(err, opts.PostgresDSN)` 脱敏（`CE-35`）；
   - **最小化 DML 方言适配**：仅在 `store.go` 的两处元数据 SQL（`insertMetadata` `store.go:315-326` 与 `lookupMetadata` `store.go:404-420`）使用 `pgutil.Rebind(s.dialect, ...)`，完整服务既有的 `BlobStore`（`Put`、`Stat`、`Open`、`Close`）与 `UploadStager`（`CreateUploadStage`、`CommitUploadStage`）契约（`stage.go` 零直接 SQL，无需修改）。

**严禁触碰**：`internal/blob/sniff.go`、`internal/blob/stage.go`、`internal/domain/*`、`internal/collab/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/blob/contracts.go` | 新增 `StoreOptions` 结构体与后端常量定义（存量 69 LOC）。 |
| `internal/blob/migrations.go` | 新增文件：导出 `Migrations() []dbmigrate.Migration`（`ComponentBlob` `v1`，含 PostgreSQL `BIGINT` DDL）。 |
| `internal/blob/store.go` | 实现 `OpenStoreWithOptions` 双后端生命周期 + `dbmigrate` 集成，并对 `insertMetadata`/`lookupMetadata` 接入 `pgutil.Rebind`（存量 511 LOC）。 |
| `internal/blob/store_postgres_test.go` | 新增文件：Tier 1 选项校验/`AutoMigrate=false`/存量 `blobmeta.sqlite` 接管/`Migrations()` 可达测试 + `pgtest.OpenTestSchemaDB` PostgreSQL 契约测试与 `TestBlobPostgresStore_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `blob_postgres_store_put_stage_stat_open_and_zero_sqlite_file`（`CE-35`、`CE-36`）：在 `pgtest.OpenTestSchemaDB(t)` 上执行 `Put`、`CreateUploadStage` → `CommitUploadStage`（含 `.md`/`.txt` 与防伪造 `.pdf`）、`Stat`、`Open`，断言 `CreatedAt`（`BIGINT` 纳秒时间戳）与全部字段往返无损，且 `filepath.Join(stateDir, "blobmeta.sqlite")` 不存在。
2. `blob_postgres_dedup_bytes_scope_metadata_and_canceled_insert`：两次上传相同内容至不同 `SpacePath`/`Visibility`/`Filename`/`Title`，断言返回两个不同 `BlobID`、共享同一 `<stateDir>/blobs/<sha256>` 物理文件且元数据独立；取消重复 `Put` 插入上下文失败回滚后，既有共享物理文件仍可读无损。
3. `blob_sqlite_auto_migrate_false_and_legacy_adoption`（Tier 1 必跑，满足 `deadcode -test`）：调用 `blob.Migrations()`；空目录以 `AutoMigrate=false` 打开返回 `dbmigrate.ErrSchemaNotInitialized` 且**不创建空 `blobmeta.sqlite`**；对存量无 `erya_schema_migrations` 的旧 `blobmeta.sqlite` 自动平滑接管 `v1` 零数据丢失。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `blob_open_store_with_options_fails_closed_before_mkdir_and_redacts_dsn`：非法 `Backend`、`StateDir == ""` 或 `Backend="postgresql"` 缺 `PostgresDSN` 在建目录/加锁前直接报错；不可达含密码 DSN 报错经 `SanitizeError` 脱敏且释放 `lockRelease()` 与 `root`。

### 3.3 对抗性与边界测试（`TestBlobPostgresStore_Adversarial`）
- **并发 `Put` 同 SHA-256 零竞态**：多 goroutine 并发上传相同内容与不同空间元数据，断言所有 `BlobID` 均可 `Stat`/`Open` 且无 `23505` 或物理文件损坏；
- **关闭后行为契约对齐（匹配 `qc_regression_test.go:258-269`）**：`Close()` 后 `Put`/`CreateUploadStage`/`CommitUploadStage` 返回非 nil 错误（`errStoreClosed`），`Stat`/`Open` 返回 `ErrBlobNotFound`，重复 `Close()` 幂等返回 `nil`。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/blob/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test`）。
