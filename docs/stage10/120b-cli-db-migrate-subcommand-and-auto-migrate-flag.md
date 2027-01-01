# 切片 120b：一次性数据库迁移子命令（`erya db migrate` / `erya db status`）与 `--auto-migrate`

> **所属阶段**：Stage 10 · Wave C（运维一次性初始化/升级入口）  
> **前置依赖**：切片 `114b`、`120`  
> **工作量预算**：`C=2, B=2, L=0 (cli/root.go 342 LOC < 500 + 纯新增 db_migrate_cmd.go), S=3, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

提供专用于启动前一次性任务（Kubernetes `initContainer`/`Job`、systemd `ExecStartPre` 或人工运维）的数据库初始化与版本升级子命令 **`erya db migrate`** 与 **`erya db status`**，无需启动 `erya server` 即可独立完成数据库初始化探测与平滑升级（`CE-39`）：

1. **独立免服务 CLI 命令组与错误码契约（`internal/cli/root.go` + `internal/cli/db_migrate_cmd.go`）**：
   - 在 `internal/cli/root.go`（存量 342 LOC）注册顶级命令组 `erya db`（`newDBCmd(rt)`）；
   - **覆写 `PersistentPreRunE` 彻底免服务启动**：因 `root.go:100-115` 会对所有子命令执行 `ResolveConfig`（校验 `ERYA_SERVER`/`ERYA_PRINCIPAL_KIND` 并读取 `server.token`），`newDBCmd(rt)` **必须覆写 `PersistentPreRunE: func(*cobra.Command, []string) error { return nil }`**，并在命令内直接读取全局 `--json`（回退 `ERYA_JSON`，不重复声明遮蔽 `root` 的持久化 `--json`）与 `--state-dir`（回退 `ERYA_STATE_DIR`，**默认对齐 `serverDefaultStateDir = "./.erya-data"`**，与 `server_cmd.go:38` 100% 一致）；
   - **严格包装 `*CLIError`（防止 `root.go:261-290` `sanitizeReturnedError` 误转 `ExitUsage`）**：所有数据库错误先经 `pgutil.SanitizeError(err, dsn)` 脱敏，再按语义包装为 `usageError(...)`（非法参数/缺 DSN/非法 `--components`）或 `generalError(...)`（带显式 `SCHEMA_VERSION_AHEAD` / `MIGRATION_CHECKSUM_MISMATCH` 标识的迁移错误）。

2. **`erya db migrate` 与 `erya db status` 双后端精确映射（`internal/cli/db_migrate_cmd.go`）**：
   - 共享标志：`--store sqlite|postgresql`（回退 `ERYA_STORE`，默认 `sqlite`）、`--state-dir <dir>`（默认 `./.erya-data`）、`--search-db <path>`（回退 `ERYA_SEARCH_DB`，仅 SQLite 有效，与 `--store postgresql` 互斥）、`--postgres-dsn <dsn>`（回退 `ERYA_POSTGRES_DSN`）、`--components blob,collab,search`（默认全量 3 组件）、`--json`；`migrate` 额外支持 `--dry-run`；
   - **精确存储文件与连接映射**：
     - **SQLite 模式**：3 组件对应 3 个独立文件（与 `server_cmd.go` / `blob/store.go` 100% 对齐）：
       - `blob`：`<stateDir>/blobmeta.sqlite`（`migrate` 创建时设置 `0600` 权限）；
       - `collab`：`<stateDir>/collab.sqlite`；
       - `search`：若设 `--search-db` 则用之，否则 `<stateDir>/search.sqlite`；
       - **`status` 与 `migrate --dry-run` 零副作用守卫**：打开前必须先 `os.Stat(dbPath)`，若文件不存在直接返回 `Initialized: false, CurrentVersion: 0, PendingVersions: [1..Target]`，**绝不创建任何目录或空 `.sqlite` 文件**；
       - **`migrate`（非 `--dry-run`）**：先 `os.MkdirAll(filepath.Dir(dbPath), 0o750)`，打开后设 `db.SetMaxOpenConns(1)` 与 `PRAGMA busy_timeout = 5000`，再调用 `dbmigrate.Migrate`；
     - **PostgreSQL 模式**：仅经 `pgutil.OpenDB(ctx, dsn, pgutil.PoolOptions{})` 打开**单一共享连接池**，依次对所选组件调用 `dbmigrate.Status` / `dbmigrate.Migrate`（共享 `erya_schema_migrations` 表，按 `(component, version)` 隔离）；
   - **`erya db migrate` 完整状态机**：
     - 未初始化 → 执行 `v1..vTarget` 初始化；
     - 版本落后 → 按序执行增量 Schema 升级；
     - 版本一致 → 幂等退出码 `0`；
     - 版本超前（`ErrSchemaVersionAhead`）或校验和漂移（`ErrMigrationChecksumMismatch`）→ fail-closed 输出脱敏 `generalError` 并返回非零退出码。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/blob/*`、`internal/search/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/root.go` | 注册 `newDBCmd(rt)` 顶级命令组（存量 342 LOC）。 |
| `internal/cli/db_migrate_cmd.go` | 新增文件：覆写 `PersistentPreRunE` 的 `erya db migrate`/`status` 子命令、SQLite 3 库 / PG 单池映射、`*CLIError` 包装与 DSN 脱敏输出。 |
| `internal/cli/db_migrate_cmd_test.go` | 新增文件：SQLite 与 `pgtest` 初始化/升级/幂等/`--dry-run`/`status` 零文件创建、免 Server 启动、版本超前非零退出码与 `TestDBMigrateCLI_Adversarial`（`CE-39`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `cli_db_status_and_migrate_initializes_fresh_sqlite_and_is_idempotent`（`CE-39`）：空 `--state-dir` 先跑 `erya db status --json` 与 `erya db migrate --dry-run --json`，断言 3 组件 `initialized=false, current_version=0` 且目录零残留文件 → 跑 `erya db migrate --json` 断言创建 `blobmeta.sqlite`(`0600`)/`collab.sqlite`/`search.sqlite` 并全部初始化至 `target_version` → 再跑 `erya db migrate --json` 断言幂等 `upgraded=false` 退出码 `0`。
2. `cli_db_migrate_postgres_shared_pool_and_component_filter`：经 `pgtest.OpenTestSchemaDB(t)` 测试 `--store postgresql --components blob` 仅初始化 `blob`（`collab` 仍为 `initialized=false`），随后全量 `migrate` 初始化其余组件。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cli_db_migrate_fails_closed_with_proper_exit_codes`：`--store postgresql` 缺 DSN 或与 `--search-db` 冲突返回 `ExitUsage`；库版本超前返回 `ExitGeneral`（非 `ExitUsage`）与明确 `SCHEMA_VERSION_AHEAD` 提示。
2. `cli_db_migrate_redacts_password_on_unreachable_postgres`：不可达含密码 DSN 报错输出绝不包含明文密码。

### 3.3 对抗性与边界测试（`TestDBMigrateCLI_Adversarial`）
- **免运行中 `erya server` 独立执行**：设置非法 `ERYA_SERVER=://bad-url`、非法 `ERYA_PRINCIPAL_KIND=invalid` 且无 `server.token` 时，`erya db migrate` / `erya db status` 仍 100% 正常工作（证明 `PersistentPreRunE` 覆写生效）；
- **非法 `--components` 名称拦截**：传入未知组件名立即返回 `ExitUsage` 不触碰任何数据库。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/cli -run 'TestDBMigrate'` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
