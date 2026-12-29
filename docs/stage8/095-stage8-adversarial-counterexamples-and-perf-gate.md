# 切片 095：Stage 8 六大 CI 反例（`CE-23`..`CE-28`）、$O(N)$ 性能门禁与非 GUI 全栈收官

> **所属阶段**：Stage 8 · Wave C（全栈反例验收、性能门禁与收官）  
> **前置依赖**：切片 `092`、`093`、`094`  
> **工作量预算**：`C=3, B=3, L=0 (全新验收测试套件), S=3, G=2 => SWU=11`（M，上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

建立 Stage 8 非 GUI 全栈反例验收套件与 $O(N)$ 批量导入性能门禁（**两个测试文件严格声明 `package server_test`**，避免 `internal/server -> internal/cli -> internal/server` 循环依赖；REST/MCP 优先使用 `httptest.ResponseRecorder`，仅在 `internal/cli` 需真实 URL 时按需起 `httptest.NewServer`），端到端锁定 `CE-23`..`CE-28` 六大核心反例与 TLA+ 锁文件完整性：

1. **六大 CI 反例全栈回归（`internal/server/stage8_counterexamples_test.go`，`package server_test`）**：
   - **`CE-23`（批量导入 $O(N)$ 零重算与单次推理门禁，对齐 `086` 观测接缝与 Test-Pyramid 纪律）**：
     - 先向 `/markets/us-sec` 提交 1 条基线 `ApplyMutation` 预热 `EvalSnapCache`（确保 `086` 热缓存语义），再建描图纸；
     - 通过包装 `cluster.Invoker()` 的 `relay.ActorInvoker` spy 计数器，在 `-race` 测试中分 5 批 × 40 = **200 个实体 + Wiki + 声明**（严格低于 `defaultWriteDiffMaxFacts = 5000` 熔断上限，保障 `-race` 2 秒内跑完）走 `items:batch (stage_only=true)` → `checkpoint` → `apply`，严格断言：
       - 全部批写与 Checkpoint 阶段：`SpaceActor.ApplyMutation` 调用次数 `== 0` 且 `QuerySpace(QueryEvalSnapshot)` 调用次数 `== 0`；
       - `Apply` 阶段：`SpaceActor.ApplyMutation` 调用次数 `== 1`；
       - 读取 `cluster.Space("/markets/us-sec").GetStateManager().Get(ctx, actorrt.KeyActorEnvelope, &env)` 断言 `env.Domain.EvalSnapCache.LastEvalCount == 1 && CacheHit == true`；
     - 1,000+ 实体大吞吐量压测独立置于 `stage8_overlay_bench_test.go` 的 `BenchmarkOverlayBatchImport1000`（并在 §4 显式执行 `-benchtime=1x` 防腐化）；
   - **`CE-24`（审 `v3` 合 `v4` TOCTOU 拦截）**：提审 `v3` 后作者追加 `v4`，审批人持 `expected_overlay_rev=3` 调 `Apply` 被 `409 STALE_OVERLAY_REVISION` 拦截，更新为 `4` 后成功合入；
   - **`CE-25`（软漂移放行 vs 同对象冲突阻断）**：底图通过无关实体的 `SpaceActor.ApplyMutation`（新增无关观测/声明，确保推进 `SpaceState.NextRevID`）制造真实软漂移，`Apply` 放行并回传 `soft_drift=true`；底图修改同一 Wiki 后精准阻断返回 `409 OVERLAY_CONFLICT`；
   - **`CE-26`（非破坏回档与多轮留言锚点保全）**：`v1→v2→v3→rollback(v1)=>v4→rollback(v3)=>v5`，验证所有历史版本与多人留言（含 `author_principal` 与 `anchor_ref`）100% 完好；
   - **`CE-27`（`Apply` Saga 崩溃恢复零重复 & `Discard` 零污染）**：通过注入 `OverlayStore` 故障包装器在 Step 3 提交后模拟崩溃，重启重放 `Apply` 精确幂等收敛（零重复 Revision/Wiki）；另一张描图 `Discard` 后底图 `Catalog`、`SpaceLedger`、`Wiki` 字节级零变动；
   - **`CE-28`（`REVIEW_REQUIRED` 权限隔离、MCP+CLI 联动与旧 `case_id` 废弃头）**：MCP 受托 Agent 批导 + 写说明 + 留言 + 提审，直调 `overlay_apply` 被拒；人类 Owner 通过 CLI/REST 在 Inbox 查到后审批 `Apply` 成功（可移植存储契约套件 `RunOverlayStoreContractSuite` 由 `internal/collab` 包自身在 §4 独立运行，不跨包引用 `*_test.go` 符号）。

2. **TLA+ `proofs.lock.json` 全量完整性测试（`TestStage8_ProofsLockIntegrity`）**：
   - 效仿 `stage7_acceptance_test.go` 的 `TestStage7_ProofsLockIntegrity`，断言 `verification/tla/generated/proofs.lock.json` 包含全部 **9 个模型**（`EryaCluster`、`Space`、`SpaceCatalog`、`EventJournal`、`PeerLink`、`WorkerTicket`、`DraftSession`、`ProcessSpawn`、`OverlayLifecycle`），且每项满足 `len(SHA256) == 64 && StatesGenerated > 0 && DistinctStates > 0`。

**严禁触碰**：`web/*` 及任何生产代码文件（本片为纯验收测试与基准套件）。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/server/stage8_counterexamples_test.go` | 新增文件（`package server_test`）：`CE-23`..`CE-28` 六大 CI 反例、`TestStage8_ProofsLockIntegrity` 与 `TestStage8Overlay_Adversarial`。 |
| `internal/server/stage8_overlay_bench_test.go` | 新增文件（`package server_test`）：`BenchmarkOverlayBatchImport1000` 千级实体批量导入吞吐基准。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `stage8_e2e_mcp_import_inbox_review_cli_apply`（`CE-28`）：MCP Agent 分批导入 + 写说明 + 留言 + 提审 → Inbox 查待办 → 图谱 Diff 预检 → 人类 Owner 通过 CLI 批准 `Apply` → 底图可检索。
2. `TestStage8_ProofsLockIntegrity`：断言 `proofs.lock.json` 全部 9 个模型指纹与状态数完好。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `stage8_ce24_ce25_ce28_rejection_matrix`：覆盖 `STALE_OVERLAY_REVISION`（`CE-24`）、软漂移（`ApplyMutation` 推进 `NextRevID`）放行 vs `OVERLAY_CONFLICT` 阻断（`CE-25`）、`OVERLAY_REVIEW_REQUIRED`（`CE-28`）与旧 `case_id` `Deprecation: true` 响应头。

### 3.3 对抗性与边界测试（`TestStage8Overlay_Adversarial`）
- 覆盖 `CE-23`（预热空间 + 5×40=200 实体写阶段 `ApplyMutation==0` / `Apply` 阶段 `ApplyMutation==1` & `EvalSnapCache.LastEvalCount==1`）、`CE-26`（多层回档与留言锚点保全）、`CE-27`（Step 3 后崩溃注入幂等恢复零重复与 `Discard` 零污染）。

---

## 4. 验收门禁

1. `go run ./scripts/verify-tla.go` 全绿。
2. `go test -tags=with_tla -count=1 ./internal/tlcrunner -run TestOverlayLifecycleTLA` 全绿。
3. `go test -race -count=1 ./internal/collab -run TestOverlayStore` 全绿（验证 PostgreSQL 可移植存储契约套件）。
4. `go test -bench=BenchmarkOverlayBatchImport1000 -benchtime=1x -run=^$ ./internal/server` 全绿（验证千级批导基准无回归）。
5. `go run ./scripts/check-go-quality.go` 全绿。
