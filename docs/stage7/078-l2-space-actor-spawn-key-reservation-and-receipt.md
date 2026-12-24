# 切片 078：L2 `SpaceActor` 业务键预留、触发幂等回执与单 Actor 定序

> **所属阶段**：Stage 7 · Wave E（L2 并发去重与回执内核 · `SPAWN-03`）  
> **前置依赖**：切片 `058`、`077`  
> **工作量预算**：`C=3, B=2, L=1 (space/domain/logic.go 894 LOC，单 Actor 不改 TLA+), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

仅在单个 Actor（`SpaceActor`）的单线程状态转换内冻结自动建单的两类并发唯一性约束（落实复审 §6.4，严格遵守 `slice-sizing` §4.1 单 Actor 原则）：
1. **两类唯一性约束同时成立**：
   - **活跃实例唯一业务键**：`(stable_space_id, process_def_id, normalized_business_key)` -> 任意时刻同一空间包内同业务键只允许存在**至多一个**活跃实例或创建预留（`RESERVED` / `ACTIVE`）；并发录入的两条不同事件（如两名业务员同时报带看 301）后到者命中预留时复用既有决定，绝不产生双实例；
   - **事件触发幂等回执**：`(process_def_id, spawn_rule_id, trigger_event_id)` -> 即使已创建的 `P1` 后续终止，三个月前的旧事件重试仍命中既有回执而绝不创建 `P2`；真正的新事件 ID 在 `P1` 终止后可合法开启新一轮 `P2`。
2. **单次状态转换内的原子意图落账**：
   - 新增 `ReserveProcessSpawn` / `MarkProcessSpawnActivated` / `ReleaseFailedSpawnReservation` 纯状态机命令；
   - `ReserveProcessSpawn` 在单次 `SpaceActor` 转换内完成最终查重、持久化创建意图（含确定性 `operation_id`、`reserved_instance_id`、冻结 `manifest_digest`、触发事件与支持证据根）、写入触发回执，并在激活前标记实例为 `PENDING_ACTIVATION`（对外不可见）。

**严禁触碰**：`internal/actor/catalog/*`、`contracts/actors/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/actor/space/domain/logic.go` | 接入 `ReserveProcessSpawn`、`MarkProcessSpawnActivated` 与双唯一索引持久化状态（存量 894 LOC）。 |
| `internal/actor/space/domain/spawn_reservation.go` | 新增文件：活跃业务键索引、事件触发回执表与确定性 `operation_id` 幂等状态机。 |
| `internal/actor/space/domain/spawn_reservation_test.go` | 新增文件：并发双事件去重、终止后旧事件重试不建 P2 与新事件开新轮测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `two_concurrent_events_same_business_key_produce_single_reservation`：事件 `E1` 与 `E2` 命中同一 `(space, def, customer+property)` -> `E1` 预留 `P1`，`E2` 复用 `P1` 决定，零双实例。
2. `after_p1_terminates_old_event_retry_noop_while_new_event_spawns_p2`：`P1` 终态后重投 `E1` 命中回执零副作用；新事件 `E3` 合法预留并开启 `P2`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `pending_activation_reservation_hidden_from_active_queries`：未调用 `MarkProcessSpawnActivated` 前，对外正式活跃实例列表不可见，但对同键并发查重可见。

### 3.3 对抗性与边界测试（`TestSpaceActorSpawn_Adversarial`）
- **重复回放与乱序激活**：以相同 `operation_id` 重复激活保持严格幂等，非法越权状态迁移被拒绝。

---

## 4. 验收门禁

1. `go test -race ./internal/actor/space/...` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
