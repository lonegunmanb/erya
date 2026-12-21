# 切片 034：L1 Mangle 并集推理范围（`imports ∪ 默认 3 跳可见事实`）与哑对象图预览

> **所属阶段**：Stage 6（v2 全图架构重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`、`033`

---

## 1. 目标与边界

落地 v2 的低功耗全图推理与零泄漏图预览核心算法（纯确定性 `internal/domain`）：
1. **Mangle 并集推理输入收集器（`internal/domain/union_eval.go`）**：
   - `DefaultExpandHops = 3`、`MaxExpandHops = 6`、`DefaultMaxExternalFacts = 2000`、`DefaultMaxVisitedEntities = 500`；
   - **本体与规则边界（显式声明，防隐式规则污染）**：仅合并 `targetSpace` 本身 + `targetSpace.Imports` 中对 `targetSpace` 和 `caller` 均可见的 `TermDef` 与 `RuleDef`；
   - **事实边界（并集拉取）**：合并 `targetSpace` 本地事实 ∪ `Imports` 包可见事实 ∪ 从 `targetSpace` 实体出发沿 `PeerLinkActive` 边 BFS 扩展 `N` 跳（默认 `3` 跳）触达的外部可见实体事实；
   - **哑对象零事实隔离**：若某跨目录边指向的端点对 `caller` 或 `viewerSpace` 不可读（退化为 `OpaqueStub`），**立即停止沿该端点继续扩展，且绝不导入该端点的任何外部属性/声明**，仅保留本地目录已存在的本地边！
   - `EvaluateSpaceUnion(...)`：直接复用现有 `EvaluateSpace`（保持 100% `mangle-go/provenance` 独立根折叠与五态求值语义！）。
2. **哑对象感知图预览（`internal/domain/graph_preview.go`）**：
   - 新增 `PreviewEntityGraphV2(cat CatalogState, spaces map[string]SpaceState, caller protocol.CallerPrincipal, req GraphPreviewReq) (GraphPreviewResp, error)`：
     - 保持现有防探测铁律：调用者对包含查询 `entity_id` 的**任何**目录均无读权时，一律返回 `ErrEntityNotFound`；
     - 当调用者有权查看 `entity_id`，但其关联的跨目录 `PeerLinkActive` 邻居已搬入无权/`PRIVATE`/`VaultFence` 目录时，将该邻居节点渲染为**零信息 `OpaqueStub` 节点**：在 `GraphNode` 与 `GraphEdge` 中**用确定性不透明句柄（如 `opaque:<link_id>`）彻底替换真实 `EntityID`**，`Opaque: true, Label: "[REDACTED]"`，并将 `EntityKind`、`VisibleSpaces`、`TotalDegree` 全部清零，彻底杜绝真实实体名与所属目录路径侧信道泄漏！

- **严禁触碰**：保留现有 `PreviewEntityGraph` 与 `EvaluateSpace` 签名向后兼容，不改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/union_eval.go` | `UnionEvalOptions`、`UnionEvalInputs`、`CollectUnionEvalInputs`、`EvaluateSpaceUnion`（含 BFS 跳数/节点/事实预算控制与确定性排序）。 |
| `internal/domain/graph_preview.go` | 在 `GraphNode` 新增 `Opaque bool \`json:"opaque,omitempty"\`` 与 `Label string \`json:"label,omitempty"\`` 字段，实现 `PreviewEntityGraphV2`（合并活跃 `PeerLinks`，对不可访问端点在 `GraphNode` 与 `GraphEdge` 中统一替换为 `opaque:<link_id>` 句柄并清零元数据）。 |
| `internal/domain/union_eval_test.go` | 本片完整三层测试矩阵（主流程 + 典型错误 + 安全/DoS/防污染对抗）。 |

---

## 3. 冻结算法与契约（保姆级）

### 3.1 `UnionEvalOptions` 与预算默认值（`internal/domain/union_eval.go`）

```go
const (
    DefaultExpandHops         = 3
    MaxExpandHops             = 6
    DefaultMaxExternalFacts   = 2000
    DefaultMaxVisitedEntities = 500
)

type UnionEvalOptions struct {
    EvalOpts           EvalOptions `json:"eval_opts,omitempty"`
    ExpandHops         *int        `json:"expand_hops,omitempty"` // nil -> DefaultExpandHops (3); 显式 0 -> 不跨目录按跳拉取
    MaxExternalFacts   int         `json:"max_external_facts,omitempty"`
    MaxVisitedEntities int         `json:"max_visited_entities,omitempty"`
}
```
> **重要细节**：`ExpandHops` 必须用 `*int` 区分“未指定（默认 `3` 跳）”与“显式传 `0`（禁用跨目录按跳扩展，仅用本目录 + `imports`）”；若显式传 `< 0` 返回 `ErrInvalidInput`；若 `> MaxExpandHops` 则截断或返回 `ErrInvalidInput`（推荐返回 `ErrInvalidInput` 明确 fail-closed！）。

### 3.2 `CollectUnionEvalInputs` 确定性执行步骤

1. **权限前置校验**：调用 `EffectivePermissions(cat, caller, targetSpace)`，无 `PermRead` 立即返回 `ErrPermissionDenied`。
2. **显式 `Imports` 本体与规则合并**：
   - 按字典序遍历 `cat.Spaces[targetSpace].Imports`；
   - 仅当调用者对导入包 `imp` 有 `PermRead`，且逐条检查 `TermDef.Visibility` / `RuleDef.Visibility` 满足 `CanCallerReadObject(cat, caller, targetSpace, imp, vis)` 时，才并入 `EffectiveOntology`；
   - 本地 `targetSpace` 的词表/规则优先级最高（允许本地覆盖/扩展，与现有 `ResolveEffectiveOntology` 保持一致）。
3. **显式 `Imports` 可见事实收集**：
   - 收集每个可见导入包中处于活跃态（未撤回、满足 `AsOfSeq`）且对象可见性通过 `CanCallerReadObject` 的事实为 `BaselineFact`（保留原始 `RootObsIDs` 以确保独立目击者折叠与撤回语义不失真！）。
4. **跨目录 `PeerLinkActive` BFS 按跳拉取（默认 3 跳）**：
   - 仅沿 `Status == PeerLinkActive` 的边扩展（`PENDING_TARGET`、`REJECTED`、`REVOKED` 边一律忽略！）；
   - 队列按字典序确定性出队；到达外部实体 `E`（所属目录 `ownerSpace`）时：
     - 先调用 `CanCallerReadObject(cat, caller, targetSpace, ownerSpace, meta.Visibility)`；
     - 若为 `false`（**哑对象**）：**不入队、不拉取 `E` 的任何外部事实、不继续从 `E` 往外跳**；
     - 若为 `true`：将 `E` 在 `ownerSpace` 中活跃且可见的事实转为 `BaselineFact`（受 `MaxExternalFacts` 预算保护），并将 `E` 计入已访问（受 `MaxVisitedEntities` 保护），若当前跳数 `< expandHops` 则继续沿 `E` 的活跃 `PeerLinks` 扩展下一跳；
   - **严禁拉取非 `Imports` 外部目录的任何 `RuleDef`！**
5. **去重与确定性排序**：对合并后的 `BaselineFact` 按 `(Predicate, Args)` 确定性排序去重后，直接交由 `EvaluateSpace(onto, baseline, targetState.Ledger, opts.EvalOpts)` 求值。

---

## 4. 绵密测试矩阵（`internal/domain/union_eval_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestUnionEval_Default3HopTransitiveReasoning`：构造 4 个目录 `/d0 -> /d1 -> /d2 -> /d3` 的活跃 `PeerLink` 链（3 跳），`/d0` 仅定义规则与起点实体，验证默认 `ExpandHops == nil`（3 跳）能成功推理到 `/d3` 的事实；同时验证第 4 跳 `/d4` 不会在默认 3 跳内被拉入。
2. `TestUnionEval_ExplicitImportsAndHopsUnion`：`/d0` 显式导入 `/ontology/core`（含公共规则与公共基准事实）+ 沿 1 跳 `PeerLink` 拉取 `/partner` 事实，验证并集求值正确触发规则并保留完整 `SupportingRootObsIDs`。
3. `TestUnionEval_ZeroHopsDisablesPeerExpansion`：显式传 `ExpandHops = 0`，验证仅使用本目录 + `Imports`，不拉取任何 `PeerLink` 外部事实。
4. `TestPreviewEntityGraphV2_RendersOpaqueStubForInaccessibleNeighbor`：`/sales` 的 `ent:deal` 通过 `PeerLinkActive` 连到已搬入 `/hr/vault` 的 `ent:vip`；`user:bob`（仅有 `/sales` 读权）预览 `ent:deal` 时，图谱包含 `ent:deal`、连接边以及 `Opaque: true, Label: "[REDACTED]"` 的哑节点。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestUnionEval_NegativeOrExcessiveHops_ReturnsInvalidInput`：`ExpandHops = -1` 或 `ExpandHops = 7 (> MaxExpandHops)` 返回 `ErrInvalidInput`。
2. `TestUnionEval_PendingRejectedRevokedLinksIgnored`：`PENDING_TARGET`、`REJECTED`、`REVOKED` 三种状态的 `PeerLink` 均不参与跨目录拉取。
3. `TestPreviewEntityGraphV2_CallerHasNoReadableSpace_ReturnsNotFound`：无权用户直接预览 `/hr/vault` 中的 `ent:vip`，严格返回 `ErrEntityNotFound`（不返回哑对象，零存在性探测）。

### 4.3 对抗性与安全边缘测试（`TestUnionEval_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `external_peer_rules_never_pollute_eval` | 外部目录 `/untrusted` 有一条通过 `PeerLinkActive` 相连的实体，且 `/untrusted` 定义了恶意/激进规则 `alert(X) :- ...`（`/d0` 未 `import` `/untrusted`） | `/d0` 推理结果中**绝不触发 `/untrusted` 的任何规则** |
| `opaque_stub_blocks_transitive_hop_leak` | `/d0 -> /vault(无权) -> /public-2(有权)` 形成 2 跳链路 | 在 `/vault` 哑对象处立即截断，既不泄漏 `/vault` 事实，也不借道 `/vault` 探测到 `/public-2` |
| `private_package_caps_imported_rule_and_fact` | `/d0` 显式 `import` 了 `/p`（`PRIVATE` 包），`/p` 内对象标 `PUBLIC` | `CollectUnionEvalInputs` 严格过滤掉 `/p` 内全部规则与事实（硬封闭壳不可绕过） |
| `cycle_in_peer_links_terminates_deterministically` | `/a <-> /b <-> /c <-> /a` 形成跨目录环路（3 跳内反复回环） | BFS 已访问集合去重，零死循环，输出顺序 100% 确定性 |
| `budget_cap_prevents_fact_explosion_dos` | 外部目录挂载 3000 条事实，`MaxExternalFacts = 50` | 在 50 条处确定性截断，不发生内存/CPU 爆炸 |
| `opaque_preview_json_zero_path_and_name_leak` | 将 `PreviewEntityGraphV2` 返回 JSON 序列化检查 | 整个 JSON 字符串中**绝不出现 `/hr/vault` 或机密实体名** |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（本片每个新增导出/私有函数均被 `union_eval_test.go` 覆盖，满足 `deadcode -test` 零告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
