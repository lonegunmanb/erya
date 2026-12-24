# 切片 056：L1 双时态回放（`effective_at` / `known_at`）与完整覆盖证明（`CoverageProof`）

> **所属阶段**：Stage 7 · Wave A（本体与过程建模领域核）  
> **前置依赖**：切片 `055`  
> **工作量预算**：`C=3, B=2, L=0 (replay.go 93 LOC), S=3, G=0 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

在 `internal/domain` 实现过程状态回放的双时态过滤、乱序收敛与完整否定/缺失判断覆盖证明（所有时间截断点由调用方显式传入，零 `time.Now()`）：
1. **双时态过滤与时间语义区分**：
   - 先按知识截止点 `known_at`、业务有效时间 `effective_at` 与权限裁剪筛选事实，再聚合正反证据（2020 在职与 2024 离职互不冲突；仅有效区间重叠处的正反支持才构成 `CONTESTED`）；窗口查询自动带入窗口前已生效且仍有效的状态；
   - 区分“持续区间 `[start, end]`”与“时间不确定区间 `[earliest, latest]`”；两条事件无法确立业务先后时严禁以到达顺序替代，并支持多个带证据的候选发生时间。
2. **可验证快照回放与撤回级联**：
   - 基于单空间 `AsOfSeq` 与首版已保存的跨目录 `VerifiedSnapshot`（记录版本向量与时间映射）按原 `SemanticManifest` 执行确定性状态回放；无法一致定位跨目录时刻时显式返回 `SNAPSHOT_UNLOCATABLE`；
   - 撤回唯一支持依据（如次日更正 301 房号）仅撤销当前迁移效力并重算后续状态，**绝不伪造“客户从未看过房”的反证**，且按昨日 `known_at` 回放仍可复现昨日为何显示“已带看”。
3. **完整缺失覆盖证明（`CoverageProof`）**：扩展 `055` 的最小 `InputCoverage`，落地 `CoverageProof{WindowClosed, SourceWatermarks, PermissionsComplete, NotTruncated}` 并提供 `.ToInputCoverage()` 映射；任一条件不满足返回 `PENDING_OBSERVATION` 或 `INSUFFICIENT_COVERAGE`，满足时仅断言“约定数据源内未见记录”。

   - **多候选 `effective_at` 回放溯源**：双时态回放统一从带依据 `Claim` 集合按 `known_at` 切面重算事件当时的有效 `effective_at`，严禁依赖 `EntityMeta` 单值字段覆盖。

**严禁触碰**：`internal/actor/*`、`internal/server/*`、`internal/collab/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/bitemporal.go` | 新增文件：双时态区间/不确定性比较、先筛后聚过滤器与完整 `CoverageProof` 裁决。 |
| `internal/domain/process_replay.go` | 新增文件：按 `SemanticManifest` 与 `(effective_at, known_at)` 执行确定性回放与因果链解释。 |
| `internal/domain/replay.go` | 补充双时态快照元数据字段（存量 93 LOC）。 |
| `internal/domain/bitemporal_test.go` | 新增文件：三时刻回放表、乱序收敛与 `TestBitemporal_Adversarial` 对抗测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `single_business_time_three_knowledge_answers`（`CE-13`）：复现设计稿第 5 节表——问 24 日 14:35 状态，截至 14:35 为 `pending_viewing`、截至 14:40 为 `viewed`、25 日撤回误写房号后撤销 301 迁移且昨日快照仍可解释。
2. `non_overlapping_effective_intervals_no_false_contest`：2020 在职与 2024 离职共存不触发 `CONTESTED`。
3. `coverage_proof_72h_no_followup`：窗口未结束、CRM 水位线滞后或查询截断时均拒绝断言“未跟进”，四项齐备时返回带来源范围的未见记录结论。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `unorderable_events_reject_arrival_order_fallback`：两条时间不确定区间重叠的事件返回排序歧义，绝不按写入顺序强行定序。
2. `unlocatable_cross_space_snapshot_returns_explicit_error`：缺少可验证跨目录快照时明确报错。

### 3.3 对抗性与边界测试（`TestBitemporal_Adversarial`）
- **到达顺序全排列不变性（`CE-13`）**：对预约、带看、更正撤回的全部 6 种到达顺序运行回放，同一 `known_at` 下最终状态与依据链 100% 一致；
- **权限收紧不伪造撤回**：查询者失去证据读权限时返回裁剪/覆盖不足，绝不标记 `WITHDRAWN`。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿（含 `hookspurity` 确认零 `time.Now()`）。
