# 切片 034：L1 关系计距范围收集器（`ROOTS`/`DIRECTORY`）、有界读 SPI、`SnapshotManifest` 与哑对象图预览

> **所属阶段**：Stage 6（v2 五维正交重构）  
> **SWU 预算**：`C=3 + B=3 + L=1 + S=3 + G=0 = 10`（M，严格 `<= 12`）  
> **前置依赖**：切片 `032`、`033`

---

## 1. 目标与边界

将原 034 拆解为“**范围收集（本片 `034`）** + **双极性联合求值（下片 `035`）**”两步。本片落地**距离与目录解耦**、**I/O 层有界读取 SPI** 与**零信息哑对象图预览**：
1. **双范围模式（`ScopeMode`）与按真实关系计跳（`CE-01` 核心不变量）**：
   - `ScopeModeRoots`（`ROOTS`）：接收 1+ 个稳定 `EntityID`（空列表严格拒绝，**绝不自动扩为整目录**；无权与不存在的根返回不可区分错误 `ErrEntityNotFound`）；
   - `ScopeModeDirectory`（`DIRECTORY`）：显式选择整目录模式，同样受总预算严格约束；
   - **按关系计距（与目录无关）**：本地有效关系与已获批跨目录 `PeerLinkActive` 绑定关系**均计 `1` 跳**（默认 `N = 3` 跳，双向发现邻居，保留事实原方向与角色；多元关系按一次关系遍历计 `1` 跳）；`0` 跳仅读根的自身可见属性与显式导入数据；
   - **严格关系与边界纪律**：
     - 候选同一性（`POSSIBLY_SAME`）、负向反证声明与已撤回/失效边**绝不作为确认关系扩展邻居**；
     - 提及合并（`SAME_AS`）或拆分（`CANNOT_LINK`）使原范围快照失效（通过 `SpaceEpochs` 感知）；
     - **边界原子不偷带第 `N+1` 跳**：先按权限与有效关系选定 `SelectedEntities` 集合，再取选中实体的可见事实；仅当某事实的**全部实体参数**均可见且都在 `SelectedEntities` 内时，才注入完整原子；
     - **`imports` 纪律（`CE-02`）**：`ONTOLOGY_AND_RULES` 仅导词表规则不导事实；`ONTOLOGY_RULES_AND_FACTS` 导入的事实有明确来源记录且**默认不充当额外 BFS 起点**；未导入的邻居包绝不带入规则。
2. **I/O 层有界读取 SPI（`BoundedGraphReader`）与 `EvalBudget` / `SnapshotManifest`**：
   - 定义纯接口 `BoundedGraphReader`（在 I/O 层按稳定索引分页限流，避免领域层接收整目录 `SpaceState`）：`ReadSpaceEpochAndOntology`、`BatchReadEntityNeighbors`、`BatchReadEntityFacts`、`ReadSpaceFacts`；
   - 定义 `EvalBudget`（覆盖 `MaxHops`、`MaxVisitedEntities`、`MaxEdgesRead`、`MaxFactsRead`、`MaxRowsScanned`、`MaxPayloadBytes`、`MaxCreatedFacts`）与 `BudgetUsage`（实际统计 `RowsRead`、`PayloadBytes`、`EntitiesVisited`、`FactsLoaded`、`Truncated`、`TruncationReason`）；
   - 定义 `SnapshotManifest`（固化 `ScopeMode`、`Roots`、`ExpandHops`、`CatalogEpoch`、`SpaceEpochs`、`RuleVersions`、`Budget`、`CoverageStatus`、`InputDigest`——**无双进度游标**）。
3. **零泄漏哑对象与方案 B 全图元预览（`internal/domain/graph_preview.go`，1:1 支撑 `new-03` 统一 `◇` 与 `◉` 文法）**：
   - 在 `GraphNode` 新增 `Opaque bool`、`Label string` 与 `Visibility Visibility`（区分公开青绿 vs 内部冰蓝 `⬡`）；
   - 在 `GraphEdge` 增量新增可选元数据字段（`LinkID string`、`LinkVersion uint64`、`LinkStatus PeerLinkStatus`、`PendingSide PeerReviewSide`、`EpistemicStatus EpistemicStatus`、`RootObsIDs []string`）；
   - 在 `GraphPreviewResp` 增量新增 `StandaloneClaims []GraphClaimNode \`json:"standalone_claims,omitempty"\``（支撑 `new-03` 单实体声明 `⬡ ──▶ ◇`）与 `Observations []GraphObservationNode \`json:"observations,omitempty"\``（支撑 `◉` 依据节点、折叠计数与后续 `043` 媒体类别）；在 `GraphPreviewReq` 新增可选 `IncludeNonActiveLinks bool`；
   - 实现 `PreviewEntityGraphV2`：对不可访问邻居在 **`GraphNode` 与 `GraphEdge` 中统一替换为确定性不透明句柄 `opaque:<link_id>`**，清零 `EntityKind`/`VisibleSpaces`/`TotalDegree`/`Visibility`，绝不泄漏真实实体 ID、名称或目录路径；当 `IncludeNonActiveLinks == true` 时在直连邻域展示待审/已断开边元数据供原位审批与状态筛选，但**严禁沿非 `ACTIVE` 边或哑对象继续向外扩展下一跳**！

- **严禁触碰**：不修改现有 `EvaluateSpace` 签名（双极性联合求值留给 `035`），不改 `contracts/actors`、`internal/server`、`internal/cli`。

---

## 2. 精确文件清单

| 文件路径 | 职责 |
| :--- | :--- |
| `internal/domain/errors.go` | 新增 `ErrBudgetExceeded`、`ErrSnapshotConflict` 哨兵错误。 |
| `internal/domain/scope_collector.go` | `ScopeMode`、`ScopeRequest`、`EvalBudget`、`BudgetUsage`、`SnapshotManifest`、`BoundedGraphReader` SPI、`CollectedScope`、`CollectEvalScope(reader, cat, caller, req)`（**严禁在此文件放置带指针接收器的 `MemGraphReader`，防触发 `hookspurity [HP005]`！**）。 |
| `internal/domain/graph_preview.go` | 在 `GraphNode` 新增 `Opaque`/`Label`/`Visibility`，在 `GraphEdge` 新增 `LinkID`/`LinkVersion`/`LinkStatus`/`PendingSide`/`EpistemicStatus`/`RootObsIDs`，在 `GraphPreviewResp` 新增 `StandaloneClaims`/`Observations`，在 `GraphPreviewReq` 新增 `IncludeNonActiveLinks`，实现 **`PreviewEntityGraphV2(reader BoundedGraphReader, cat CatalogState, caller protocol.CallerPrincipal, viewerSpace string, req GraphPreviewReq) (GraphPreviewResp, error)`**（直接复用 `BoundedGraphReader` 避免整目录反序列化，统一使用 `opaque:<link_id>` 占位）。 |
| `internal/domain/mem_graph_reader_test.go` | 测试专用 `MemGraphReader`（放在 `_test.go` 中天然豁免 `hookspurity [HP005]`，供 `034`/`035` 单测复用）。 |
| `internal/domain/scope_collector_test.go` | 本片完整三层测试矩阵（落地 `CE-01` 目录重排、`CE-02` 边界与导入、`CE-03` 移动与隐私回收及预算截断校验）。 |

---

## 3. 冻结接口与范围收集契约（保姆级）

### 3.1 `ScopeRequest`、`EvalBudget` 与 `SnapshotManifest`

```go
type ScopeMode string

const (
    ScopeModeRoots     ScopeMode = "ROOTS"
    ScopeModeDirectory ScopeMode = "DIRECTORY"
)

const (
    DefaultExpandHops         = 3
    MaxExpandHops             = 6
    DefaultMaxVisitedEntities = 256
    DefaultMaxEdgesRead       = 1024
    DefaultMaxFactsRead       = 2000
    DefaultMaxPayloadBytes    = 4 << 20
)

type EvalBudget struct {
    MaxHops            *int `json:"max_hops,omitempty"` // nil -> DefaultExpandHops (3); 0 -> 仅根属性+显式导入
    MaxVisitedEntities int  `json:"max_visited_entities,omitempty"`
    MaxEdgesRead       int  `json:"max_edges_read,omitempty"`
    MaxFactsRead       int  `json:"max_facts_read,omitempty"`
    MaxRowsScanned     int  `json:"max_rows_scanned,omitempty"`
    MaxPayloadBytes    int  `json:"max_payload_bytes,omitempty"`
    MaxCreatedFacts    int  `json:"max_created_facts,omitempty"`
}

type ScopeRequest struct {
    Mode             ScopeMode  `json:"mode"`                        // 必填：ROOTS 或 DIRECTORY
    ViewerSpacePath  string     `json:"viewer_space_path"`           // 必填：本次求值视角目录（用于包可见性与 imports 解析）
    RootEntityIDs    []string   `json:"root_entity_ids,omitempty"`   // ROOTS 模式必填非空；DIRECTORY 模式必须为空
    CaseID           string     `json:"case_id,omitempty"`
    Budget           EvalBudget `json:"budget,omitempty"`
}

type SnapshotManifest struct {
    ScopeMode      ScopeMode         `json:"scope_mode"`
    ViewerSpace    string            `json:"viewer_space"`
    RootEntityIDs  []string          `json:"root_entity_ids,omitempty"`
    ExpandHops     int               `json:"expand_hops"`
    CatalogEpoch   uint64            `json:"catalog_epoch"`
    SpaceEpochs    map[string]uint64 `json:"space_epochs"`
    RuleVersions   map[string]string `json:"rule_versions,omitempty"`
    InputDigest    string            `json:"input_digest"` // 对规范化输入计算的确定性 SHA-256
    Complete       bool              `json:"complete"`
    TruncatedBy    string            `json:"truncated_by,omitempty"`
}
```

### 3.2 `BoundedGraphReader` SPI（I/O 层施压预算，领域层只消费固定返回）

```go
type EntityNeighborEdge struct {
    EdgeID            string `json:"edge_id"`
    NeighborEntityID  string `json:"neighbor_entity_id"`
    NeighborSpacePath string `json:"neighbor_space_path"`
    Predicate         string `json:"predicate"`
    OriginSpacePath   string `json:"origin_space_path"`
    ClaimID           string `json:"claim_id"`
    PeerLinkID        string `json:"peer_link_id,omitempty"`
}

type SignedFactRecord struct {
    Predicate         string   `json:"predicate"`
    Args              []string `json:"args"`
    EntityArgIndexes  []int    `json:"entity_arg_indexes,omitempty"`
    Polarity          Polarity `json:"polarity"`
    NamespacedRoots   []string `json:"namespaced_roots"` // 形如 "<origin_space>#<obs_id>"
    OriginSpacePath   string   `json:"origin_space_path"`
    ClaimID           string   `json:"claim_id"`
    PeerLinkID        string   `json:"peer_link_id,omitempty"`
}

type BoundedGraphReader interface {
    ReadSpaceEpochAndOntology(spacePath, caseID string) (epoch uint64, onto OntologyLayer, err error)
    BatchReadEntityNeighbors(entityIDs []string, maxEdges int) (edges []EntityNeighborEdge, rowsScanned int, truncated bool, err error)
    BatchReadEntityFacts(entityIDs []string, maxFacts int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
    ReadSpaceFacts(spacePath, caseID string, maxFacts int) (facts []SignedFactRecord, rowsScanned int, truncated bool, err error)
}
```
> **关键防坑**：
> 1. **`ROOTS` vs `DIRECTORY` 读法**：
>    - `ROOTS` 模式仅按 `entityIDs` 调 `BatchReadEntityNeighbors` / `BatchReadEntityFacts`，**绝不扫描无关同目录事实**（直接满足 `CE-02` 与 `CE-08`）；
>    - `DIRECTORY` 模式先调 `ReadSpaceFacts(viewerSpace, caseID, remainingFacts)` 加载本目录可见事实与种子实体，再按 `MaxHops`（若 `> 0`）沿活跃关系扩展并在总预算内截断；`ONTOLOGY_RULES_AND_FACTS` 导入包同样调用 `ReadSpaceFacts(importSpace, "", remainingFacts)`，并用该包的 `PredicateAliases` 同步重写导入事实的 `Predicate`；
> 2. **已绑定 `Claim` 的实时有效性**：遍历 `ACTIVE` `PeerLink` 时，reader 必须核验其绑定的 `(EvidenceOriginSpace, EvidenceClaimID)` 在来源账本中仍处于未撤回活跃态并提取真实命名空间根，若已撤回则同时省略该 BFS 边与事实；
> 3. **取消与超时快速传播**：`internal/domain` 受 `[HP002]` 禁止导入 `context`，因此 `BoundedGraphReader` 不传 `ctx`，但 `CollectEvalScope` 遇任何非 `nil` reader 错误必须**立刻中止并返回该原始错误**（由 `037` 的 `actorBoundedGraphReader` 持单请求 `ctx` 返回 `context.DeadlineExceeded`/`context.Canceled`）；
> 4. 任一读取触达预算上限时，立即置 `BudgetUsage.Truncated = true`、`SnapshotManifest.Complete = false` 并记录 `TruncatedBy`（绝不伪装成完整快照！）。

---

## 4. 绵密测试矩阵（`internal/domain/scope_collector_test.go`，红灯先行 TDD）

### 4.1 主流程测试（Happy Path）
1. `TestScopeCollector_CE01_DirectoryRearrangementInvariance`（**`CE-01`**）：构造 `Jordan -> 账户 -> 事务所`，保持可见性与规则不变，分别放入 **1 个、2 个、3 个目录**：验证 `ROOTS(Jordan), hops=1` 仅选中 `{Jordan, 账户}`，`hops=2` 选中 `{Jordan, 账户, 事务所}`，三种目录摆法选出的实体集合、事实集合与 `InputDigest`（规范化后）完全等价！
2. `TestScopeCollector_CE02_ZeroHopsAndImportModes`（**`CE-02`**）：根无可见邻居、同目录塞入 5000 条无关事实；验证 `ONTOLOGY_AND_RULES` + `hops=0` 仅加载根自身属性、零加载同目录无关事实；验证 `ONTOLOGY_RULES_AND_FACTS` 导入事实被记录但绝不隐式扩大 BFS 起点。
3. `TestScopeCollector_MultiAryRelationBoundary_NoHopNPlusOneLeak`：存在三元关系 `transfer(A, B, C)`，范围仅含 `{A, B}` 不含 `C` -> 该三元事实不作为完整原子注入，绝不借边界偷带第 `N+1` 跳 `C`。
4. `TestPreviewEntityGraphV2_OpaqueStubReplacesNodeAndEdgeIDs`：无权跨目录邻居在 `GraphNode` 与 `GraphEdge` 中均替换为 `opaque:<link_id>`，零泄漏真实实体 ID、名称与目录路径。

### 4.2 典型错误流程测试（Typical Error Paths）
1. `TestScopeCollector_EmptyRootsRejectedNeverExpandsToDirectory`：`Mode=ROOTS` 且 `RootEntityIDs` 为空，严格返回 `ErrInvalidInput`（绝不静默扩为整目录）。
2. `TestScopeCollector_InvalidModeOrNegativeOrExcessiveHops`：未知 `Mode`、`MaxHops < 0` 或 `> MaxExpandHops` 均返回 `ErrInvalidInput`。
3. `TestScopeCollector_UnconfirmedEdgesIgnored`：`POSSIBLY_SAME`、负向反证边、`PENDING_SOURCE`/`PENDING_TARGET`/`REJECTED`/`REVOKED` 边均不触发 BFS 邻居扩展。

### 4.3 对抗性与安全边缘测试（`TestScopeCollector_Adversarial`）
| 用例名 | 攻击 / 边缘场景 | 必须通过的安全断言 |
| :--- | :--- | :--- |
| `unauthorized_and_nonexistent_root_indistinguishable` | `Mode=ROOTS` 分别传入 `/vault` 中存在的机密实体与完全不存在的 ID | 两者返回完全相同的错误（`ErrEntityNotFound`），零存在性探测侧信道 |
| `opaque_stub_blocks_transitive_hop_leak` | `A -> B(移入/vault) -> C(公开)` 2 跳链路 | 在 `B` 处立刻截断，不泄漏 `B`，也不借道 `B` 触达 `C` |
| `ce03_moved_to_private_cannot_be_read_from_old_locator` | 实体移入 `PRIVATE`/`VaultFence` 目录后，旧 `FactLocator` 仍指向原公开目录 | 读取时重验实体当前治理目录权限，**100% 阻断读取** |
| `non_imported_neighbor_rules_never_loaded` | 通过活跃 `PeerLink` 触达的外部目录定义规则但未被 `imports` | `CollectedScope.Ontology.Rules` 绝不含该外部目录规则 |
| `budget_truncation_marks_manifest_incomplete` | 设 `MaxFactsRead = 5`，外部有 50 条事实 | `Manifest.Complete == false`、`TruncatedBy == "max_facts_read"`，且停止额外 I/O 扫描 |
| `cycle_in_relations_terminates_deterministically` | 本地与跨目录混合环路 `A <-> B <-> C <-> A` | 零死循环，输出排序与 `InputDigest` 100% 确定性 |

---

## 5. 验收门禁

1. `go test -race -count=1 ./internal/domain/...` 全绿（所有新增函数均有单测覆盖，零 `deadcode -test` 告警）；
2. `go run ./scripts/check-go-quality.go` 全量通过。
