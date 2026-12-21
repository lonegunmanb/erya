# 切片 035：L1 双极性跨目录联合求值器、三态结果与 `nib` 移交重验契约

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `034`（`scope_collector.go`、`SignedFactRecord`、`SnapshotManifest`）

---

## 1. 目标与边界

解决原 034 中 `BaselineFact` 仅支持正向输入导致跨目录反证丢失的缺陷，同时落地**三态可辨求值结果**与 **`nib` 异步移交/晚到重验契约**：
1. **双极性联合事实输入（`UnionFact`）**：
   - 定义 `UnionFact{Predicate, Args, SupportingRootObsIDs, RefutingRootObsIDs}`；
   - 按 `(Predicate, CanonicalArgs)` 对齐，**分别合并去重正向支持根与负向反证根**（全部根 ID 带不可变来源命名空间 `<origin_space>#<obs_id>`，同一独立根经 `imports` 与 BFS 重复到达时**只计 1 次**！）；
   - 扩展 `internal/domain/evaluator.go` 内部 `evalEDB` 接纳双极性 `UnionFact`（正向进 `store` + `edbPosRoots`，负向进 `negRootsByFactKey`），完整复用现有 `mangle-go/provenance` 五态逻辑内核！
   - **权限非撤回铁律**：某事实因权限收紧而未进入 `CollectedScope` 时，对当前调用者仅表现为 `UNKNOWN`（不在授权视图内），**绝不可伪报为 `WITHDRAWN`**！
2. **三种可辨求值结果（`EvalOutcomeStatus`）**：
   - **`EvalComplete`（`COMPLETE`）**：范围收集与 Mangle 求值全程未触预算上限，可供正式决策与自动化动作消费；
   - **`EvalIncompleteBudgetExceeded`（`INCOMPLETE_BUDGET_EXCEEDED`）**：范围截断或 Mangle 触达 `MaxCreatedFacts`/时间预算 -> 仅作诊断（`Complete: false`、`Publishable: false`、`RetryHint`），**严禁用于发布正式结论或触发依赖完整性/否定（“未发现冲突”）的自动动作**（`CE-05`）；
   - **`EvalDelegatedToNib`（`DELEGATED_TO_NIB`）**：仅当配置了真实 `NibDelegator` 并返回非空 `DelegationTaskID` 时才可返回此态；**未接通 `nib` 时一律返回 `INCOMPLETE_BUDGET_EXCEEDED`（`CanDelegateNib: false`），绝不虚报任务已受理**！
3. **`nib` 异步移交与晚到重验契约（`CE-06`）**：
   - 定义 `NibHandoffPayload`（携带 `SnapshotManifest`、可重放输入引用与规则版本）与纯函数 **`RevalidateAsyncResult(currentManifest SnapshotManifest, priorResult AsyncEvalResult, currentCat CatalogState, caller protocol.CallerPrincipal) (RevalidationVerdict, error)`**：
     - 校验调用者仍拥有当前视角与结果涉及实体的读权（若权限收紧 -> 拒绝访问，无权者拿不到旧数据！）；
     - 校验 `CatalogEpoch` 与 `SpaceEpochs`（及新出现的边/撤回）：若快照已漂移（新出现通往反证的边或可见性收缩）-> 返回 `VerdictStaleMustReeval`（保守重算），绝不把过期结果直接充当当前结论！

- **严禁触碰**：保留现有 `EvaluateSpace` 签名兼容至 `039`，不改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/union_eval.go` | `UnionFact`、`EvalOutcomeStatus`、`UnionEvalResult`、`NibDelegator` SPI、`NibHandoffPayload`、`AsyncEvalResult`、`RevalidationVerdict`、`MergeSignedFacts`、`EvaluateCollectedScope`、`RevalidateAsyncResult`。 |
| `internal/domain/evaluator.go` | 内部新增 `evaluateUnionCore`（同时注入 `UnionFact.SupportingRootObsIDs` 至 `edbPosRoots` 与 `UnionFact.RefutingRootObsIDs` 至 `negRootsByFactKey`），与现有 `EvaluateSpace` 共享全部 Mangle + `provenance` 核心函数（零逻辑复制）。 |
| `internal/domain/union_eval_test.go` | 本片完整三层测试矩阵（直接落地 `CE-01` 结论等价、`CE-04` 跨目录反证与同根去重、`CE-05` 预算截断与否定安全、`CE-06` 异步晚到重验）。 |

---

## 3. 冻结接口与语义契约（保姆级）

### 3.1 `UnionFact` 与 `UnionEvalResult`

```go
type EvalOutcomeStatus string

const (
    EvalComplete                 EvalOutcomeStatus = "COMPLETE"
    EvalIncompleteBudgetExceeded EvalOutcomeStatus = "INCOMPLETE_BUDGET_EXCEEDED"
    EvalDelegatedToNib           EvalOutcomeStatus = "DELEGATED_TO_NIB"
)

type UnionFact struct {
    Predicate            string   `json:"predicate"`
    Args                 []string `json:"args"`
    SupportingRootObsIDs []string `json:"supporting_root_obs_ids,omitempty"`
    RefutingRootObsIDs   []string `json:"refuting_root_obs_ids,omitempty"`
}

type UnionEvalResult struct {
    Status            EvalOutcomeStatus `json:"status"`
    Publishable       bool              `json:"publishable"` // 仅 Status == EvalComplete 时为 true！
    Manifest          SnapshotManifest  `json:"manifest"`
    Usage             BudgetUsage       `json:"usage"`
    Snapshot          *EvalSnapshot     `json:"snapshot,omitempty"`           // INCOMPLETE 时仅供诊断
    DelegationTaskID  string            `json:"delegation_task_id,omitempty"` // 仅 DELEGATED_TO_NIB 时非空
    RetryHint         string            `json:"retry_hint,omitempty"`
}

type RevalidationVerdict string

const (
    VerdictValid            RevalidationVerdict = "VALID"
    VerdictStaleMustReeval  RevalidationVerdict = "STALE_MUST_REEVAL"
    VerdictPermissionDenied RevalidationVerdict = "PERMISSION_DENIED"
)

type AsyncEvalResult struct {
    PriorManifest       SnapshotManifest `json:"prior_manifest"`
    ReferencedEntityIDs []string         `json:"referenced_entity_ids"`
    Snapshot            *EvalSnapshot    `json:"snapshot,omitempty"`
}
```

### 3.2 `EvaluateCollectedScope` 严格判定铁律
1. 若 `scope.Manifest.Complete == false`（收集阶段已触发预算截断）：
   - 若提供了 `delegator != nil` 且移交成功获得非空 `taskID` -> 返回 `EvalDelegatedToNib`（`Publishable: false`, `DelegationTaskID: taskID`）；
   - 否则返回 **`EvalIncompleteBudgetExceeded`**（`Publishable: false`，`RetryHint` 标明超限项与建议调大预算或缩小 `ROOTS`/跳数），**绝不可置 `Publishable: true`**！
2. 收集完整时，调用 `MergeSignedFacts(scope.Facts)` 归并正反双极性命名空间根，再调用 Mangle 求值内核：
   - 若求值命中 `ErrEvalFactLimitExceeded` -> 同上按是否接通 `delegator` 返回 `EvalDelegatedToNib` 或 `EvalIncompleteBudgetExceeded`（`Publishable: false`）；
   - 求值正常完成 -> 返回 **`EvalComplete`**（`Publishable: true`, `Manifest.Complete: true`）。

---

## 4. 绵密测试矩阵（`internal/domain/union_eval_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestUnionEval_CE01_DirectoryRearrangementProducesEquivalentConclusions`（**`CE-01`**）：`Jordan -> 账户 -> 事务所` 分放 1/2/3 个目录，跑完整 `CollectEvalScope + EvaluateCollectedScope`，断言 `ROOTS(Jordan)` 1 跳与 2 跳的派生结论、五态状态与独立证据根在三种目录摆法下 100% 等价！
2. `TestUnionEval_CE04_CrossDirectoryRefutationAndRootDeduplication`（**`CE-04`**）：目录 `/a` 支持 `P`（根 `/a#obs1`），目录 `/b` 反驳 `P`（根 `/b#obs2`）：
   - 双方均可见时，断言 `QueryFactStatus(P).Status == StatusContested`；
   - 撤回 `/b` 反证后，断言 `Status == StatusSupported`；
   - 让 `/a#obs1` 同时通过 `imports` 与 `PeerLink` BFS 两条路径到达，断言 `SupportingRootObsIDs` 去重后长度精确为 **`1`**！
3. `TestUnionEval_DelegatorPresentVsAbsent`：超预算时，无 `NibDelegator` 严格返回 `EvalIncompleteBudgetExceeded` 且 `DelegationTaskID == ""`；注入桩 `NibDelegator` 返回真实 `task-123` 时返回 `EvalDelegatedToNib` 且 `Publishable == false`。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestUnionEval_PermissionTighteningNotReportedAsWithdrawn`：实体从公开搬入私密目录后，无权调用者重跑求值，断言原先事实对无权者为 `StatusUnknown`（不在授权视图内），**绝不是 `StatusWithdrawn`**！
2. `TestUnionEval_NilScopeOrInvalidManifest_ReturnsError`：非法输入 fail-closed。

### 4.3 对抗性与安全边缘测试（`TestUnionEval_Adversarial` — 覆盖 `CE-05`、`CE-06`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `ce05_refutation_just_outside_budget_never_publishes_supported` | 正向支持 `P` 排在预算内，唯一反证 `¬P` 恰好落在 `MaxFactsRead` 上限之外 | 严格返回 `EvalIncompleteBudgetExceeded` 且 **`Publishable == false`**，下游完整性检查硬阻断，绝不把前缀当完整结论认定 `P` 成立 |
| `ce06_late_nib_result_after_new_refutation_edge_rejected` | `nib` 基于旧 `SnapshotManifest` 算出 `P=SUPPORTED`，期间新增通往反证的边使 `CatalogEpoch`/`SpaceEpochs` 推进 | `RevalidateAsyncResult` 返回 `VerdictStaleMustReeval`，拒绝将旧结论应用为当前结论 |
| `ce06_late_nib_result_after_permission_tightened_denied` | `nib` 在旧权限下算出结果，返回时调用者已失去目标目录读权 | `RevalidateAsyncResult` 返回 `VerdictPermissionDenied`，无权者拿不到旧数据 |
| `same_obs_id_in_different_spaces_not_collapsed` | 目录 `/a` 的 `obs-1` 与目录 `/b` 的 `obs-1`（不同来源空间恰好同短 ID） | 因带来源命名空间（`/a#obs-1` vs `/b#obs-1`）保留为 **2 个独立根**，不发生跨空间 ID 碰撞 |
| `delegator_returning_empty_task_id_fails_closed` | 故障 `NibDelegator` 返回 `("", nil)` | 绝不返回 `DELEGATED_TO_NIB`，降级返回 `EvalIncompleteBudgetExceeded` |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（零 `deadcode -test` 告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
