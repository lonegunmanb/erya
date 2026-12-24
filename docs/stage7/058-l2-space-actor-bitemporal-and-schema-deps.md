# 切片 058：L2 `SpaceActor` 双时态元数据持久化与 `QuerySchemaDependencies` 有界分页

> **所属阶段**：Stage 7 · Wave A（L2 单 Actor 扩展）  
> **前置依赖**：切片 `056`  
> **工作量预算**：`C=2, B=2, L=1 (space/domain/logic.go 894 LOC), S=2, G=0 => SWU=7`（S，上限 `<=12`；严格单 Actor；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

严格遵循 `slice-sizing` §4.1 单 Actor 拆分纪律，本片仅扩展 `SpaceActor(space_path)`，保持既有单态控制契约与 L2 TLA+ 零改动：
1. **双时态元数据持久化**：在观测与声明入账中持久化显式 `EffectiveInterval`（区分持续区间与时间不确定区间）与 `KnownAt` 时间戳字段（全部由入参显式传入，零墙钟 `time.Now()`）。
2. **`QuerySchemaDependencies` 有界分页只读查询**：专供读侧两阶段协调器按目标 `entity_ids` 精准拉取 `instance_of`、`subtype_of`、`process_bind` 事实，严格按 `Limit`/`Cursor` 分页并返回精确 `RowsRead` 成本计数，严禁全表扫描或返回无关业务实体。

**严禁触碰**：`internal/actor/catalog/*`、`EventJournalActor`、`contracts/actors/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/actor/space/domain/logic.go` | 持久化双时态字段与 `QuerySchemaDependencies` 有界分页查询（存量 894 LOC）。 |
| `internal/actor/space/types.go` | 新增 `QuerySchemaDepsReq/Resp` 与双时态字段。 |
| `internal/actor/space/domain/bitemporal_logic_test.go` | 新增文件：基于 `MemHarness` 的双时态持久化、分页成本与对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `space_persists_effective_interval_and_known_at`：入账持续区间与不确定区间声明后重启恢复，字段逐位保真。
2. `space_bounded_schema_dep_query_returns_exact_targets`：空间内含 5,000 个同类实体时，`QuerySchemaDependencies(["person:zhang"])` 仅读取并返回目标实体的类型依赖，返回精确 `RowsRead`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `schema_dep_query_exceeding_limit_returns_cursor_and_truncated`：超限分页返回续传游标与截断标志。

### 3.3 对抗性与边界测试（`TestSpaceBitemporal_Adversarial`）
- **零反向扫描**：请求 `entity_ids=["type:person"]` 时绝不反向枚举所有指向 `type:person` 的 `instance_of` 实例；
- **纯度与 TLA+ 零回归**：`hookspurity` 与既有 L2 `proofs.lock.json` 零破坏。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿。
