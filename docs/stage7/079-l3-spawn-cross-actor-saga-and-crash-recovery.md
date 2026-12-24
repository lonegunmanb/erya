# 切片 079：L3 跨 Actor 自动建单分步协调（Saga）与崩溃意图恢复

> **所属阶段**：Stage 7 · Wave E（跨 Actor 确定性提交与恢复 · `SPAWN-04`）  
> **前置依赖**：切片 `060`、`078`  
> **工作量预算**：`C=3, B=2, L=1 (wiki_sync.go 1124 LOC + 纯新增 spawn_saga.go), S=3, G=0 => SWU=9`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

对齐仓库既有的跨 Actor 分步提交模型（`docs/stage6/041-webui-wiki-rest-saga-and-cli.md`），用持久化创建意图与确定性操作 ID 替代不可实现的跨 Actor 单事务假设（落实复审 §6.4）：
1. **四步确定性提交协议**：
   - **Step 1（意图落账与预留）**：在归属 `SpaceActor` 单次状态转换内落账事件与 `ReserveProcessSpawn`（生成确定性 `operation_id` 与 `reserved_instance_id`，状态 `PENDING_ACTIVATION`）；
   - **Step 2（目录对象注册）**：携带确定性 `operation_id` 向 `SpaceCatalogActor` 幂等注册 `ObjectKind: "process_instance"` 与冻结 `SemanticManifest`；
   - **Step 3（Wiki 正文与绑定写入）**：以确定性幂等键写入初始 `process_instance` Wiki 文档（含 `[[process_bind:...]]` 与只读 `spawned_by_event_id` 溯源元数据）；
   - **Step 4（原子激活与首次迁移评估）**：调用 `SpaceActor.MarkProcessSpawnActivated` 使实例对外可见，并单独触发一次首次迁移求值（绝不无条件推进）。
2. **崩溃恢复与未激活不可见保证**：
   - 新增启动/周期意图恢复器 `RecoverPendingSpawns`：在 Step 1/2/3 任意点模拟进程崩溃后重启，均能从 `SpaceActor` 持久化意图按确定性 `operation_id` 幂等续跑完成激活，零重复注册、零僵尸半成品对外暴露。

**严禁触碰**：`internal/actor/*`、`contracts/actors/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/spawn_saga.go` | 新增文件：四步确定性跨 Actor 建单编排器与崩溃意图恢复器 `RecoverPendingSpawns`。 |
| `internal/server/wiki_sync.go` | 在事件发布完成后接入 `spawn_saga` 候选评估与分步激活（存量 1124 LOC）。 |
| `internal/server/spawn_saga_test.go` | 新增文件：故障注入（Step 1/2/3 崩溃）、重试幂等与未激活对外不可见测试矩阵。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `completes_four_step_spawn_saga_and_evaluates_first_transition_separately`：事件发布 → 预留 → 目录注册 → Wiki 写入 → 激活对外可见 → 单独求值首次迁移全链路通过。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `crash_before_and_after_catalog_register_recovers_idempotently`：分别在目录注册前、目录注册后、Wiki 写入后注入故障崩溃，重启执行 `RecoverPendingSpawns` 后只激活唯一实例，零重复对象。

### 3.3 对抗性与边界测试（`TestSpawnSaga_Adversarial`）
- **半成品不可见门禁**：Step 2 完成但 Step 4 未激活期间，列表查询与图谱查询均不可见该未激活实例。

---

## 4. 验收门禁

1. `go test -race ./internal/server/... -run TestSpawnSaga` 全绿；
2. `go run ./scripts/check-go-quality.go` 全绿。
