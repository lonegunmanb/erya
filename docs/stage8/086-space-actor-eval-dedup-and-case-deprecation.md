# 切片 086：`SpaceActor` 写入 3×→1× 推理去重与旧 `CaseOverlays` 领域废弃标记

> **所属阶段**：Stage 8 · Wave A（底座性能止血与过渡清理）  
> **前置依赖**：Stage 7 全线完工（`085`）  
> **工作量预算**：`C=2, B=1, L=6 (governance.go 1458 + space_state.go 79 + types.go 1066 + logic.go 1687 = 4290 LOC), S=3, G=0 => SWU=12`（M 上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与边界

解决单次 `SpaceActor.ApplyMutation`（`DecideApplyMutation`）触发 **3 次全空间 Mangle 评估**（写前 `prevSnap` + `applyDirectV2Mutation` 内 `finalizeSpaceEvaluationWithOptions` + 写后 `nextSnap`）的底层性能放大问题，并在领域层将旧 `CaseOverlays` 标记为 `Deprecated`（HTTP `Deprecation: true` 响应头统一延后至切片 `090`）：
1. **写后 `EvalSnapshot` 安全复用（消除第 3 次评估，零 wire JSON 改动）**：
   - 在 `internal/domain/governance.go` 新增纯函数 `ApplySpaceMutationV2WithSnapshot(...) (SpaceState, ApplyResult, *EvalSnapshot, bool, error)`（保持 `ApplyResult` 结构体与既有 `ApplySpaceMutationV2` 签名及 HTTP/RPC JSON 字节级不变）；
   - **语义等价保护（处理 `footprintOntology` 差异）**：`finalizeSpaceEvaluationWithOptions` 调用 `mergeMissingTerms(&onto, footprintOntology(state))`，而 `snapshotState` 不合并历史足迹术语；因此 `ApplySpaceMutationV2WithSnapshot` 同步返回 `usedFootprintFallback bool`（记录 `mergeMissingTerms` 是否实际补入了缺失术语）。仅当 `usedFootprintFallback == false` 且未触发 `ErrEvalFactLimitExceeded` 时，`DecideApplyMutation` 才直接复用该 `EvalSnapshot` 作为 `nextSnap`；否则安全回退调用 `snapshotState`，保证 `DiffCognitiveEvents` 输出 100% 字节级等价。
2. **跨 Turn 瞬态 `EvalSnapCache` 持久化挂钩（消除第 1 次评估，适配真实 `SpaceActor` JSON 序列化周期）**：
   - 在 `internal/actor/space/types.go`（位于 `tools/hookspurity` 规则外）定义 `EvalSnapCache`（挂于 `SpaceDomain` 的 `json:"-"` 字段），其精确防碰撞键为 `(SpacePath, NextSeq, NextRevID, MaxCreatedFacts, CaseID, AncestorOntologyDigest)`，并深拷贝保存不可变 `EvalSnapshot`（`SpaceDomain.Clone()` 执行深拷贝防引用污染），同时携带纯值观测字段 `LastEvalCount` / `CacheHit`（满足 `hookspurity` `[HP001]/[HP003]/[HP005]` 与 `deadcode` 要求）；
   - 在 `types.go` 既有的 `spaceQueryStateManager`（`SetStateManager` 包装层）中实现跨 Turn 驻留：`Set(KeyActorEnvelope, ...)` 时暂存待提交的 `EvalSnapCache`，**仅在 `inner.Save(ctx)` 成功后**写入 actor 侧缓存（`Remove`、`Flush` 或 `Save` 失败时清空），并在 `Get(KeyActorEnvelope, &env)` 反序列化后将其回填至 `env.Domain.EvalSnapCache`；
   - **全路径失效保护**：在 `DecideApplyMutation`、`DecideReviewPending`、`DecideRollbackBot`、`IngestObservation`、`IngestClaim` 及 `OutcomeQueuedForReview` / `ErrEvalFactLimitExceeded` 路径上严格刷新或清空 `EvalSnapCache`，冷启动或键失配时无缝回退完整求值。
3. **旧 `CaseOverlays` 领域废弃注释**：
   - 仅在 `internal/domain/space_state.go` 为 `SpaceState.CaseOverlays` 添加 `Deprecated: use Stage 8 Overlay API instead` 注释（保留过渡兼容行为，不破坏 Stage 1–7 存量测试）。

**严禁触碰**：`contracts/actors/*`、`tools/specgen/*`、`internal/collab/*`、`internal/server/*`、`web/*`。

---

## 2. 精确文件清单

| 文件路径 | 职责与修改范围 |
| :--- | :--- |
| `internal/domain/governance.go` | 新增 `ApplySpaceMutationV2WithSnapshot` 回传 `*EvalSnapshot` 与 `usedFootprintFallback`，保持 `ApplyResult` JSON 不变（存量 1458 LOC）。 |
| `internal/domain/space_state.go` | 为 `SpaceState.CaseOverlays` 标注 `Deprecated` 文档注释（存量 79 LOC）。 |
| `internal/actor/space/types.go` | 定义深拷贝 `EvalSnapCache`（含 6 元键与 `LastEvalCount`/`CacheHit`）并在 `spaceQueryStateManager` 实现 Save-committed 跨 Turn 回填（存量 1066 LOC）。 |
| `internal/actor/space/domain/logic.go` | 在 `DecideApplyMutation` 复用缓存 `prevSnap` 与写后 `EvalSnapshot`，并在所有兄弟变更路径上刷新/失效缓存（存量 1687 LOC）。 |
| `internal/actor/space/domain/eval_dedup_test.go` | 新增文件：覆盖真实 `SpaceActor.ApplyMutation` (`MemHarness`) 跨 Turn 评估计数、`footprintOntology` 退化、键失效与 `TestSpaceEvalDedup_Adversarial`。 |

---

## 3. 绵密测试矩阵（红灯先行 TDD）

### 3.1 主流程测试（Happy Path）
1. `space_actor_memharness_consecutive_mutations_run_single_eval_per_commit`：通过真实 `SpaceActor.ApplyMutation` + `MemHarness`（经历真实 `json.Marshal`/`Unmarshal` 与 `SaveAtomic`）连续提交 5 次变更，断言第 2–5 次每次 `LastEvalCount == 1`、`CacheHit == true`，且产出的 `CognitiveEvent` 序列与无缓存基线逐字节一致。
2. `cache_invalidates_on_ancestor_ontology_or_max_facts_change`：变更 `AncestorOntologies` 或 `WriteDiffMaxFacts`（如 `5000 -> 10`）时缓存严格 miss，不绕过 `ErrEvalFactLimitExceeded`。

### 3.2 典型错误流程测试（Typical Error Paths）
1. `deprecated_ancestor_term_triggers_footprint_fallback_preserving_event_parity`：祖先术语被废弃导致 `mergeMissingTerms` 补入历史术语时，`usedFootprintFallback == true` 触发回退求值，`DiffCognitiveEvents` 与原实现 100% 一致。
2. `save_failure_or_fact_limit_exceeded_clears_transient_cache`：模拟 `inner.Save` 失败或触发 `ErrEvalFactLimitExceeded` 熔断时，不污染 actor 侧缓存，正确输出 `EventFactCommittedReevalPending`。

### 3.3 对抗性与边界测试（`TestSpaceEvalDedup_Adversarial`）
- **兄弟路径失效矩阵**：分别在连续写入之间穿插 `DecideReviewPending`、`DecideRollbackBot`、`IngestObservation`、`IngestClaim` 与 `OutcomeQueuedForReview`，验证后续写入绝不命中过期 `prevSnap`；
- **冷启动与 Clone 深拷贝隔离**：模拟 Actor 重启（侧缓存为空）安全回退重算；修改旧 `EvalSnapshot` map 不影响已缓存副本；
- **Wire JSON 零变化**：断言 `ApplyMutationResp` 序列化 JSON 与改造前键集合完全一致（零泄漏 `EvalSnapshot`）。

---

## 4. 验收门禁

1. `go run ./scripts/check-go-quality.go` 全绿（含 `tools/hookspurity` 与 `deadcode` 零告警）。
