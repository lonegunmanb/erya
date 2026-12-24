# 切片 062：L3-2 `erya` CLI 过程校验、回放、升级差分与离线 Front Matter 强绑定

> **所属阶段**：Stage 7 · Wave B（CLI 1:1 四端对齐）  
> **前置依赖**：切片 `061`  
> **工作量预算**：`C=3, B=2, L=1 (wiki_cmd.go 294 + entity_cmd.go 218 + client.go 413 = 925 LOC), S=2, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

严格遵守 `AGENTS.md` 四端一致性原则，在 `cmd/erya` 唯一二进制中补齐 Wave B 全部新能力的 CLI 命令，并落地离线 Markdown 交换的 Front Matter 强绑定护栏：
1. **过程校验、回放与升级差分命令**：
   - `erya wiki validate <entity_id> --file <path>`：调用 `/api/v1/wiki/{id}/validate` 输出四轴静态防呆诊断；
   - `erya process replay <instance_id> --effective-at <rfc3339> --known-at <rfc3339> [--snapshot <id>] [--dimension <dim>]`：调用 `/api/v1/processes/{id}/replay`；
   - `erya process diff <instance_id> --target-version <ver> [--effective-at ...] [--known-at ...]`：调用 `/api/v1/processes/{id}/diff-upgrade` 输出新旧清单与回放差异；
   - `erya entity create --kind <entity|type|event|process_definition|process_instance>`：支持显式 `ObjectKind`。
2. **离线导出/导入 Front Matter 强绑定（落实第 3 节与 `CE-09`）**：
   - `erya wiki export <entity_id>` 输出携带 `id`、`kind`、`base_revision` 的 YAML Front Matter；
   - `erya wiki import <entity_id> --file <path>` 严格核对 Front Matter 的 `id`/`kind`/`base_revision` 与目标参数一致；任何不一致立即中止并退出非零退出码（严禁通过篡改离线文件 ID 写穿另一词条）；复制为新词条必须显式传 `--as-new`。

**严禁触碰**：`internal/domain/*`、`internal/actor/*`、`internal/server/*`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/cli/process_cmd.go` | 新增文件：`erya process replay` 与 `erya process diff` CLI 命令。 |
| `internal/cli/wiki_cmd.go` | 新增 `validate` / `export` / `import`（Front Matter 强绑定核对）（存量 294 LOC）。 |
| `internal/cli/entity_cmd.go` | `entity create` 增加 `--kind` 参数支持（存量 218 LOC）。 |
| `internal/cli/client.go` | 补充 `/replay`、`/diff-upgrade` 与 `/validate` HTTP 客户端方法（存量 413 LOC）。 |
| `internal/cli/process_cmd_test.go` | 新增文件：主流程、退出码映射与 `TestProcessCLI_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `cli_wiki_export_edit_and_import_roundtrip`：导出词条 -> 离线改日文标题与原语顺序 -> 校验通过 -> 导入成功。
2. `cli_process_replay_and_diff_json_output`：验证 `--effective-at`/`--known-at`/`--target-version` 透传与洁净 JSON 输出。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `cli_import_mismatched_frontmatter_id_aborts`（`CE-09`）：篡改导出文件 Front Matter 的 `id` 或 `kind` 后执行 `import` -> 双层拒绝，不产生写入。
2. `cli_validate_syntax_error_exits_nonzero`：存在四轴错误时输出结构化行列诊断并返回非零退出码。

### 3.3 对抗性与边界测试（`TestProcessCLI_Adversarial`）
- **覆盖不足退出码**：回放返回预算截断或覆盖不足时以非零退出码警示；
- **`stdout` 洁净**：`--json` 模式下 `stdout` 严格为单对象 JSON，诊断与提示走 `stderr`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
