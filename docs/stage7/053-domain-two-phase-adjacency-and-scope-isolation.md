# 切片 053：L1 写读两阶段邻接与范围隔离（防超级枢纽 2-hop 扇出爆炸）

> **所属阶段**：Stage 7 · Wave A（本体与过程建模领域核）  
> **前置依赖**：切片 `052`  
> **工作量预算**：`C=2, B=2, L=3 (adjacency.go 692 + scope_collector.go 2411 = 3103 LOC), S=2, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

独立攻克写侧邻接索引与读侧范围收集器的类型隔离（落实第 9.2 节与第 10.5 节 P1，为 `CE-14` 奠定纯内存领域基础）：
1. **写侧邻接隔离（`adjacency.go`）**：在 `addClaimAdjacency`（`208–237`）中识别并跳过 schema/type/process 绑定边（`instance_of`、`subtype_of`、`process_bind`），严禁将类型节点建为 `ROOTS` 双向业务邻接超级枢纽。
2. **读侧两阶段收集契约（`scope_collector.go`）**：
   - 扩展 `BoundedGraphReader` SPI 新增 `LoadSchemaDependencies(entityIDs)`；
   - 第一阶段严格沿有效业务边收集实体；第二阶段仅针对已入选实体按需加载其指向的类型、父类型与过程定义，单独计量 `SchemaRowsRead` 并计入总 `EvalBudget`，**严禁将加载到的类型目标加入业务 BFS 队列再次扩散**。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/collab/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/adjacency.go` | 隔离 `instance_of`/`subtype_of`/`process_bind` 不生成业务邻接边（存量 692 LOC）。 |
| `internal/domain/scope_collector.go` | 扩展 `BoundedGraphReader` 与两阶段按需依赖加载、预算计量（存量 2411 LOC）。 |
| `internal/domain/two_phase_scope_test.go` | 新增文件：大批量同类实体防扇出、预算截断与 `TestTwoPhaseScope_Adversarial` 对抗测试。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `two_phase_scope_loads_types_without_bfs_fanout`（`CE-14` 领域层验证）：1 个目标实体 + 10,000 个同类型 `Person`，从单人出发 `ROOTS` 2 跳成功加载 `type:person` 与父类型，且零触碰其余 9,999 个 `Person`。
2. `business_edges_unaffected_by_schema_isolation`：普通业务关系 2 跳遍历行为与 Stage 6 `CE-01` 完全等价。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `schema_dep_budget_exceeded_marks_truncated_unpublishable`：第二阶段加载类型依赖触达 `MaxRecords` 时正确置位 `Truncated` 与 `Publishable=false`。

### 3.3 对抗性与边界测试（`TestTwoPhaseScope_Adversarial`）
- **禁止类型节点反向扩散**：即使显式将 `type:person` 放在导入空间内，也绝不沿 `instance_of` 反向拉入其他实例；
- **权限与导入边界**：未导入或无权读取的父类型按包可见性静默裁剪。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
