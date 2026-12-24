# 切片 077：自动建单五态允许守卫、候选消歧与执行顺序门禁

> **所属阶段**：Stage 7 · Wave E（事件自动建单领域判定 · `SPAWN-02`）  
> **前置依赖**：切片 `055`、`076`  
> **工作量预算**：`C=3, B=2, L=0 (纯新增 domain/spawn_evaluator.go), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在纯确定性领域层实现事件自动建单的严格五态判定与执行顺序（落实复审 §6.1 & §6.2）：
1. **严格五态对齐（对齐 `evaluator.go:705-720`）**：
   - 使用仓库既有五态枚举：`SUPPORTED`（仅正向依据）、`REFUTED`（仅反向依据）、`CONTESTED`（正反皆有）、`WITHDRAWN`（正反皆无但有历史支持）、`UNKNOWN`（无记录）；
   - **允许自动建单的充分必要条件**：所需事件与角色事实均为 **`SUPPORTED`**、所需范围求值完整（无权限裁剪、无预算截断、无未完成求值）、创建守卫求值为 **`TRUE`**、且无未消歧的竞争活跃实例；任意一项不满足即保留待定结果，绝不静默建单。
2. **严密执行顺序（禁止跳过查重与无条件推进）**：
   - 步骤 1：事件落账并完成证据五态裁决；
   - 步骤 2：在归属空间包内查找匹配业务键的活跃实例；
     * 若查找因权限或预算而不完整 -> **禁止判定为“没有实例”**，返回 `DEFERRED_INCOMPLETE_SCOPE`；
     * 若唯一命中 -> 复用并重验归属、角色、前序状态与迁移守卫；
     * 若命中多笔 -> 返回 `AMBIGUOUS_ACTIVE_INSTANCES` 等待人工消歧；
     * 若确认无匹配且允许自动创建 -> 步骤 3：计算创建守卫、校验必填角色无多值歧义并输出确定性 `SpawnDecision`（包含规范化业务键、角色绑定来源与目标冻结 `SemanticManifest` 摘要）；
   - 步骤 4：实例创建并激活后，**再单独判断首次迁移**（若签约定义要求预约而当前缺少预约依据，保留在初始态绝不补造预约历史，亦不无条件推进）。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/spawn_evaluator.go` | 新增文件：五态允许条件评估、查重分支判定、`NormalizedSpawnKey` 计算与首次迁移分离评估。 |
| `internal/domain/spawn_evaluator_test.go` | 新增文件：五态全组合、不完整查找、多目标歧义与缺预约不补造测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `supported_event_with_complete_scope_emits_spawn_decision_then_evaluates_first_transition`：业务员自述支持的 `SUPPORTED` 带看事件触发新建决策，新建后单独求值首次迁移；若定义要求预约且无预约依据，实例停留在初始态绝不补造预约历史。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `contested_withdrawn_refuted_or_unknown_event_never_spawns`：逐一验证 `CONTESTED`、`WITHDRAWN`、`REFUTED`、`UNKNOWN` 四态均阻止自动建单。
2. `truncated_or_redacted_lookup_forbids_assuming_no_active_instance`：查找因预算截断或权限裁剪不完整时返回 `DEFERRED_INCOMPLETE_SCOPE`，绝不误判为“无实例”而重复建单。

### 3.3 对抗性与边界测试（`TestSpawnEvaluator_Adversarial`）
- **多值角色与缺键防呆**：事件同时绑定两个未消歧 `customer` 或缺少 `property` 角色 -> 明确拒绝自动建单，不生成脏业务键。

---

## 4. 验收门禁

1. `go test -race ./internal/domain/... -run TestSpawnEvaluator` 全绿；
2. `go run ./tools/hookspurity` 与 `go run ./scripts/check-go-quality.go` 全绿。
