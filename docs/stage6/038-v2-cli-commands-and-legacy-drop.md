# 切片 038：L3-2 `erya` CLI v2 命令切换（`eval`/`link`/`entity move`/`space visibility|imports` 与下线 `symlink`/`hoist`）

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `037`（L3-1 REST v2 控制面与 `POST /api/v1/eval` 已就绪）

---

## 1. 目标与边界

将 `cmd/erya` + `internal/cli` 全面升级至 v2 五维正交架构，下线过时的 `symlink` 与 `space hoist` 命令：
1. **新增命令**：
   - `erya space visibility <space-path> --package PUBLIC|INTERNAL|PRIVATE --default-object PUBLIC|INTERNAL|PRIVATE`
   - `erya space imports <space-path> [--import <space>[:ONTOLOGY_AND_RULES|ONTOLOGY_RULES_AND_FACTS]...] [--alias <space>:<old>=<new>...] [--file <imports.json|->] [--clear]`（支持完整配置 `predicate_aliases`，并更新 `internal/cli/client.go` `decodeAPIError` 将 `APIError.Details` 输出到 `stderr` 供 CLI 用户直接查看 `409 PREDICATE_CONFLICT` 冲突谓词清单！）
   - `erya link propose --id <id> --source-space <p> --source-entity <e> --target-space <p> --target-entity <e> --predicate <pred> --evidence-space <p> --evidence-claim <cid>`
   - `erya link modify <link-id> --predicate <pred> --evidence-space <p> --evidence-claim <cid>`
   - `erya link review <link-id> --side SOURCE|TARGET --expected-version <n> (--approve | --reject) --comment <text>`
   - `erya link revoke <link-id> --reason <text>`
   - `erya entity move <entity-id> --from <space> --to <space> [--visibility PUBLIC|INTERNAL|PRIVATE] [--auto-accept-links=true|false]`
   - `erya entity settings <entity-id> --space <space> [--visibility PUBLIC|INTERNAL|PRIVATE] [--auto-accept-links=true|false]`（对接 `PUT /api/v1/entities/{entityID}/settings`，至少指定 `--visibility` 或 `--auto-accept-links` 之一）
   - **`erya eval`**（v2 统一求值命令，对接 `POST /api/v1/eval`）与 **`erya eval revalidate --file <req.json|->`**（对接 `POST /api/v1/eval/revalidate`，补齐 `nib` 重验 CLI 一致性！）：
     - `--mode ROOTS|DIRECTORY`（默认 `ROOTS`）、`--space <viewer-space>`（必填）、`--root <entity-id>`（可重复，`ROOTS` 模式必填）、`--max-hops <int>`（未传默认 `3`，传 `0` 显式禁用扩展）、`--max-entities <int>`、`--max-facts <int>`、`--max-rows <int>`、`--case <id>`；
     - 清晰区分输出三态结果：**`COMPLETE`**（`ExitOK (0)`）、**`INCOMPLETE_BUDGET_EXCEEDED`**（打印诊断与 `retry_hint` 到 `stderr`，输出部分 JSON 到 `stdout` 且返回明确退出码或 `--allow-incomplete` 标志控制；默认对脚本安全返回 `ExitIncomplete (6)` 防止自动化流水线把不完整诊断误当完整结论！）、**`DELEGATED_TO_NIB`**（输出 `delegation_task_id`）。
2. **升级既有命令**：
   - `erya server`：默认开启 `EnableV2WriteGate: true`（服务端强制治理，零客户端绕过口）；
   - `erya catalog get`：更新 `writeCatalogText` & `catalogSpaceRows` 渲染 `PackageVisibility`/`Imports` 与 `PeerLinks`，**彻底删除引用 `resp.Catalog.Symlinks` 的 `catalogSymlinkRows`**（保证 `039` 删除 `CatalogState.Symlinks` 时 CLI 零编译错误！）；
   - `erya space mutate`：移除 `--via-symlink` 与 `--expected-epoch` Flag；
   - `erya space rollback-bot`：新增 `--dry-run` Flag（对接 `BotRollbackReq.DryRun`，先预演再回退，与 `new-02` 一致！）；
   - `erya space query`：新增支持 `REVISIONS` 与 `ACTIVE_CLAIMS`（配 `--offset`/`--limit`）；
   - `erya entity preview`：新增 `--include-non-active-links` Flag，文本渲染对 `Opaque: true` 节点显示 `[REDACTED]`（不打印真实 ID）。
3. **移除遗留命令**：删除 `internal/cli/symlink_cmd.go`，从 `root.go` 移除 `symlink`，从 `space_cmd.go` 移除 `hoist`，同步更新既有 CLI 测试。

- **严禁触碰**：不删除 `internal/server`、`contracts/actors`、`internal/domain` 的 v1 代码（全部留待 `039` 原子清理并重跑极简 TLA+）。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/cli/client.go` & `exitcodes.go` | `decodeAPIError` 透传并格式化 `APIError.Details`（展示 `PREDICATE_CONFLICT` 冲突清单）；`exitcodes.go` 新增 `ExitIncomplete = 6`。 |
| `internal/cli/link_cmd.go` | 新增 `erya link propose\|modify\|review\|revoke`（`linkID` 严格 `url.PathEscape`；`approve` 不可 `omitempty`；`expected-version` 必须 `> 0`）。 |
| `internal/cli/eval_cmd.go` | 新增 `erya eval`（支持 `ROOTS`/`DIRECTORY`、全部预算 Flag、`CostMetrics` 展示与三态退出码控制）。 |
| `internal/cli/catalog_cmd.go` | 新增 `space visibility` 与 `space imports`；更新 `writeCatalogText` 渲染 `PackageVisibility`/`Imports`/`PeerLinks` 并删除 `catalogSymlinkRows`。 |
| `internal/cli/space_cmd.go` & `entity_cmd.go` & `server_cmd.go` & `root.go` | 移除 `hoist`/`--via-symlink`/`--expected-epoch`；新增 `entity move` 与 `entity settings`；`server` 默认 `EnableV2WriteGate: true`；`root.go` 注册 `link` 与 `eval`、移除 `symlink`。 |
| `internal/cli/symlink_cmd.go` | **删除**。 |
| `internal/cli/v2_cli_test.go` & 既有 CLI 测试更新 | 本片完整三层测试矩阵（真实 `erya server --in-memory` / `httptest.NewServer(srv.Handler())` + `NewRootCmd()`）。 |

---

## 3. 关键防踩坑契约（保姆级）

1. **`--max-hops` 指针区分**：仅当 `cmd.Flags().Changed("max-hops")` 为 `true` 时才填 `Budget.MaxHops = &hops`（未传用默认 `3` 跳；传 `--max-hops 0` 发 `"max_hops": 0`）。
2. **`--auto-accept-links` 指针区分**：仅当 `cmd.Flags().Changed("auto-accept-links")` 为 `true` 时才在 `MoveEntityReq` 中发 `new_auto_accept`。
3. **`--approve` / `--reject` 不可 `omitempty`**：`erya link review --reject` 必须显式发出 `"approve": false` 与 `"expected_version": n`。
4. **`--clear` 与 `--import` 互斥**：`erya space imports /a --clear` 发出 `"imports": []`（非 `null`）。
5. **不完整求值安全退出码（`CE-05` CLI 守卫）**：`erya eval` 收到 `INCOMPLETE_BUDGET_EXCEEDED` 时默认返回 **`ExitIncomplete (6)`**（诊断信息写 `stderr`，JSON 写 `stdout`），仅当用户显式传 `--allow-incomplete` 才返回 `0`，彻底防止外部脚本把截断前缀当成“无冲突”完整结论！

---

## 4. 绵密测试矩阵（`internal/cli/v2_cli_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestCLIV2_EvalRootsAndDirectory_HappyPath`：`user:admin` 通过 CLI 配置 `visibility`/`imports`、完成 `link propose` + `link review` 后，运行 `erya eval --mode ROOTS --space /d0 --root ent:jordan --json` 验证 `COMPLETE` 返回 `ExitOK (0)` 并包含 `manifest` 与 `cost_metrics`；再测 `--max-hops 0` 与 `--mode DIRECTORY`。
2. `TestCLIV2_LinkModifyVersionPinnedAndRevoke`：`link modify` 升至 `v2` -> 目标 Owner `link review --side TARGET --expected-version 2 --approve` -> 源 Owner `link revoke`。
3. `TestCLIV2_EntityMoveAndOpaquePreview`：`erya entity move` 跨目录/下移实体，`user:bob` 执行 `erya entity preview` 渲染 `[REDACTED]`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestCLIV2_LegacySymlinkAndHoistRemoved_ReturnExitUsage`：调用 `erya symlink ...` 与 `erya space hoist ...` 均返回 `ExitUsage (2)`。
2. `TestCLIV2_EvalEmptyRootsOrInvalidFlags_ReturnExitUsage`：`erya eval --mode ROOTS --space /d0`（缺 `--root`）、`--max-hops -1`、`link review --expected-version 0` 全部本地返回 `ExitUsage (2)`。
3. `TestCLIV2_EvalBudgetExceeded_ReturnsExitIncompleteByDefault`：触发预算截断时默认返回 `ExitIncomplete (6)`，`stderr` 输出 `retry_hint`；带 `--allow-incomplete` 时返回 `ExitOK (0)`。

### 4.3 对抗性与安全边缘测试（`TestCLIV2_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `stale_version_link_review_returns_exit_conflict` | `link review --expected-version 1` 发给已升级至 `v2` 的链接 | 返回 `ExitConflict (5)`（`STALE_LINK_VERSION`） |
| `bot_governance_refused_across_all_v2_cli` | `AGENT` 调用 `space visibility`/`imports`、`link review`/`revoke`、`entity move` | 全部返回 `ExitAuth (3)`（`GOVERNANCE_HUMAN_ONLY`） |
| `link_id_path_traversal_escaped` | `erya link revoke "../../spaces/mode" --reason x` | 经 `url.PathEscape` 转义不误路由 |
| `vault_fence_eval_and_preview_zero_leak_cli` | 无权 `user:bob` 用 `erya eval --mode ROOTS --root <vault-ent>` 与 `erya entity preview` | 返回 `ExitNotFound (4)`，`stdout`/`stderr` 绝不含 `/vault` 或机密实体名 |
| `non_owner_mutate_against_v2_server_queued_for_review` | 连接默认 `erya server --in-memory`，非 Owner 执行 `erya space mutate` | 服务端强制走 PR 返回 `QUEUED_FOR_REVIEW`（不可绕过） |

---

## 5. 验收门禁

1. `CGO_ENABLED=0 go build ./cmd/erya` 零报错；
2. `go run ./scripts/check-go-quality.go` 全量通过。
