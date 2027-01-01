# 切片 114b：版本化数据库迁移引擎（`internal/dbmigrate`，SQLite + PostgreSQL 双后端）

> **所属阶段**：Stage 10 · Wave A（数据库 Schema 版本化与迁移引擎底座）  
> **前置依赖**：切片 `114`  
> **工作量预算**：`C=3, B=2, L=0 (纯新增 internal/dbmigrate/*), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立 `erya` 全存储层共用的纯 Go 版本化数据库迁移引擎 `internal/dbmigrate`，同时支持 **SQLite** 与 **PostgreSQL**，解决多副本 PostgreSQL 启动建表竞争、存量数据库版本探测、平滑增量升级与旧二进制误连新库（防数据损坏）四大问题：

1. **版本元表、冻结 DTO 与校验和契约（`internal/dbmigrate/types.go`）**：
   - 定义 `Component` 枚举：`ComponentBlob`（`"blob"`）、`ComponentCollab`（`"collab"`）、`ComponentSearch`（`"search"`）；
   - 定义 `Migration`：`Version int`（严格从 `1` 连续递增 `1..N`）、`Name string`、`UpSQLite []string`、`UpPostgres []string`、`UpFunc func(ctx context.Context, tx *sql.Tx, dialect pgutil.Dialect) error`（可选）；
   - **方言隔离长度前缀校验和**：`Checksum(dialect pgutil.Dialect) string` 对 `Version`、`Name`、**仅当前活动方言**的 SQL 列表及 `UpFunc != nil` 标记做长度前缀 SHA-256（避免修改 PostgreSQL 专有 DDL 误触发已应用 SQLite 库的 `ErrMigrationChecksumMismatch`，并杜绝拼接边界碰撞）；
   - 冻结 DTO：
     - `MigrationStatus`：`Component`、`Initialized bool`（定义为 `len(appliedRowsForComponent) > 0`）、`CurrentVersion int`、`TargetVersion int`、`PendingVersions []int`（`CurrentVersion >= TargetVersion` 时为空）、`AheadOfBinary bool`（`CurrentVersion > TargetVersion`）；
     - `MigrateOptions`：`DryRun bool`；
     - `MigrateReport`：`Component`、`PreviousVersion int`、`CurrentVersion int`、`TargetVersion int`、`AppliedVersions []int`、`PendingVersions []int`、`Upgraded bool`、`DryRun bool`；
   - 冻结错误哨兵：`ErrInvalidMigration`、`ErrSchemaNotInitialized`、`ErrSchemaUpgradeRequired`、`ErrSchemaVersionAhead`、`ErrMigrationChecksumMismatch`；
   - 冻结共享版本追踪表 **`erya_schema_migrations`**（SQLite 与 PostgreSQL DDL 100% 一致）：
     - `component TEXT NOT NULL`、`version INTEGER NOT NULL`、`name TEXT NOT NULL`、`checksum TEXT NOT NULL`、`applied_at TEXT NOT NULL`（RFC3339Nano UTC）、`PRIMARY KEY (component, version)`。

2. **无状态包级迁移 API、专用连接咨询锁与只读探测（`internal/dbmigrate/runner.go`）**：
   - 统一入口前校验 `validateMigrations(component, dialect, migrations)`：空 `component`、空 `migrations`、非连续 `1..N` 版本号、空 `Name`、未知 `dialect` 或活动方言同时缺 SQL 与 `UpFunc` 一律 fail-closed 返回 `ErrInvalidMigration`；
   - **`Status(ctx, db, dialect, component, migrations) (MigrationStatus, error)`（严格只读）**：
     - 绝不执行 `CREATE TABLE` 或写操作；通过方言只读目录探针检测元表是否存在：
       - SQLite：`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'erya_schema_migrations' LIMIT 1`；
       - PostgreSQL：`SELECT to_regclass('erya_schema_migrations') IS NOT NULL`（严格遵守 `search_path`，兼容 `114` 的 `pgtest.OpenTestSchemaDB` 隔离 Schema 且不触发 `42P01` 事务中止）；
     - 若元表不存在或该 `component` 无已应用记录，严格返回 `Initialized: false, CurrentVersion: 0`（确保 PostgreSQL 多组件共享元表时，已迁移 `blob` 绝不误判 `collab` 已初始化）；
     - 注：面向文件路径的调用方（切片 `120b` `erya db status`）在 SQLite 模式下必须先 `os.Stat` 判定文件不存在即直接报告未初始化，避免 `sql.Open` 创建空 `.sqlite` 文件；
   - **`Migrate(ctx, db, dialect, component, migrations, opts MigrateOptions) (MigrateReport, error)`**：
     - **`opts.DryRun == true`**：仅调用只读 `Status` 与校验和检查，绝不获取咨询锁、绝不建表或写库，返回 `DryRun: true` 与 `PendingVersions`；
     - **PostgreSQL 专用连接 64 位会话咨询锁（防连接池串锁/泄漏）**：当 `dialect == pgutil.DialectPostgres` 且 `!opts.DryRun` 时，先从连接池独占获取单条物理连接 `conn, err := db.Conn(ctx); defer conn.Close()`，在 Go 中用 `sha256("erya_dbmigrate:" + string(component))[:8]` 派生确定性 64 位 `int64` 锁键，在 **`conn`** 上执行 `SELECT pg_advisory_lock($1)`，并在 `defer` 中使用 `context.WithoutCancel(ctx)`（带 5s 超时）在**同一条 `conn`** 上执行 `SELECT pg_advisory_unlock($1)`；后续建元表、读已应用记录及每版 `conn.BeginTx(ctx, nil)` 全部在**该同一条 `conn`** 上执行；
     - **存量 Stage 1–9 SQLite 库零感知平滑接管**：`dbmigrate` 保持表名无关——各组件 `v1` 均使用幂等 DDL（`CREATE TABLE IF NOT EXISTS` / `CREATE INDEX IF NOT EXISTS` / 可选幂等 `UpFunc`），因此全新空库与存量无版本 Stage 1–9 SQLite 库走完全相同的 `0 -> v1..vTarget` 路径，零数据丢失；
     - **严格版本与校验和门禁**：已应用版本逐条比对 `Checksum(dialect)`（不匹配返回 `ErrMigrationChecksumMismatch`）；`CurrentVersion > TargetVersion` 返回 `ErrSchemaVersionAhead`；`CurrentVersion == TargetVersion` 幂等返回 `Upgraded: false`；`CurrentVersion < TargetVersion` 逐版在独立事务内执行并登记 `erya_schema_migrations`，任一版本失败立即回滚并中断；
   - **`CheckReady(ctx, db, dialect, component, migrations) error`**：
     - 供 `erya server --auto-migrate=false` 启动强校验：验证 `Initialized`（否则 `ErrSchemaNotInitialized`）、已应用校验和（否则 `ErrMigrationChecksumMismatch`）、`CurrentVersion > TargetVersion`（`ErrSchemaVersionAhead`）与 `CurrentVersion < TargetVersion`（`ErrSchemaUpgradeRequired`），仅全部满足时返回 `nil`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/blob/*`、`internal/search/*`、`internal/cli/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/dbmigrate/types.go` | 新增文件：`Component`、`Migration`、`MigrationStatus`/`MigrateOptions`/`MigrateReport`、方言隔离长度前缀 `Checksum(dialect)` 与 5 个错误哨兵。 |
| `internal/dbmigrate/runner.go` | 新增文件：包级 `Status`（只读目录探针）、`Migrate`（PG 专用 `*sql.Conn` 64 位 `pg_advisory_lock` + 事务逐版升级 + `DryRun`）与 `CheckReady`。 |
| `internal/dbmigrate/runner_test.go` | 新增文件：SQLite 全链路与 `pgtest.OpenTestSchemaDB` PostgreSQL 测试（初始化/升级/回滚/多组件隔离/校验和/验证/并发锁）与 `TestDBMigrate_Adversarial`（覆盖全导出符号满足 `deadcode -test`，`CE-39`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `migrate_initializes_empty_db_then_upgrades_incrementally_and_is_idempotent`（`CE-39`）：空库先跑 `Status`（`Initialized=false, CurrentVersion=0`）→ 跑 `[v1]` 初始化至 `v1` → 追加 `[v1, v2]` 仅执行 `v2` 升级至 `v2` → 再次执行幂等返回 `Upgraded=false`。
2. `migrate_dry_run_reports_pending_versions_without_mutating_db`：`DryRun=true` 准确返回 `PendingVersions=[1, 2]` 且不创建 `erya_schema_migrations` 或业务表。
3. `migrate_multi_component_isolation_and_legacy_v1_adoption`：同库仅迁移 `ComponentBlob` 后，断言 `Status(..., ComponentCollab, ...)` 仍为 `Initialized=false, CurrentVersion=0`；预先存在无版本业务表与数据时，幂等 `v1` 接管零数据丢失。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `migrate_and_check_ready_fail_closed_on_ahead_version_and_checksum_drift`（`CE-39`）：库版本超前返回 `ErrSchemaVersionAhead`；篡改已应用 `v1` SQL 定义后 `Migrate` 与 `CheckReady` 均返回 `ErrMigrationChecksumMismatch`。
2. `migrate_rolls_back_failed_version_and_check_ready_rejects_uninitialized_or_outdated`：`v2` 中途报错回滚保持 `v1`；`CheckReady` 对空库返 `ErrSchemaNotInitialized`、落后库返 `ErrSchemaUpgradeRequired`。
3. `validate_migrations_rejects_malformed_definitions`：空组件、空列表、非连续版本（如 `[1, 3]`）、未知方言或缺失活动方言 DDL 一律返 `ErrInvalidMigration`。

### 3.3 对抗性与边界测试（`TestDBMigrate_Adversarial`）
- **方言校验和隔离**：仅修改 `UpPostgres` 不改变 `Checksum(DialectSQLite)`，反之亦然；
- **多 goroutine 并发 `Migrate`（PostgreSQL `pgtest.OpenTestSchemaDB` 专用连接 64 位 `pg_advisory_lock`）**：8 个 goroutine 同时对同一空 Schema 发起 `Migrate`，断言全部成功、每个版本仅执行一次且无连接池锁泄漏。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/dbmigrate/...` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test`）。
