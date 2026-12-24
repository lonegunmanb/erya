# 切片 081：触发事件撤回/更正影响隔离与双时态只读回放零副作用

> **所属阶段**：Stage 7 · Wave E（撤回更正与无副作用回放 · `SPAWN-06`）  
> **前置依赖**：切片 `056`、`078`、`080`  
> **工作量预算**：`C=3, B=2, L=0 (replay.go 93 LOC + 纯新增 spawn_reconcile.go), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

解决“带看 301 更正为 302 后如何既不丢失经理后续人工报价、又不误导继续显示 301 已带看”的核心反例（落实复审 §6.3 & §6.4）：
1. **三态分离模型（历史 vs 当前依据有效性 vs 业务状态）**：
   - **不可变创建历史（`SpawnRecord`）**：永久记录触发事件、创建规则 ID、冻结 `SemanticManifest` 摘要、角色绑定来源与支持证据根，供任意时间点审计回溯“当时为何建单”；
   - **创建依据当前有效性（`SpawnBasisStatus`）**：当触发事件被撤回（`WITHDRAWN`）、反驳（`REFUTED`/`CONTESTED`）或房号由 301 更正为 302 时，**绝不物理删除 `P1` 及其上独立的人工记录（报价、议价、批注）**，而是重算受影响的归属与迁移；若 `P1` 已无其他独立支持依据，将其 `SpawnBasisStatus` 标记为 `NEEDS_VERIFICATION`（待核实）并暂停依赖该依据的后续自动推进；
   - **当前业务状态**：在 301->302 更正场景下，`P1` 不再显示“301 已带看”，同时完整保留经理报价和议价上下文。
2. **双时态历史回放严格只读（零建单副作用）**：
   - 明确约束 `internal/domain/replay.go`：历史回放（含 `effective_at` / `known_at` 任意切面）只重建解释链、依据状态与业务状态，**严禁重新执行任何自动建单副作用**。

**严禁触碰**：`internal/actor/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/spawn_reconcile.go` | 新增文件：三态分离（`SpawnRecord`、`SpawnBasisStatus`、`ReconcileSpawnOnEventChange`）与暂停推进门禁。 |
| `internal/domain/replay.go` | 接入 `SpawnRecord` 历史解释输出并强制只读零建单副作用断言（存量 93 LOC）。 |
| `internal/domain/spawn_reconcile_test.go` | 新增文件：301->302 更正保留报价、撤回挂起与双时态只读回放测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `correcting_unit_301_to_302_preserves_manual_quotes_and_recomputes_viewing_state`：301 建单 `P1` 后经理补录报价/议价 -> 小刘更正为 302 -> `P1` 身份与报价完整保留，带看状态重算取消“301 已带看”，`SpawnBasisStatus` 标为 `NEEDS_VERIFICATION` 并暂停自动推进。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `historical_replay_explains_original_spawn_with_zero_side_effects`：按 `known_at` 更正前回看可完整解释当时为何建立 `P1`，且回放过程不触发任何新实例创建。

### 3.3 对抗性与边界测试（`TestSpawnReconcile_Adversarial`）
- **独立依据兜底**：若 `P1` 除被撤回的初始带看外，已有另一条独立 `SUPPORTED` 预约/签约依据，则不错误暂停 `P1`。

---

## 4. 验收门禁

1. `go test -race ./internal/domain/... -run "TestSpawnReconcile|TestReplay"` 全绿；
2. `go run ./tools/hookspurity` 与 `go run ./scripts/check-go-quality.go` 全绿。
