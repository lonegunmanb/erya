# 切片 082：L3 `ProcessSpawn` 独立 TLA+ 形式化建模与并发/崩溃反例验证

> **所属阶段**：Stage 7 · Wave E（L3 自动建单独立形式化验证 · `SPAWN-07`）  
> **前置依赖**：切片 `066`、`079`、`081`  
> **工作量预算**：`C=2, B=1, L=0 (纯新增 verification/tla/processspawn/，复用 066 的 discoverStandaloneTLA), S=3, G=2 => SWU=8`（S，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

参照 `066` 的 L2/L3 形式化验证严格隔离架构，为事件自动建单状态机建立独立的 L3 TLA+ 模型并通过 TLC 穷举验证（零修改 `contracts/actors/*` 与 `tools/specgen/*`）：
1. **独立 L3 `ProcessSpawn` TLA+ 规约**：
   - 在 `verification/tla/processspawn/ProcessSpawn.tla` 与 `ProcessSpawn.cfg` 建模：多事件并发到达、业务键预留（`RESERVED` -> `ACTIVE` -> `TERMINATED`）、事件触发回执表、Step 1/2/3 任意点崩溃重启恢复、严格模式标记、撤回/更正后依据失效与只读回放；
   - 自动被 `066` 扩展的 `scripts/verify-tla.go`（`discoverStandaloneTLA`）发现并纳入 CI 门禁。
2. **四大核心安全不变式（TLC 穷举验证）**：
   - `InvUniqueActiveInstancePerKey`：任意可达状态下，同一 `(space, def, business_key)` 至多存在 1 个活跃或预留实例；
   - `InvOldEventRetryNoRespawn`：实例终态后，已记录回执的旧事件任意次重试绝不创建第二个实例；
   - `InvUnactivatedNeverVisible`：未完成跨 Actor 激活的预留实例绝不出现在对外可见集合；
   - `InvStrictAndReplayZeroSpawn`：严格模式事件与历史回放操作绝不产生任何新预留或实例。

**严禁触碰**：`contracts/actors/*`、`tools/specgen/*`、`internal/actor/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `verification/tla/processspawn/ProcessSpawn.tla` | 新增文件：L3 自动建单并发预留、崩溃恢复、回执幂等与更正撤回 TLA+ 模型。 |
| `verification/tla/processspawn/ProcessSpawn.cfg` | 新增文件：TLC 有界模型检验配置与四大安全不变式断言。 |
| `internal/server/spawn_tla_conformance_test.go` | 新增文件：Go 并发/故障注入实现与 TLA+ 状态转移一致性的对抗测试。 |

---

## 3. 绵密测试矩阵（TLC + Go 红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `tlc_verifies_process_spawn_invariants_zero_violations`：`go run ./scripts/verify-tla.go` 自动发现并运行 `ProcessSpawn.tla`，零违背通过全部 4 条安全不变式。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `mutation_test_dropping_receipt_check_caught_by_tlc`：人为注释回执检查时 TLC 立即给出“旧事件重试建出 P2”的最小反例轨迹。

### 3.3 对抗性与边界测试（`TestSpawnTLAConformance_Adversarial`）
- **Go 并发压力与随机崩溃注入**：并发投递冲突事件、旧事件重试、崩溃恢复与严格模式重算，逐态断言满足全部 4 条不变式。

---

## 4. 验收门禁

1. `go run ./scripts/verify-tla.go` 全绿（含既有 L2 Actor、`066` `DraftSession` 与本片 `ProcessSpawn`）；
2. `go test -race ./internal/server/... -run TestSpawnTLAConformance` 全绿。
