# 切片 059：纯 `internal/collab` 扩展行内原语解析、脱敏、回填与四轴静态防呆引擎

> **所属阶段**：Stage 7 · Wave B（扩展 Markdown 原语与静态诊断）  
> **前置依赖**：Stage 6 切片 `040`（纯 `internal/collab` 底座）  
> **工作量预算**：`C=3, B=1, L=3 (grammar.go 1307 + redact.go 466 = 1773 LOC), S=3, G=0 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯 Go `internal/collab` 包中完成《评审稿》第 3、4、7、10.6 节冻结的扩展 Markdown 行内原语语法、脱敏、回填与四轴静态防呆引擎（彻底取消 `erya-hcl` / `erya-mangle` 代码围栏）：
1. **冻结扩展行内原语 EBNF 与无损回填**：
   - 在既有四原语之外新增解析与 AST 节点：`[[type_meta:...]]`、`[[prop:...]]`、`[[process_meta:...]]`、`[[process_bind:...]]`、`[[role:<name>-><type_id>|<label>]]`、`[[state:<id>(*initial|*terminal)?|<label>]]`、`[[transition:<id>(<from>-><to>)@on:<event_type_id>(#match:<r1,r2>)?(#guard:<rule_pred>)?|<label>]]`；
   - 普通代码围栏（含 `mangle`、`hcl` 展示示例）严格跳过，绝不作为可执行原语解析；
   - 补全 `backfillPrimitive`（`grammar.go:40-50`）：无需生成账本 ID 的结构声明在回填往返中原样保留字节与格式。
2. **全量敏感引用脱敏（落实 10.6 P1）**：扩展 `redact.go` 覆盖所有新原语内的 `type_id`、`process_def`、`event_type_id` 与 `#guard:<rule_pred>` 引用，确保正文、错误诊断、只读状态图数据与语义差分遵守同一可见性裁剪规则。
3. **四轴实时静态防呆引擎（`pokayoke.go`）**：
   - **轴 1 · 语法闭合**：未闭合 `[[`、非法槽位或未知标记给出精确行列与 UTF-16 偏移错误；
   - **轴 2 · 引用完整性**：未定义起止状态标记为幽灵节点引用；同名状态/迁移/角色重复定义双点定位报错；
   - **轴 3 · 拓扑完备性**：缺失或多个 `*initial`、不可达/孤立状态告警、`*terminal` 终态存在出边直接拒绝发布；
   - **轴 4 · 可证明守卫冲突**：同一 `(from, on)` 下检测无条件迁移冲突、相同守卫指向互斥目标、简单枚举重叠与一维数值区间重叠（给出具体反例值如 `100万`）；对不可静态判定的外置 Mangle 守卫显式标记 `REQUIRES_RUNTIME_DISAMBIGUATION`（绝不宣称已证明互斥）。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/cli/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/collab/grammar.go` | 扩展 EBNF 解析与 `backfillPrimitive` 全原语往返（存量 1307 LOC）。 |
| `internal/collab/redact.go` | 补齐新原语内目标 ID 与守卫谓词的权限裁剪（存量 466 LOC）。 |
| `internal/collab/pokayoke.go` | 新增文件：四轴静态防呆诊断引擎与只读状态机 IR 投影生成器。 |
| `internal/collab/testdata/stage7_grammar_corpus.json` | 新增文件：Go 与前端共享的跨层原语/防呆黄金测试语料。 |
| `internal/collab/pokayoke_test.go` | 新增文件：全原语往返、脱敏与 `TestPokaYoke_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `parse_and_backfill_all_stage7_primitives_roundtrip`：覆盖词条 A/B/C 全部新原语，解析后回填输出与原文逐字节一致，且生成确定性状态机 IR。
2. `four_axis_diagnostics_clean_on_valid_leasing_def`：合法 `process_def:leasing` 返回零错误且 `publishable == true`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `duplicate_state_and_terminal_outedge_rejected`：同名状态双点报错；`*terminal` 存在出边拒绝发布。
2. `interval_overlap_counterexample_reported`：同 `(from, on)` 下 `>=50万` 与 `>=100万` 指向互斥状态 -> 返回静态冲突并给出反例 `100万`；复杂 Mangle 守卫标记“需运行时消歧”。

### 3.3 对抗性与边界测试（`TestPokaYoke_Adversarial`）
- **代码围栏隔离**：写入 ```` ```mangle ```` 或 ```` ```hcl ```` 内的 `[[transition:...]]` 绝不进入符号表；
- **脱敏无侧信道**：受限 `type_id`/`rule_pred` 在正文、诊断消息与状态机 IR 中同步裁剪为 `[REDACTED]`；
- **顺序与语言无关性（`CE-09`）**：更换日文标题并调换原语段落顺序，语义摘要完全一致。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
