# 切片 061：L3 读侧两阶段防高扇出协调器与双时态回放 API

> **所属阶段**：Stage 7 · Wave B（L3-1 读侧协调与双时态回放）  
> **前置依赖**：切片 `058`、`060`  
> **工作量预算**：`C=2, B=2, L=3 (eval_coordinator.go 2822 LOC), S=2, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

独立聚焦读侧协调器改造与双时态状态回放 REST 端点（落实 10.5 P1 与 `CE-10`..`CE-14`）：
1. **读侧两阶段防高扇出隔离（`eval_coordinator.go:2211-2231`）**：
   - 第一阶段严格沿有效业务边收集实体与 Claim（跳过 `instance_of`/`subtype_of`/`process_bind`）；
   - 第二阶段调用 `SpaceActor.QuerySchemaDependencies` 按需拉取已入选实体的类型、父类型与过程定义，单独计量 `SchemaRowsRead` 并计入总 `EvalBudget`（5 秒上限与 `MaxRecords`），严禁将类型目标重新入队扩散或先全表扫描再过滤。
2. **双时态状态回放 REST 端点**：
   - `POST /api/v1/processes/{id}/replay`：接受 `{effective_at, known_at, verified_snapshot_id?, dimension?}`，加载实例绑定的不可变 `SemanticManifest`（缺依赖直接报错不可重放），经两阶段受控读取后运行 `055`/`056` 求值与回放，返回当前状态、因果证据链、`CoverageProof` 及精确成本指标 `CostMetrics`。

**严禁触碰**：`wiki_sync.go`、`internal/collab/*`、`internal/mcpserver/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/eval_coordinator.go` | 落地读侧两阶段防高扇出隔离与 `SchemaRowsRead` 成本计数（存量 2822 LOC）。 |
| `internal/server/handlers_process_replay.go` | 新增文件：`POST /api/v1/processes/{id}/replay` 处理器与路由挂载。 |
| `internal/server/process_replay_api_test.go` | 新增文件：三时刻回放、高扇出读取行数基准与 `TestProcessReplayAPI_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `replay_reproduces_three_knowledge_answers_for_1435`（`CE-13`）：经 HTTP 完整复现 24 日 14:35 截至 14:35、14:40 与 25 日更正后的三种回放答案与因果证据链。
2. `two_phase_eval_high_fanout_row_count_bounded`（`CE-14`）：在大量同类 `Person` 数据集下，从单人出发 2 跳能推导类型与父类型，断言 `CostMetrics.RowsRead` 恒定有界，零全表扫描。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `missing_historical_manifest_dependency_returns_explicit_error`：历史规则依赖缺失时明确返回不可重放错误，不静默回退最新版。
2. `unlocatable_cross_space_snapshot_returns_422`：未提供有效跨目录快照且无法一致定位时显式报错。

### 3.3 对抗性与边界测试（`TestProcessReplayAPI_Adversarial`）
- **五态争议与 16 组合挂起（`CE-12`）**：经 HTTP 验证争议完成态与竞争未知分支均挂起保留候选；
- **权限裁剪非撤回**：查询者失去证据读权限时返回裁剪/覆盖不足，绝不报 `WITHDRAWN`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
