# 切片 121：Stage 10 五大反例（`CE-35`..`CE-39`）与全栈 PostgreSQL 等价收官

> **所属阶段**：Stage 10 · Wave C（全栈反例验收与双后端等价证明）  
> **前置依赖**：切片 `114`、`114b`、`115`–`120`、`120b`（全部 9 个前置切片）  
> **工作量预算**：`C=3, B=2, L=0 (纯新增验收测试套件), S=3, G=2 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立 Stage 10 全栈 PostgreSQL 对抗反例回归套件与双后端（SQLite vs PostgreSQL）等价/重启持久化/版本迁移验收套件，严格遵循 `AGENTS.md` §5 Tier 1（零外部数据库 `-race` 快速确定性测试）与 Tier 2（`//go:build integration`，由 `ERYA_TEST_POSTGRES_DSN` 驱动真实 PostgreSQL 实例）分层纪律，使用外部测试包 `package cli_test` 与 `package server_test` 保证零循环依赖：

1. **Tier 1 零外部依赖反例回归（`internal/cli/stage10_postgres_counterexamples_test.go`，`package cli_test`）**：
   - **`CE-35` 确定性守卫**：
     - 验证 `--store postgresql` + `EnableEmbeddedNib=true` 渲染的 Dapr YAML：仅 `statestore` 具 `actorStateStore: "true"`，`nib-statestore.yaml` 为 `type: state.postgresql`（`version: v2`）、`actorStateStore: "false"`、`tablePrefix: "nib_"`、`metadataTableName: "nib_metadata"`，且绝不含 `tableName`、`busyTimeout` 或 `state.sqlite`；
     - 验证 `120` 全量冲突旗标启动期 fail-closed：`--in-memory --store postgresql`、`--in-memory --auto-migrate=false`、`--store postgresql --search-db <path>` 与 `--store postgresql` 缺 DSN；
     - 验证含特殊字符密码的不可达 DSN 报错与 `stderr` 日志经 `pgutil.SanitizeError` / `RedactDSN`（覆盖 `postgres://`/`postgresql://`/非法权威段/libpq 单引号）后零明文或 URL 编码密码泄漏；
   - **`pgutil` 词法与错误分类全量矩阵**：覆盖 `114` 的 `''`、`E'...'`/`e'...'`、`$$...$$`/`$tag$...$tag$`、`""`、`--`、嵌套 `/* /* ... */ */`、`Rebind` 与 SQLSTATE `23505`/`23503`/`40001`/`40P01` 分类。

2. **Tier 2 真实 PostgreSQL 全栈等价、重启持久化与迁移门禁验收（`internal/server/stage10_postgres_integration_test.go`，`package server_test` + `//go:build integration`）**：
   - 统一调用 `114` 冻结的 **`pgtest.OpenTestSchemaDB(t testing.TB) (*sql.DB, string)`** 获取 `(schemaDB, schemaDSN)`（`ERYA_TEST_POSTGRES_DSN` 为空时内部自动 `t.Skip`，非空时自动创建连接池级 `search_path` 隔离 Schema 并在 `t.Cleanup` 清理）：
   - **`CE-35`（零本地 SQLite 文件实测）**：经 `schemaDSN` 真实打开 PostgreSQL 版 `blob` + `collab` + `search` + HTTP Server，扫描 `stateDir` 断言零 `.sqlite` / `.db` 应用数据文件；
   - **`CE-36`（双后端并发与契约等价）**：在同一测试中对 SQLite 与 PostgreSQL 镜像执行 Wiki 多版本、Draft 并发 **`SubmitDraftDelta`**（含同 `operation_id` 幂等回执与同 `base_rev` 冲突）、委托令牌签发/吊销（吊销后返 `401 UNAUTHORIZED`）、描图纸 `idempotency_key` 并发创建（冲突返 `collab.ErrIdempotencyConflict`）与 `409 STALE_OVERLAY_REVISION` 冲突，断言返回状态码、错误码与实体状态 100% 一致；
   - **`CE-37`（`BackendPostgresHybrid` 检索等价与层次/Vault Fence 裁剪）**：灌入中英文混合与英文词干词条及 `/internal`、`/internal/hr`、`/internal/hr/public_jobs`、`/sales`、`/sales_archive` 空间，断言 PostgreSQL `SearchProjection` 与 `SQLiteFTS5Backend` 在 `SearchQuery.AllowedSpacePrefixes`（空数组 fail-closed 非 nil `[]SearchHit{}` + 前缀防混淆）与 `SearchQuery.DeniedVaultFencePrefixes`（Vault Fence 屏蔽 + 子空间重授权）上的命中集合与 `ORDER BY score DESC, doc_id ASC` 顺序 100% 等价；
   - **`CE-38`（重启持久化与 Stage 8/9 端到端闭环）**：在 PostgreSQL 上执行上传 `.md` 附件 → 创建/修改描图纸 → 审批 `Apply` → 索引并全文检索命中 → **关闭并重新打开所有 PostgreSQL Store（模拟进程重启）** → 验证附件、描图历史、检索结果与二次 `PUT /api/v1/wiki/{id}` 保存 100% 持久可读、零数据丢失；
   - **`CE-39`（版本化 DB 迁移与 `--auto-migrate=false` 门禁）**：在空 `schemaDSN` 上经 `cli.ExecuteContext` 串联执行只读 `erya db status --json`（`initialized=false`、零建表）→ `--auto-migrate=false` 校验 fail-closed（`dbmigrate.ErrSchemaNotInitialized` + `"run 'erya db migrate' first"` 提示）→ `erya db migrate --json` 初始化 `0 -> vN` → 再次执行幂等（`upgraded=false`、退出码 `0`）→ 向 `erya_schema_migrations` 注入超前版本 `v(N+1)` 验证 `erya db migrate`（`ExitGeneral` + `SCHEMA_VERSION_AHEAD`，绝非 `ExitUsage`）与 `--auto-migrate=false`（`dbmigrate.ErrSchemaVersionAhead`）双双 fail-closed。

**严禁触碰**：任何生产代码文件（本片为纯验收测试套件）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/stage10_postgres_counterexamples_test.go` | 新增文件（`package cli_test` · Tier 1）：`CE-35` 组件/参数/脱敏守卫与 `TestStage10Postgres_Adversarial`。 |
| `internal/server/stage10_postgres_integration_test.go` | 新增文件（`package server_test` + `//go:build integration` · Tier 2）：`CE-35`..`CE-39` 真实 PostgreSQL 全栈等价、重启持久化与迁移门禁 E2E。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD，统一 `TestStage10*` 命名）

### 3.1 主流程测试（Happy Path）
1. `TestStage10CE35_PostgresConfigAndRedactionGuard`（Tier 1）：验证 Dapr 组件单 `actorStateStore: "true"`、`nib-statestore.yaml` 为 `state.postgresql` `v2` + `actorStateStore: "false"` + `tablePrefix: "nib_"` + `metadataTableName: "nib_metadata"`（无 `tableName`/`busyTimeout`/`state.sqlite`）、冲突旗标拒绝与 DSN 密码全脱敏。
2. `TestStage10CE38_PostgresFullStackWorkflowAndRestartDurability`（Tier 2 `//go:build integration`）：全栈 PostgreSQL 附件 → 描图 → `Apply` → 检索 → 重启后二次编辑保存完整闭环，并验证 `stateDir` 零 SQLite 应用文件（`CE-35`）。
3. `TestStage10CE39_PostgresDBMigrateAndAutoMigrateFalseGate`（Tier 2 `//go:build integration`）：基于 `pgtest.OpenTestSchemaDB(t)` 与 `cli.ExecuteContext` 完整跑通空 Schema `db status` 只读 → `--auto-migrate=false` 拦截 → `db migrate` `0 -> vN` + 幂等重跑 → 超前 `v(N+1)` 双拦截（`ExitGeneral`/`SCHEMA_VERSION_AHEAD` 与 `ErrSchemaVersionAhead`）。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `TestStage10CE36_SQLiteVsPostgresContractParity`（Tier 2 `//go:build integration`）：SQLite 与 PostgreSQL 镜像跑通并发 `SubmitDraftDelta`、`idempotency_key` 冲突（`collab.ErrIdempotencyConflict`）、CAS `409 STALE_OVERLAY_REVISION` 与吊销委托 `401 UNAUTHORIZED`。
2. `TestStage10CE37_PostgresSearchParityAndACLTrimming`（Tier 2 `//go:build integration`）：中英文词干混合检索等价、`AllowedSpacePrefixes`（空 fail-closed + 防前缀混淆）与 `DeniedVaultFencePrefixes`（Vault Fence 屏蔽 + 子空间重授权）裁剪断言。

### 3.3 对抗性与边界测试（`TestStage10Postgres_Adversarial`）
- 覆盖混合特殊字符 DSN 脱敏（URL 非法权威段 + libpq 单引号）、`pgutil.Rebind` 全部词法边界、重复关闭幂等性以及 `ERYA_TEST_POSTGRES_DSN` 缺省时 `pgtest.OpenTestSchemaDB(t)` 安全跳过零误报。

---

## 4. 验收门禁

1. `go test -race -count=1 ./internal/cli -run 'TestStage10'` 全绿。
2. `go test -tags=integration -run '^$' ./internal/server` 强制通过（验证 `//go:build integration` 套件 100% 类型检查与编译通过）；提供 `ERYA_TEST_POSTGRES_DSN` 时执行 `go test -tags=integration -count=1 ./internal/server -run 'TestStage10'` 全绿。
3. `CGO_ENABLED=0 go build ./cmd/erya` 纯 Go 构建通过。
4. `go run ./scripts/check-go-quality.go` 全绿（含 `deadcode -test` 与 `no_cgo` 门禁）。
