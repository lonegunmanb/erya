# 切片 093：`erya overlay` CLI 全套命令与流式分块批量导入

> **所属阶段**：Stage 8 · Wave C（L3-2 CLI 对齐与工程化批导工具）  
> **前置依赖**：切片 `089`、`090`、`091`  
> **工作量预算**：`C=4, B=2, L=1 (root.go 335 + eval_cmd.go 228 + space_cmd.go 488 = 1051 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/cli` 新增独立文件 `overlay_cmd.go` 与 `overlay_import_cmd.go`（零侵入 `client.go`），在 `root.go` 注册 `newOverlayCmd(rt)`（接收 `*Runtime`），提供面向人类工程师与自动化脚本的 `erya overlay` 完整子命令树及千级数据流式分块批导：

1. **完整命令树（统一支持全局 `--json`、持久化 `--delegation-token` 透传 `X-Erya-Delegation-Token` 与精确退出码）**：
   - `erya overlay create --space <path> --title <title> [--desc-file <md> | --desc <text>]`
   - `erya overlay list [--space <path>] [--status <status>]`
   - `erya overlay show <overlay-id>`
   - `erya overlay describe <overlay-id> --expected-version <v> [--desc-file <md> | --desc <text>]`
   - `erya overlay checkpoint <overlay-id> --expected-rev <cur-rev> [--summary "..."]`（强制 `--expected-rev`，缺失返回 `ExitUsage`）
   - `erya overlay discard-working <overlay-id>`
   - `erya overlay revisions <overlay-id>` / `erya overlay diff <overlay-id> --from <vA> --to <vB>`
   - `erya overlay rollback <overlay-id> --to <target-rev> --expected-rev <cur-rev> [--summary "..."]`（强制 `--expected-rev`）
   - `erya overlay eval <overlay-id> [--rev <v>] [--include-working] [--max-created-facts <n>]`
   - `erya overlay graph-diff <overlay-id> [--rev <v>] [--include-working] [--center-entity <id>] [--diff-only=true] [--max-nodes 200]`
   - `erya overlay entity <overlay-id> <entity-id> [--rev <v>] [--include-working]`（对应 `090` 单实体叠加读取）
   - `erya overlay submit <overlay-id>`
   - `erya overlay apply <overlay-id> --expected-rev <v> [--operation-id <id>] [--summary "..."]`（强制 `--expected-rev`）
   - `erya overlay discard <overlay-id>`
   - `erya overlay comment list <overlay-id>` / `erya overlay comment add <overlay-id> --body "..." [--anchor "..."] [--reply-to <cid>]` / `erya overlay comment resolve <overlay-id> <comment-id> [--resolved=true]`

2. **流式分块批量导入（`overlay_import_cmd.go`）**：
   - `erya overlay import <overlay-id> --file <items.ndjson|-> [--batch-size 200] [--stage-only] [--checkpoint --summary "..."] [--expected-rev <cur-rev>]`：
     - 支持 `--file -` 从 `stdin` 流式读取 NDJSON/JSONL（扩容 `bufio.Scanner` buffer 支持超 64KB 长 Wiki Markdown 行），本地强校验 `1 <= --batch-size <= 1000`（对齐 `089` 的 `maxOverlayBatchItems`）；
     - 强校验参数组合：`--checkpoint` 必须配合 `--stage-only` 使用；当 `--stage-only=false` 或 `--checkpoint=true` 时强制要求 `--expected-rev`（缺失返回 `ExitUsage`）；
     - 多批 `--stage-only=false` 自动按前一批次返回的 `current_rev` 递增后续批次的 `expected_overlay_rev`（防止第 2 批报 `409 STALE_OVERLAY_REVISION`）；
     - 任一批次失败立即中止并打印已灌入批次进度：若为 `--stage-only` 提示用 `erya overlay discard-working <id>` 清理未提交暂存（而非 `discard` 销毁整张描图）。

3. **无截断 `409` 结构化错误输出（绕过 `client.go` 256 字节截断）**：
   - 对于 `apply`、`rollback`、`checkpoint`、`import` 返回的 `409 OVERLAY_CONFLICT` / `409 STALE_OVERLAY_REVISION` / `409 OVERLAY_HAS_UNCOMMITTED_WORKING`，通过包内 `client.doRawWithHeaders` 读取完整响应体：在 `--json` 模式下将未截断的完整 JSON 错误/冲突详情写入 `stdout`（对齐 `eval_cmd.go:137`），并返回 `&CLIError{Code: ExitConflict, ...}` 非零退出码。

4. **旧 `--case` 废弃引导与存量测试同步**：
   - 在 `internal/cli/eval_cmd.go` 与 `internal/cli/space_cmd.go` 标记 `--case` 为 `MarkDeprecated("use 'erya overlay' instead")`；
   - 同步更新 `internal/cli/v2_cli_test.go` 的 `TestCLIV2_EvalBudgetWireAndDelegatedOutput`（断言 `res.stderr` 包含废弃提示且 `res.stdout` 保持干净合法 JSON）。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/collab/*`、`internal/server/*`、`internal/cli/client.go`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/overlay_cmd.go` | 新增文件：`erya overlay` CRUD/生命周期/只读叠影/留言子命令树与无截断 `409` 输出。 |
| `internal/cli/overlay_import_cmd.go` | 新增文件：`erya overlay import` NDJSON/stdin 流式分块导入器、版本递进与进度提示。 |
| `internal/cli/root.go` | 注册 `newOverlayCmd(rt)` 根子命令（存量 335 LOC）。 |
| `internal/cli/eval_cmd.go` | 为 `--case` 标志添加 `MarkDeprecated` 提示（存量 228 LOC）。 |
| `internal/cli/space_cmd.go` | 为 `--case` 标志添加 `MarkDeprecated` 提示（存量 488 LOC）。 |
| `internal/cli/v2_cli_test.go` | 同步更新 `TestCLIV2_EvalBudgetWireAndDelegatedOutput` 断言 `--case` 废弃提示与干净 JSON 输出。 |
| `internal/cli/overlay_cmd_test.go` | 新增文件：基于 `SetArgs`/`SetOut`/`httptest` 的全命令测试与 `TestOverlayCLI_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `cli_streaming_import_stage_only_and_auto_advance_rev`：550 行 NDJSON（含 `--file -` stdin 路径）按 `--batch-size 200 --stage-only --checkpoint --expected-rev 0` 发出 3 次 `items:batch (stage_only=true)` + 1 次 `checkpoint`；另测 `--stage-only=false --expected-rev 0` 连续 3 批自动递进 `expected_overlay_rev`（`0 -> 1 -> 2`）。
2. `cli_full_lifecycle_including_entity_graph_diff_comments_and_delegation`：端到端走通 `create`、`describe`、`comment add/resolve <comment-id>`、`entity`、`graph-diff`、`eval`、`rollback`、`apply` 与 `--delegation-token` 请求头透传。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cli_apply_conflict_outputs_untruncated_json_and_exit_conflict`：返回含 >500 字节 `conflicts[]` 的 `409 OVERLAY_CONFLICT` 与 `409 STALE_OVERLAY_REVISION` 时，`--json` 下 `stdout` 输出完整未截断 JSON 且退出码为 `ExitConflict`。
2. `cli_import_malformed_ndjson_and_space_case_deprecation`：NDJSON 第 3 行非法在本地解析阶段即中止；验证 `space query --case` 输出废弃提示。

### 3.3 对抗性与边界测试（`TestOverlayCLI_Adversarial`）
- **空文件、超 64KB 长行与 `--batch-size > 1000`**：空输入与 `--batch-size 1001` 本地拒绝（`ExitUsage`）；>64KB 长 Wiki Markdown 行正常流式读取不截断；
- **缺失 `--expected-rev` 与非法组合拦截**：`apply`、`rollback`、`checkpoint`、`import --stage-only=false` 缺 `--expected-rev` 及 `--checkpoint` 不配 `--stage-only` 全部本地 `ExitUsage` 拦截；
- **中途失败 `discard-working` 提示**：`--stage-only` 第 2 批服务端报错时，输出进度并提示 `erya overlay discard-working`（而非 `discard`）。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
