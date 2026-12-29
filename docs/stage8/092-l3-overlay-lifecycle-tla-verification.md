# 切片 092：L3 `OverlayLifecycle` 独立 TLA+ 形式化规约与 TLC 并发验证

> **所属阶段**：Stage 8 · Wave C（L3 独立形式化验证）  
> **前置依赖**：切片 `088`、`091`  
> **工作量预算**：`C=3, B=1, L=0 (scripts/verify-tla.go 358 LOC < 500), S=4, G=2 => SWU=10`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

沿用 Stage 7 `DraftSession.tla`（`066`）与 `ProcessSpawn.tla`（`082`）的成熟解耦模式，在 L3 独立建模并穷举验证描图纸生命周期、版本回档、审批 CAS 与五步 `Apply` Saga 协议（**零改动 `contracts/actors/` 与 `tools/specgen/`，不污染 L2 `--compose` 模型**）：

1. **独立 L3 `OverlayLifecycle.tla` 模型（`verification/tla/overlaylifecycle/`）**：
   - 精确对齐 `088` 与 `091` 冻结的协议机制与 6 阶段 Saga（`STARTED`、`ENTITIES_REGISTERED`、`SPACE_MUTATED`、`WIKI_AND_LINKS_APPLIED`、`COMPLETED`、`FAILED`）：
     1. **双向数据库原子互斥栅栏（`088`）**：Step 1 `UpsertOverlayApplySaga` 原子校验 `status \in {"DRAFT", "PENDING_REVIEW"} /\ current_rev = expectedRev`；对称地，`Discard` 在存在任意 `sagaPhase /= "FAILED"` 记录时 fail-closed 拒绝；`UpsertOverlayApplySaga` 严禁覆写已落盘的 `appliedRevisionID > 0` 或接受竞争性 `operation_id`/`overlay_rev`；
     2. **`FAILED` 阶段硬边界（`091`）**：仅允许在 Step 2/3 且 `appliedRevisionID = 0` 时转入 `FAILED`；一旦 `sagaPhase >= SPACE_MUTATED`（即使空变更集 `appliedRevisionID = 0`），严禁回退 `FAILED`；
     3. **空变更集跳过 Step 3（`091`）**：抽象布尔标志 `hasSpaceMutation \in BOOLEAN`，当 `hasSpaceMutation = FALSE` 时 Step 3 跳过 `SpaceActor` 提交并直接推进至 `SPACE_MUTATED`（`appliedRevisionID = 0`）；
     4. **恢复优先重放（`091`）**：存在活跃 Saga（`sagaPhase /= "FAILED" /\ sagaOverlayRev = expectedRev`）时，重放跳过冲突检测直接按持久化 `sagaPhase` 续跑（防 Step 3 后自冲突）；
     5. **Working Buffer 与非破坏回档（`088`/`091`）**：非空 Working Buffer 在 Step 1 前阻断 `Apply`；`RollbackToRev` 同事务清空 Working Buffer 并单调生成新版本 `v(N+1)`（保留全部历史版本）。
   - **有界状态空间配置（`OverlayLifecycle.cfg`）**：冻结精简常量边界（如 `MaxRev = 3` 或 `4`、`MaxBaseRev = 2`、单描图、有界崩溃/重放预算、`QuiescentIdle` stutter 避免有界死锁），控制 `distinctStates < 200,000`，确保在 `SOFA_TLC_WORKERS=2` 下数秒内完成穷举验证。

2. **四条精确安全不变式**：
   - `NoReviewApplyVersionSkew`：审批人持 `expected_overlay_rev` 触发 `Apply` 时，实际合入底图的版本严格等于 `expected_overlay_rev`，绝不发生“审 `v3` 合 `v4`”；
   - `NoPartialOrDuplicateApply`（精确适配可崩溃五步 Saga）：
     - 在**任意可达状态**下，每项底图副作用最多施加一次（`entityRegCount <= 1 /\ spaceMutationCount <= 1 /\ wikiApplyCount <= 1`）；
     - 一旦 `status = "APPLIED" \/ sagaPhase = "COMPLETED"`，所有必选副作用（实体注册、当 `hasSpaceMutation = TRUE` 时的 1 次 Space Revision、以及 Wiki/PeerLink 落库）均已**精确施加 1 次**（绝无部分完成）；
     - 一旦 `sagaPhase = "FAILED"`，必满足 `spaceMutationCount = 0 /\ wikiApplyCount = 0 /\ appliedRevisionID = 0`；
   - `DiscardedNeverApplies`：一旦 `status = "DISCARDED"`，任意重放早先 `Apply` 请求均无法推进底图状态（`spaceMutationCount = 0 /\ wikiApplyCount = 0`）；
   - `RollbackPreservesHistory`：任意回档均严格单调递增 `current_rev` 且不篡改既有历史版本快照。

3. **接入 `scripts/verify-tla.go` 与 `proofs.lock.json` 缓存**：
   - 在 `scripts/verify-tla.go` 的 `discoverStandaloneTLA`（将 `[]string{"draftsession", "processspawn"}` 扩展为含 `"overlaylifecycle"`）扫描 `verification/tla/overlaylifecycle/*.tla`，复用 `tlcrunner.Verify` 与 `proofs.lock.json` LF-normalized SHA-256 缓存机制。

**严禁触碰**：`contracts/actors/*`、`tools/specgen/*`、`internal/domain/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `verification/tla/overlaylifecycle/OverlayLifecycle.tla` | 新增文件：L3 `OverlayLifecycle` 独立 TLA+ 协议规约（含 6 阶段 Saga、互斥栅栏、回档与四条安全不变式）。 |
| `verification/tla/overlaylifecycle/OverlayLifecycle.cfg` | 新增文件：有界状态空间 `CONSTANTS` 配置（目标 `distinctStates < 200,000`，适配 `SOFA_TLC_WORKERS=2`）。 |
| `scripts/verify-tla.go` | 在 `discoverStandaloneTLA` 列表追加 `"overlaylifecycle"` 纳入 `proofs.lock.json`（存量 358 LOC）。 |
| `verification/tla/generated/proofs.lock.json` | 更新指纹缓存锁文件，纳入 `OverlayLifecycle`。 |
| `internal/tlcrunner/overlay_lifecycle_tla_test.go` | 新增文件：正例证明、全部 4 条不变式负控变异捕获、非空可达性见证（Witness）与 `TestOverlayLifecycleTLA_Adversarial`（`//go:build with_tla`）。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `tlc_proves_overlay_lifecycle_invariants`：容器 TLC 穷举通过全部 4 条安全不变式，锁定 `proofs.lock.json`。
2. `tlc_reachability_witnesses_non_vacuous`：效仿 `draft_session_tla_test.go` 的 `assertWitnessReachable`，证明四类关键路径均非空可达：① `v1→v2→v3→rollback(v1)=>v4`；② Step 3 崩溃重启后幂等收口 `COMPLETED`；③ 软漂移 `Apply` 成功；④ `hasSpaceMutation=FALSE` 纯 Wiki 描图 `Apply` 成功。

### 3.2 典型错误流程测试（全 4 条不变式负控变异矩阵）
1. `tlc_catches_missing_expected_rev_cas_mutation`（`CE-24`）：关闭 `expected_overlay_rev` CAS 校验 -> TLC 必报 `NoReviewApplyVersionSkew` 反例。
2. `tlc_catches_non_idempotent_saga_retry_mutation`（`CE-27`）：关闭 Saga 幂等阶段恢复 -> TLC 必报 `NoPartialOrDuplicateApply` 反例。
3. `tlc_catches_discard_saga_fence_and_post_step3_fail_mutations`（`CE-27`）：分别关闭 `EnforceDiscardSagaFence` 或 `ForbidFailAfterSpaceMutated` -> TLC 必报 `DiscardedNeverApplies` / `NoPartialOrDuplicateApply` 反例。
4. `tlc_catches_destructive_rollback_mutation`（`CE-26`）：允许回档截断/覆写既有历史版本 -> TLC 必报 `RollbackPreservesHistory` 反例。

### 3.3 对抗性与边界测试（`TestOverlayLifecycleTLA_Adversarial`）
- **独立解耦校验**：静态断言 `OverlayLifecycle.tla` 不 `EXTENDS`/`INSTANCE` 任何 L2 模块且不落入 `verification/tla/generated/`，`contracts/actors/` 与 `tools/specgen/` 零改动；
- **锁文件防污染与 CRLF 缓存命中**：负控变异失败绝不损坏既有 `proofs.lock.json`；CRLF 换行归一化后缓存直接命中跳过容器 TLC。

---

## 4. 验收门禁

1. `go run ./scripts/verify-tla.go` 全绿（锁定 `proofs.lock.json`）。
2. `go test -tags=with_tla -count=1 ./internal/tlcrunner -run TestOverlayLifecycleTLA` 全绿（验证全部正例、4 条负控变异与可达性见证）。
3. `go run ./scripts/check-go-quality.go` 全绿。
