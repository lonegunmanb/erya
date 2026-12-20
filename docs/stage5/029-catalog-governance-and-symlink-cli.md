# 切片 029：目录治理、三档 `AgentMode`、`VaultFence`、权限/Agent 上限与软链接 CLI 命令

> **所属阶段**：Stage 5（L3-2 `erya` CLI）  
> **SWU 预算**：`C=3 + B=3 + L=0 + S=3 + G=0 = 9`（M，严格 `<= 12`）  
> **前置依赖**：切片 `027`（`internal/cli` 根命令、配置与 `Client`）

---

## 1. 目标与边界

为 `cmd/erya` 实现目录树与治理相关的全部 CLI 命令组，1:1 对接 Stage 4 `internal/server/handlers_catalog.go` 的 8 个端点：
1. `erya catalog get`（`GET /api/v1/catalog`）
2. `erya space create`（`POST /api/v1/spaces`）
3. `erya space mode`（`PUT /api/v1/spaces/mode`）
4. `erya space vault-fence`（`PUT /api/v1/spaces/vault-fence`）
5. `erya space grant`（`PUT /api/v1/spaces/grants`）
6. `erya agent ceiling set`（`PUT /api/v1/agents/ceilings`）
7. `erya symlink create`（`POST /api/v1/symlinks`）
8. `erya symlink rm`（`DELETE /api/v1/symlinks/{linkID}`）

- **严禁触碰**：`internal/server/*`、`internal/domain/*`、`internal/actor/*`；本片不实现 `space mutate/review/rollback-bot/query/hoist`（留给 `030`）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/catalog_cmd.go` | `erya catalog get`、`erya space` 父命令与 `create`/`mode`/`vault-fence`/`grant`、`erya agent ceiling set` 及权限掩码/AgentMode 解析助手。 |
| `internal/cli/symlink_cmd.go` | `erya symlink create` 与 `erya symlink rm`（严格 `url.PathEscape(linkID)`）。 |
| `internal/cli/root.go` | 注册 `catalog`、`space`、`agent`、`symlink` 顶层命令组（`space` 父命令可由 `030` 继续挂载子命令）。 |
| `internal/cli/catalog_cmd_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 安全/越权/VaultFence 对抗）。 |

---

## 3. 冻结命令树、Flags 与 Wire 契约（保姆级）

> **所有 JSON 字段名必须与 `internal/server/handlers_catalog.go` 逐字节一致！**

### 3.1 通用参数解析规则

1. **权限掩码解析 `parsePermMask(raw string) (domain.PermissionMask, error)`**：
   - 逗号分隔、去空白、转大写；合法 token 仅限：`NONE`（`0`）、`READ`（`PermRead`）、`WRITE`（`PermWrite`）、`GOVERN`（`PermGovern`）、`ALL`（`PermAll`）；
   - 空字符串、未知 token、或 `NONE` 与其他权限混用（如 `NONE,READ`）一律返回错误（`ExitUsage (2)`）。
2. **`AgentMode` 解析 `parseAgentMode(raw string) (domain.AgentMode, error)`**：
   - 仅接受 `READ_ONLY`、`REVIEW_REQUIRED`、`AUTOPILOT`（大小写不敏感后转为标准大写常量），其余返回 `ExitUsage (2)`。
3. **`SymlinkMode` 解析**：仅接受 `RO` 或 `RW`，其余返回 `ExitUsage (2)`。

### 3.2 命令与精确 REST 映射表

| CLI 命令 | Args & Flags | HTTP 方法与路径 | 请求体 JSON 字段 |
| :--- | :--- | :--- | :--- |
| `erya catalog get` | `cobra.NoArgs` | `GET /api/v1/catalog` | 无；解码 `catalog`、`allowed_prefixes`、`denied_vault_fences` |
| `erya space create <space-path>` | `ExactArgs(1)`；`--mode <mode>`（可选）、`--vault-fence`（bool） | `POST /api/v1/spaces` | `{"space_path":"...","explicit_mode":"..."(仅设置时),"vault_fence":bool}` |
| `erya space mode <space-path>` | `ExactArgs(1)`；`--mode <mode>` 与 `--inherit`（`MarkFlagsMutuallyExclusive` + `MarkFlagsOneRequired`） | `PUT /api/v1/spaces/mode` | `--mode`：`{"space_path":"...","explicit_mode":"..."}`；`--inherit`：`{"space_path":"..."}`（**不可发送 `"explicit_mode": null`**！`decodeValidatedBody` 拒绝 `null` 字段！） |
| `erya space vault-fence <space-path>` | `ExactArgs(1)`；`--enabled`（bool，必填 `MarkFlagRequired("enabled")`） | `PUT /api/v1/spaces/vault-fence` | `{"space_path":"...","vault_fence":bool}` |
| `erya space grant <space-path>` | `ExactArgs(1)`；`--subject <id>`（必填）、`--perm <mask>`（必填） | `PUT /api/v1/spaces/grants` | `{"space_path":"...","subject_id":"...","perm_mask":uint8}` |
| `erya agent ceiling set <agent-id>` | `ExactArgs(1)`；`--max-perm <mask>`（必填）、`--prefix <path>`（StringSlice，必填至少 1 项） | `PUT /api/v1/agents/ceilings` | `{"agent_id":"...","max_perm":uint8,"allowed_prefixes":["..."]}` |
| `erya symlink create` | `NoArgs`；`--id`、`--via`、`--host`、`--entity`、`--mode RO\|RW`（均必填）、`--predicate`（可选 StringSlice） | `POST /api/v1/symlinks` | `{"link_id":"...","via_space_path":"...","host_space_path":"...","entity_id":"...","mode":"RO"\|"RW","allowed_predicates":[...]}` |
| `erya symlink rm <link-id>` | `ExactArgs(1)` | `DELETE /api/v1/symlinks/{url.PathEscape(linkID)}` | 无 |

> ⚠️ **防踩坑高亮（来自 `handlers_catalog.go:125-153` 与 `:258`）**：
> 1. **严禁对必填零值字段加 `omitempty`**：`decodeOrFail` 强制要求 `"vault_fence"`、`"perm_mask"`、`"max_perm"` 键必须存在。若对它们加了 `omitempty`，传 `--enabled=false`、`--perm NONE`（`0`）或 `--max-perm NONE`（`0`）时会漏掉该键并被服务端返回 `400 INVALID_INPUT`！
> 2. **可选指针/切片字段必须加 `omitempty`**：`decodeValidatedBody` 会**显式拒绝任何值为 `null` 的 JSON 字段**！因此 `erya space mode /a --inherit` 必须完全省略 `explicit_mode` 字段，`erya symlink create` 未传 `--predicate` 时必须省略 `allowed_predicates` 字段，绝不可发出 `null`。

### 3.3 输出格式

- `--json`：原样格式化输出服务端响应 JSON 到 `stdout`；
- 默认文本模式：
  - `catalog get`：输出稳定排序的空间表（`SPACE` / `MODE` / `VAULT_FENCE`）与软链接表；
  - 写命令（`create`/`mode`/`vault-fence`/`grant`/`ceiling set`/`symlink create`/`symlink rm`）：输出一行简洁确认（含 `space_path` / `link_id` 与服务端返回的 `accepted`/`revision` 或 `catalog_version` 摘要）。

---

## 4. 绵密测试矩阵（`internal/cli/catalog_cmd_test.go`，红灯先行 TDD）

> 全部测试基于真实 `actorhost.NewMemCluster("user:admin")` + `srv, _ := server.NewServer(cluster.Invoker(), server.Options{}); httptest.NewServer(srv.Handler())` + 真实 `NewRootCmd()` 执行！

### 4.1 主流程测试（Happy Path）
1. `TestCatalogAndSpace_Lifecycle_HappyPath`：
   - `user:admin` 执行 `erya space create /eng --mode REVIEW_REQUIRED` -> `ExitOK`；
   - `erya space create /eng/secret --vault-fence` -> `ExitOK`；
   - `erya space mode /eng --mode AUTOPILOT` -> `ExitOK`，随后 `erya space mode /eng --inherit` -> `ExitOK`（验证不发送 `null`）；
   - `erya space vault-fence /eng/secret --enabled=false` -> `ExitOK`（验证 `false` 未被 `omitempty` 吞掉）；
   - `erya space grant /eng --subject user:bob --perm READ,WRITE` -> `ExitOK`（并验证 `--perm NONE` 清权也可成功）；
   - `erya agent ceiling set agent:bot-1 --max-perm READ,WRITE --prefix /eng` -> `ExitOK`；
   - `erya catalog get --json` 验证以上变更全部可见且 `stdout` 为合法 JSON。
2. `TestSymlink_CreateAndRemove_HappyPath`：创建 `/team-a` 与 `/team-b`，执行 `erya symlink create --id link-1 --via /team-b --host /team-a --entity ent-1 --mode RW`，`catalog get` 确认存在，再执行 `erya symlink rm link-1` 确认移除成功。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestSpaceCreate_DuplicateSpace_ReturnsExitConflict`：重复创建 `/eng`，断言返回 `ExitConflict (5)` 且 `stderr` 含 `SPACE_ALREADY_EXISTS`。
2. `TestSpaceMode_MutuallyExclusiveOrMissingFlags_ReturnsExitUsage`：同时传 `--mode AUTOPILOT --inherit`，或两者都不传，均返回 `ExitUsage (2)`。
3. `TestPermMaskAndMode_InvalidValues_ReturnExitUsage`：`--perm READ,UNKNOWN`、`--perm NONE,READ`、`--perm ""`、`--mode GOD_MODE`、`--mode INVALID`（symlink）均在本地拦截返回 `ExitUsage (2)`。
4. `TestSymlinkRm_NotFound_ReturnsExitNotFound`：删除不存在的 `link-missing` 返回 `ExitNotFound (4)`。
5. `TestCatalogGet_MissingIdentity_ReturnsExitUsage`：未设置 `--identity` / `ERYA_IDENTITY` 直接调 `erya catalog get`，本地返回 `ExitUsage (2)`。

### 4.3 对抗性与安全边缘测试（`TestCatalogCLI_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `bot_governance_escalation_refused` | `--principal-kind AGENT --identity agent:bot-1 --on-behalf-of user:admin` 依次尝试 `space create`、`space mode`、`space vault-fence`、`space grant`、`agent ceiling set`、`symlink create`、`symlink rm` | 全部返回 `ExitAuth (3)`（`403 GOVERNANCE_HUMAN_ONLY`），零状态变更 |
| `vault_fence_hidden_from_unauthorized_user` | `user:admin` 创建 `/vault --vault-fence` 并授予 `user:bob` 仅 `/public` 读权；`user:bob` 执行 `erya catalog get --json` 及 `erya space mode /vault --mode AUTOPILOT` | `catalog get` 输出中**完全不包含 `/vault` 字样**；`space mode /vault` 返回 `ExitNotFound (4)` 或 `ExitAuth (3)`，不泄漏空间存在性 |
| `symlink_rm_path_traversal_escaped` | `erya symlink rm "../spaces"` 或 `"a/b?evil=1#frag"` | 客户端经 `url.PathEscape` 转义为单段路径参数，**绝不触发其他 REST 路由**，返回 `ExitNotFound (4)` |
| `symlink_ancestor_descendant_rejected` | `--via /eng --host /eng/sub`（父子直系建软链接） | 服务端拒绝并返回 `ExitUsage (2)` 或 `ExitAuth (3)` |
| `space_path_traversal_rejected` | `erya space create "/eng/../secret"` 或 `"relative/path"` | 返回 `ExitUsage (2)`（`INVALID_SPACE_PATH`） |
| `null_field_not_emitted_on_inherit` | `erya space mode /eng --inherit`（抓包断言原始 HTTP Body） | 请求体 JSON 不包含 `"explicit_mode"` 键（杜绝 `null` 被 `decodeValidatedBody` 拒绝） |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/cli/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全量通过。
