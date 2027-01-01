# 切片 120：`erya server` 全存储层 PostgreSQL 统一装配、`--auto-migrate` 与零 SQLite 守卫

> **所属阶段**：Stage 10 · Wave C（服务端全存储层 PostgreSQL 统一装配与迁移门禁）  
> **前置依赖**：切片 `114`、`114b`、`115`、`116`、`117`、`118`、`119`  
> **工作量预算**：`C=3, B=3, L=1 (cli/server_cmd.go 1402 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

打通 `erya server --store postgresql --postgres-dsn <dsn>`（及 `ERYA_STORE=postgresql` + `ERYA_POSTGRES_DSN`）的一键全栈 PostgreSQL 装配与 `--auto-migrate` 开关：当选择 `postgresql` 后端时，将 `blob`、`collab`、`search` 与 Dapr `statestore`/`nib-statestore` **原子同步切换至 PostgreSQL**，确保 `--state-dir` 零应用 SQLite 文件（`CE-35`），同时支持 `--auto-migrate=false` 配合 `120b` `erya db migrate` 一次性任务（`CE-39`），并保持 `--store sqlite` 默认行为 100% 零回归：

1. **全存储层双后端条件装配与接口拓宽（`internal/cli/server_cmd.go`，存量 1402 LOC）**：
   - **拓宽字段与签名**：
     - 将 `serverInstance.backend`（`server_cmd.go:614`）由具体类型 `*search.SQLiteFTS5Backend` 拓宽为接口 **`search.ProjectionBackend`**；
     - 将 `openBlobStore()`（`server_cmd.go:762`，调用点 `669`）升级为 **`openBlobStore(ctx context.Context) error`**；
   - **全 3 处存储层统一经 `*WithOptions` 透传 `AutoMigrate`**：
     - **`openBlobStore(ctx)`**：无论 SQLite 或 PostgreSQL 均调用 `115` 的 `blob.OpenStoreWithOptions(ctx, blob.StoreOptions{StateDir: stateDir, Backend: inst.opts.Store, PostgresDSN: inst.opts.PostgresDSN, AutoMigrate: &autoMigrate})`，PG 模式零创建 `blobmeta.sqlite`；
     - **`openCollabStore(ctx)`**：PostgreSQL 调用 `117` 的 `collab.OpenPostgresStoreWithOptions(ctx, inst.opts.PostgresDSN, collab.PostgresStoreOptions{AutoMigrate: &autoMigrate})`（零 `os.MkdirAll`、零创建 `collab.sqlite`）；SQLite 调用 `collab.OpenSQLiteStoreWithOptions(ctx, dbPath, collab.SQLiteStoreOptions{AutoMigrate: &autoMigrate})`（当 `!autoMigrate && dbPath != ":memory:"` 且文件不存在时跳过 `os.MkdirAll` 防建空目录）；
     - **`openSearchBackend(ctx, invoker)`**：PostgreSQL 绕过 `resolveSearchDBPath()` 与 `os.MkdirAll`，直接调用 `116` 的 `search.OpenPostgresProjectionWithOptions(ctx, inst.opts.PostgresDSN, inst.opts.AutoMigrate)`（零创建 `search.sqlite`）；SQLite 调用 `search.OpenSQLiteFTS5WithOptions(ctx, dbPath, inst.opts.AutoMigrate)`（`!autoMigrate && dbPath != ":memory:"` 且文件不存在时跳过 `os.MkdirAll`）；
     - **Dapr `statestore` + `nib-statestore`**：继续透传 `Store: StorePostgreSQL` + `PostgresConnectionStr: inst.opts.PostgresDSN` 至 `actorhost.HostOptions`（自动触发 `114` 的 `nib-statestore` `state.postgresql` v2 `tablePrefix: "nib_"` 渲染，零创建 `erya-state.db` 与 `nib-kv-state.db`）。

2. **冲突参数拦截、`--auto-migrate` 提示、密码脱敏与资源排空（`internal/cli/server_cmd.go`）**：
   - 新增 `--auto-migrate` 布尔旗标（回退 `ERYA_AUTO_MIGRATE`，默认 `true`）；
   - **冲突参数 fail-closed（`validateServerOptions`）**：
     - `--in-memory=true` + `--store postgresql` → 返回 usage 错误；
     - `--in-memory=true` + `--auto-migrate=false` → 返回 usage 错误（`:memory:` 恒为空库）；
     - `--store postgresql` + 显式 `--search-db` / `ERYA_SEARCH_DB` → 返回 usage 错误（避免误以为仍写入本地 SQLite 检索库）；
   - **错误提示与全链路密码脱敏**：
     - `wrapError`（`server_cmd.go:1357`）识别 `dbmigrate.ErrSchemaNotInitialized` / `dbmigrate.ErrSchemaUpgradeRequired` 并附加明确提示 `"run 'erya db migrate' first"`；
     - `wrapError` 与 `inst.sanitize`（`server_cmd.go:1366`）叠加 `pgutil.SanitizeError(err, inst.opts.PostgresDSN)`，确保即使错误中仅回显密码子串（未含完整 DSN），`stderr` 日志（含 `serverDaprLogWriter`）与 CLI 报错也绝不泄漏明文或 URL 编码密码（`CE-35`）；
   - **优雅清理（`serverInstance.cleanupResources()`，`server_cmd.go:1277`）**：确保初始化半失败与正常退出均经 `cleanupResources()` 完整调用 `closeBackend()`、`closeBlobStore()`、`closeCollabStore()`，零连接池泄漏。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/blob/*`、`internal/search/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/server_cmd.go` | 拓宽 `backend` 为 `search.ProjectionBackend`、全层接入 PostgreSQL 与 `--auto-migrate`、`validateServerOptions` 冲突拦截与 `pgutil.SanitizeError` 脱敏（存量 1402 LOC）。 |
| `internal/cli/server_postgres_test.go` | 新增文件：冲突参数、`--auto-migrate=false`（SQLite + PG `CE-39`）、不可达 DSN 脱敏、半失败 `cleanupResources()`、`pgtest` 零 SQLite 应用文件断言与 `TestServerPostgresWiring_Adversarial`（`CE-35`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `server_postgres_opens_all_stores_with_zero_sqlite_app_files`（`CE-35`）：经 `pgtest.OpenTestSchemaDB(t)` 初始化 `blob`/`collab`/`search` 与 Dapr 组件清单，扫描 `stateDir` 断言不存在 `erya-state.db`、`nib-kv-state.db`、`blobmeta.sqlite`、`collab.sqlite`、`search.sqlite`。
2. `server_auto_migrate_false_succeeds_after_db_migrate_on_sqlite_and_postgres`（`CE-39`）：先完成迁移再以 `--auto-migrate=false` 打开 3 大存储全部成功。
3. `server_default_sqlite_mode_remains_unchanged`：默认 `--store sqlite` 与 `--in-memory` 存量测试 100% 零回归。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `server_rejects_conflicting_flags_and_missing_dsn`：`--in-memory --store postgresql`、`--in-memory --auto-migrate=false`、`--store postgresql --search-db /tmp/s.db` 及 `--store postgresql` 缺 DSN 一律返回 usage 错误。
2. `server_auto_migrate_false_fails_closed_with_hint_on_uninitialized_db`（`CE-39`）：空目录（SQLite）或空 Schema（PG）以 `--auto-migrate=false` 启动返回错误且包含 `"run 'erya db migrate' first"`，SQLite 模式下零创建空 `.sqlite` 文件。
3. `server_redacts_postgres_password_in_errors_and_logs`：不可达含密码 DSN（含仅回显密码子串的错误）经 `wrapError`/`inst.sanitize` 后 `stderr` 与错误输出绝不含明文密码。

### 3.3 对抗性与边界测试（`TestServerPostgresWiring_Adversarial`）
- **半初始化失败 `cleanupResources()` 清理**：若 `blob`/`collab` 打开成功而 `search` 失败，验证已打开连接池均被关闭无泄漏；
- **环境变量 `ERYA_STORE` / `ERYA_POSTGRES_DSN` / `ERYA_AUTO_MIGRATE` 优先级**：显式 CLI 旗标覆盖环境变量，均纳入脱敏清单。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/cli -run 'TestServerPostgres|TestServer'` 全绿。
2. `go run ./scripts/check-go-quality.go` 全绿。
