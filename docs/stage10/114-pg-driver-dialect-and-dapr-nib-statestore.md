# 切片 114：纯 Go `pgx/v5` 驱动、`internal/pgutil` 方言底座与 `nib-statestore` PostgreSQL 化

> **所属阶段**：Stage 10 · Wave A（PostgreSQL 基础设施与 Dapr 组件补齐）  
> **前置依赖**：Stage 9 完工（`main` 基线）  
> **工作量预算**：`C=3, B=2, L=0 (daprhost/components.go 419 LOC < 500 + 纯新增 internal/pgutil/* + go.mod), S=2, G=0 => SWU=7`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立全仓共用的纯 Go PostgreSQL 基础包 `internal/pgutil`（及其独立测试隔离辅助子包 `internal/pgutil/pgtest`），并补齐 `internal/daprhost/components.go` 中最后一块仍硬编码 SQLite 的应用状态组件 `nib-statestore`：

1. **引入纯 Go `github.com/jackc/pgx/v5`（`go.mod` / `go.sum`）**：
   - 仅引入纯 Go `github.com/jackc/pgx/v5`（通过 `github.com/jackc/pgx/v5/stdlib` 注册 `"pgx"` 驱动），**严格保持 `CGO_ENABLED=0` 纯 Go 构建与 `.golangci.yml` `no_cgo` 门禁通过**。

2. **共享 PostgreSQL 工具与 SQL 方言底座（`internal/pgutil/open.go` + `internal/pgutil/dialect.go`）**：
   - `Dialect` 枚举：`DialectSQLite`、`DialectPostgres`；
   - `PoolOptions` 与确定性零值默认：`MaxOpenConns`（默认 `10`）、`MaxIdleConns`（默认 `5`）、`ConnMaxLifetime`（默认 `30 * time.Minute`）、`PingTimeout`（默认 `5 * time.Second`）；
   - `OpenDB(ctx context.Context, dsn string, opts PoolOptions) (*sql.DB, error)`：
     - 校验非空 DSN，调用 `sql.Open("pgx", dsn)`，套用 `PoolOptions` 默认值并执行带 `PingTimeout` 的 `PingContext(ctx)`；
     - **Fail-Closed 脱敏（`RedactDSN` / `SanitizeError`）**：
       - `RedactDSN(dsn string) string` 同时支持 URL 形式（`postgres://` 与 `postgresql://`）与 libpq `key=value` 形式（含未加引号 `password=secret` 与单引号含空格/转义 `password='my pass\'word'`）；当 URL 含非法字符（如未编码 `@`/`"`/`\n`）导致 `net/url.Parse` 失败时，必须执行 **fail-closed 权威段剥离（绝不原样返回未脱敏 DSN）**；
       - `SanitizeError(err error, dsn string) error` 同步清除明文密码、URL 编码/解码变体与完整原始 DSN（空密码时安全跳过不误删）；
   - `Rebind(dialect Dialect, query string) string`：
     - `DialectSQLite` 原样返回；
     - `DialectPostgres` 将位置占位符 `?` 确定性改写为 `$1, $2, ...`，**词法安全跳过全部 PostgreSQL 字面量与注释**：
       - 单引号字符串（含 `''` 转义）与 PostgreSQL C 风格转义字符串 `E'...'`/`e'...'`（含 `\'` 与 `\\`）；
       - 美元引号字符串 `$$...$$` 与 `$tag$...$tag$`；
       - 双引号标识符（含 `""` 转义）；
       - `--` 单行注释与 PostgreSQL 嵌套 `/* /* ... */ */` 块注释；
   - 错误分类辅助函数（同时兼容 SQLite 与 `*pgconn.PgError`）：
     - `IsUniqueViolation(err error) bool`（SQLSTATE `23505` / SQLite `UNIQUE` / `PRIMARY KEY`）；
     - `IsForeignKeyViolation(err error) bool`（SQLSTATE `23503` / SQLite `FOREIGN KEY`）；
     - `IsRetryable(err error) bool`（SQLSTATE `40001` / `40P01` / SQLite `SQLITE_BUSY`）。

3. **独立测试隔离子包（`internal/pgutil/pgtest/schema.go`）**：
   - **独立子包防生产二进制污染**：将依赖 `"testing"` 的测试辅助放入独立子包 `internal/pgutil/pgtest`（生产代码绝不导入，彻底避免 `testing.init()` 向 `cmd/erya` 注入 `-test.*` 旗标）；
   - 冻结签名：`OpenTestSchemaDB(t testing.TB) (*sql.DB, string)`（返回 `(schemaDB, schemaDSN)`）与 `WithSchemaSearchPath(baseDSN, schema string) (string, error)`；
   - **连接池级 `search_path` 绑定（防并发测试串库）**：在 `schemaDSN` 连接参数层绑定 `search_path=<schema>`（经 `pgx.ParseConfig` / DSN 查询参数注入 `search_path=erya_test_<12hex>`），确保连接池内每一条新建连接均严格隔离在 `erya_test_<12hex>` Schema（**严禁**仅在单连接上执行 `SET search_path`）；
   - `ERYA_TEST_POSTGRES_DSN` 为空时 `t.Skip`；`t.Cleanup` 中**先关闭 `schemaDB`**，再经基础管理员连接执行 `DROP SCHEMA IF EXISTS <schema> CASCADE`。

4. **`nib-statestore.yaml` PostgreSQL v2 化（`internal/daprhost/components.go`，存量 419 LOC）**：
   - 将 `renderNibStateStoreYAML(slashStateDir string)` 升级为接收 `cfg hostConfig, slashStateDir string`；
   - 当 `cfg.store == StorePostgreSQL` 且 `cfg.enableEmbeddedNib == true` 时，`nib-statestore.yaml`（组件名 `sofa-statestore`）渲染为 `type: state.postgresql`（`version: v2`）：
     - `connectionString` 使用 YAML 转义后的 `cfg.postgresConnectionStr`；
     - `actorStateStore: "false"`（**严守 Dapr 单 `actorStateStore: "true"` 不变量**）；
     - **`tablePrefix: "nib_"`** 与 `metadataTableName: "nib_metadata"`（对齐 Dapr `state.postgresql` v2 规范——v2 忽略 v1 的 `tableName`，必须使用 `tablePrefix` 实现与 `statestore` 默认 `state` 表的物理隔离）；
     - 严禁包含 SQLite 专有元数据 `busyTimeout`；
   - 当 `cfg.store == StoreSQLite` 时保持原有 `nib-kv-state.db` 输出 100% 字节级一致。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/blob/*`、`internal/search/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `go.mod` / `go.sum` | 引入纯 Go `github.com/jackc/pgx/v5` 依赖（保持 `CGO_ENABLED=0`）。 |
| `internal/pgutil/open.go` | 新增文件：`PoolOptions` 默认值、`OpenDB` 探活与 fail-closed `RedactDSN`/`SanitizeError`。 |
| `internal/pgutil/dialect.go` | 新增文件：`Dialect`、全词法安全 `Rebind` 与 SQLSTATE/SQLite 错误分类器。 |
| `internal/pgutil/dialect_test.go` | 新增文件：`Rebind` 全词法边界、DSN 脱敏、错误分类与 `TestPGUtil_Adversarial`（Tier 1 零外部依赖）。 |
| `internal/pgutil/pgtest/schema.go` | 新增文件（测试专用子包）：`WithSchemaSearchPath` 与连接池级隔离的 `OpenTestSchemaDB(t testing.TB) (*sql.DB, string)`。 |
| `internal/pgutil/pgtest/schema_test.go` | 新增文件：Tier 1 测试 `WithSchemaSearchPath` 与 `OpenTestSchemaDB` 缺省跳过（同步保障 `deadcode -test` 门禁 100% 可达）。 |
| `internal/daprhost/components.go` | `renderNibStateStoreYAML` 支持 `StorePostgreSQL`（`state.postgresql` v2、`actorStateStore: "false"`、`tablePrefix: "nib_"`；存量 419 LOC）。 |
| `internal/daprhost/components_nib_test.go` | 补充 `StorePostgreSQL + EnableEmbeddedNib` 组件渲染、单 `actorStateStore`、`tablePrefix: "nib_"` 与密码转义断言。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `rebind_preserves_quotes_dollar_quotes_escape_strings_and_nested_comments`：验证普通 SQL 以及 `'a''?b'`、`E'it\'s ?'`、`$$?$$`、`$tag$?$tag$`、`"col""?"`、`-- ?`、`/* outer /* ? */ still ? */` 内的 `?` 不被改写，真实参数位按序转为 `$1..$N`。
2. `render_nib_statestore_postgresql_v2_uses_table_prefix_and_single_actor_store`：`StorePostgreSQL + EnableEmbeddedNib=true` 时，扫描全部生成 YAML 断言仅 `statestore` 具 `actorStateStore: "true"`，`nib-statestore.yaml` 为 `state.postgresql` v2 且含 `actorStateStore: "false"`、`tablePrefix: "nib_"`、`metadataTableName: "nib_metadata"`、无 `tableName`/`busyTimeout`/`state.sqlite`。
3. `pgtest_schema_dsn_binds_search_path_and_skips_when_env_unset`：验证 `WithSchemaSearchPath` 在 URL 与 libpq DSN 上正确注入 `search_path=erya_test_...`；调用 `OpenTestSchemaDB` 在未设 `ERYA_TEST_POSTGRES_DSN` 时安全 `Skip`（同步确保 `deadcode -test` 零孤立函数）。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `open_db_rejects_empty_dsn_and_redacts_url_and_libpq_passwords`：空 DSN 直接 fail-closed；不可达 DSN 报错中严禁出现明文或 URL 编码密码（覆盖 `postgres://`、`postgresql://`、非法未编码 `@`/`"`/`\n` 权威段与 libpq `password='my pass\'word'`）。
2. `error_classifiers_match_pg_sqlstate_and_sqlite_errors`：构造 `&pgconn.PgError{Code: "23505"}`、`23503`、`40001`、`40P01` 与 SQLite 等价错误，验证分类 100% 准确。

### 3.3 对抗性与边界测试（`TestPGUtil_Adversarial`）
- **特殊字符密码脱敏与 YAML 转义**：密码含 `@`、`:`、`"`、`\`、换行符时 `RedactDSN` fail-closed 不漏明文、`renderNibStateStoreYAML` 正确转义无 YAML 注入；
- **未闭合词法单元安全防护**：未闭合单引号、未闭合 `$tag$` 或未闭合嵌套 `/*` 时 `Rebind` 安全结束无越界 panic。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/pgutil/... ./internal/daprhost/...` 全绿。
2. `CGO_ENABLED=0 go build ./cmd/erya` 通过。
3. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test` 与 `no_cgo` 门禁）。
