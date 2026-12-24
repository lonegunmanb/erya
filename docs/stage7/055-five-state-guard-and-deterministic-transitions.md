# 切片 055：L1 五态裁决投影、四值确定性迁移求值与 16 组合竞争消歧

> **所属阶段**：Stage 7 · Wave A（本体与过程建模领域核）  
> **前置依赖**：切片 `054`  
> **工作量预算**：`C=3, B=2, L=1 (evaluator.go 891 LOC), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

打通五态认知账本与确定性状态机迁移之间的严格语义边界（落实第 10.1、10.3 节 P0 契约与外置 Mangle 保守判定），并在本片冻结最小 `InputCoverage` 值类型以消除与 `056` 的前置依赖倒置：
1. **五态裁决投影进守卫（堵住 `evaluator.go:175-183` 穿透漏洞）**：守卫求值绝不直接消费原始未裁决正向原子，必须先经五态裁决仅将 `SUPPORTED` 且无反证、权限完整、未截断的事实投影为 `confirmed_*`（如 `confirmed_completed(E)` 替代二元 `completed(E,"true")` 避免元数冲突）；`CONTESTED`、`REFUTED`、`WITHDRAWN`、`UNKNOWN` 一律不得伪装成已满足。
2. **显式 `#match:` 角色对齐、最小 `InputCoverage` 与四值守卫求值（`TRUE / FALSE / UNKNOWN / CONTESTED`）**：
   - 在本片定义最小值类型 `InputCoverage{Complete bool, Reason string}`（后续 `056` 将完整 `CoverageProof` 映射至该接口）；
   - 运行时先核验事件归属（`part_of`），再按迁移显式声明的 `#match:` 角色列表对齐 `role/3`（代班带看时未列入 `#match:` 的 `salesperson` 不阻断推进）；若同一事件匹配多笔签约且无唯一归属，挂起保留候选；
   - 简单比较型守卫（枚举/布尔/一维数值区间）基于裁决后事实直接做四值求值，精确区分 `FALSE` 与 `UNKNOWN`；
   - **外置 Mangle 守卫保守判定**：Mangle 规则未推导出命中时，除非显式附带 `InputCoverage.Complete == true` 或静态互斥证明，否则一律保守归为 `UNKNOWN`（不得把闭世界未推导等同于 `FALSE`）。
3. **确定性 16 组合竞争消歧与去重投影**：同一 `(instance, dimension, from, event)` 下，仅当唯一目标迁移为 `TRUE` 且其余所有竞争分支均明确为 `FALSE`（或静态证明互斥）时才自动推进（含无条件迁移参与竞争）；“一 `TRUE` + 一 `UNKNOWN`/`CONTESTED`”的 4 种组合全部挂起保留候选；生成带稳定去重键 `(instance, def_ver, dimension, rule, event, prev_state_id)` 的 `TransitionProjection`。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/collab/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/evaluator.go` | 导出经五态裁决后的安全事实快照投影接口（存量 891 LOC）。 |
| `internal/domain/process_eval.go` | 新增文件：最小 `InputCoverage`、`#match:` 校验、四值守卫求值、16 组合裁决与 `TransitionProjection` 去重生成。 |
| `internal/domain/process_eval_test.go` | 新增文件：16 组合穷举表、代班带看、争议拦截与 `TestProcessEval_Adversarial` 对抗测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `substitute_salesperson_with_explicit_match_succeeds`（`CE-10`）：签约 `salesperson=小刘`、带看 `salesperson=小王`，`#match:customer,property` 命中且归属唯一 -> 推进至 `viewed`。
2. `transition_dedup_and_second_viewing_no_refire`：重复投递同一带看事件仅产 1 条迁移；第二次带看因前序状态已是 `viewed` 不重复触发首次带看迁移。
3. `multi_dimension_independent_progress`：同一合同的“签约”与“付款”两维度各自独立维护确定性状态。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `contested_completion_blocked_from_guard`（`CE-12`）：销售声明完成 + 客户否认完成（`CONTESTED`）-> `confirmed_completed(E)` 不生成，迁移挂起并标记争议依据。
2. `ambiguous_two_leases_without_partof_holds_candidates`：王先生同时谈两笔签约且缺少 `part_of` 归属依据 -> 保留候选，不推进任一实例。

### 3.3 对抗性与边界测试（`TestProcessEval_Adversarial`）
- **16 组合穷举验证（`CE-12`）**：对两条互斥迁移（含“无条件迁移 vs 条件迁移”）的 `{TRUE, FALSE, UNKNOWN, CONTESTED} × {TRUE, FALSE, UNKNOWN, CONTESTED}` 全部 16 种组合断言：仅 `(TRUE, FALSE)` 与 `(FALSE, TRUE)` 自动推进；`(TRUE, TRUE)` 报冲突；4 种 `TRUE` 配 `UNKNOWN`/`CONTESTED` 全部挂起；
- **外置 Mangle 未命中保守处理**：`InputCoverage.Complete == false` 时 Mangle 竞争分支未命中归 `UNKNOWN` 并阻断另一条 `TRUE` 分支误放行。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
