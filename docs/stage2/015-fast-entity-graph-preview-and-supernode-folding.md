# 分片 015：毫秒级实体关联图预览（`< 5ms` What-Links-Here）、超级节点折叠与防探测 `restricted_refs`

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2.3。
> **前置依赖**：`009`–`014`（`CatalogState`、`SpaceState`、双主体权限与 LCA/上提模型）。
> **工作量预算**：`C=3, B=2, L=1 (≈1100 LOC touched), S=2, G=0 => SWU=8`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

当 Agent 准备消歧整理某个实体或决定“该留在本地、该飞软链接、还是该上提到哪一层目录”时，必须能在 **`< 5ms`** 内预览所有与该实体关联的邻域子图与跨空间波及面，同时严防超级中心节点（如“上海市”连接 10,000 条边）引发 2 跳扇出爆炸，并严防通过 `restricted_refs` 刺探无权知晓的绝密实体：
1. **双索引加速（`adjacency.go`）**：
   - 在 `SpaceState` 维护双向实体邻接表 `AdjacencyIndex`（覆盖多元声明中任意两个角色实体的双向边，以及 `POSSIBLY_SAME` 候选消歧边，全部去重排序）；
   - 在 `CatalogState` 维护跨空间实体足迹索引 `EntityFootprints map[string][]FootprintEntry`，无需全树广播扫描即可 `O(1)` 查出某实体出现在哪些空间。
2. **超级节点折叠、LCA 上提顾问与防侧信道 `restricted_refs`（`graph_preview.go`）**：
   - 遇到总度数超过阈值（默认 `50`）的邻居节点，自动折叠为 `FoldedSuperNode: true` + `TotalDegree` 摘要，阻断第 2 跳展开；
   - **防侧信道安全红线（`architecture-contract.md` §2.3）**：若调用方对包含该 `EntityID` 的**所有**空间均无 `PermRead`，必须直接返回 `ErrEntityNotFound`（`RestrictedRefs` 绝不泄漏！）；**仅当调用方对至少 `1` 个包含该实体的空间拥有 `PermRead` 时**，才将其他无权访问空间的引用计数汇总为 `RestrictedRefs: N`（隐藏私密空间路径与边内容）并将 `HoistBlockedByRestrictedRefs` 置为 `true`！

---

## 2. 精确文件清单（共 10 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加 `ErrEntityNotFound` 错误哨兵 |
| Modify | `internal/domain/catalog.go` | `domain` | 为 `CatalogState` 增加 `EntityFootprints map[string][]FootprintEntry` 并补齐 `Clone()` |
| Modify | `internal/domain/space_state.go` | `domain` | 为 `SpaceState` 增加 `Adjacency AdjacencyIndex` 并补齐 `Clone()` |
| Modify | `internal/domain/governance.go` | `domain` | 在 `ApplySpaceMutation`/`ReviewPendingRevision`/`RollbackAgentBatch` 落账后刷新 `state.Adjacency` |
| Modify | `internal/domain/hoist.go` | `domain` | 在 `PlanAndApplyHoist` 落账后刷新 `child`/`ancestor` 的 `Adjacency` |
| Modify | `internal/domain/leaf_split.go` | `domain` | 在 `SplitLeafSpace` 拆分后刷新各目标空间与祖先的 `Adjacency` |
| Modify | `internal/domain/symlink.go` | `domain` | 在 `UnlinkSymlink` 后刷新 `via.Adjacency`；在 `ApplySymlinkProjection` 中清空 `via.Adjacency = AdjacencyIndex{}` 触发下一次预览重建 |
| Create | `internal/domain/adjacency.go` | `domain` | `AdjacencyEdge`、`AdjacencyIndex`、`FootprintLinkKind`、`FootprintEntry`、`RebuildSpaceAdjacency`、`SyncCatalogFootprint` |
| Create | `internal/domain/graph_preview.go` | `domain` | `GraphPreviewReq`、`GraphNode`、`GraphEdge`、`HoistRecommendation`、`GraphPreviewResp`、`PreviewEntityGraph` |
| Create | `internal/domain/graph_preview_test.go` | `domain_test` | `10,000` 边超级节点 `< 5ms` 基准断言、`restricted_refs` 零侧信道测试、LCA 顾问与 `TestGraphPreview_Adversarial` |

---

## 3. 保姆级实现细则（全确定性排序、零 Map 迭代抖动！）

### 3.1 `adjacency.go` 双向邻接与跨空间足迹结构

在 `errors.go` 追加：
```go
var ErrEntityNotFound = errors.New("domain: entity not found in any readable space")
```

```go
type AdjacencyEdge struct {
	FromEntity   string `json:"from_entity"`
	ToEntity     string `json:"to_entity"`
	Predicate    string `json:"predicate"` // POSSIBLY_SAME 候选边固定用 "$possibly_same"
	FromRoleIdx  int    `json:"from_role_idx"`
	ToRoleIdx    int    `json:"to_role_idx"`
	IsCandidate  bool   `json:"is_candidate,omitempty"`
}

type AdjacencyIndex struct {
	EntityKinds       map[string]string          `json:"entity_kinds,omitempty"`
	NeighborsByEntity map[string][]AdjacencyEdge `json:"neighbors_by_entity,omitempty"` // 每个切片按 (ToEntity, Predicate, FromRoleIdx, ToRoleIdx) 严格排序去重
	DegreeByEntity    map[string]int             `json:"degree_by_entity,omitempty"`
}

func (a AdjacencyIndex) Clone() AdjacencyIndex

type FootprintLinkKind string

const (
	FootprintNative          FootprintLinkKind = "NATIVE"
	FootprintHoistedBaseline FootprintLinkKind = "HOISTED_BASELINE"
	FootprintSymlinkRO       FootprintLinkKind = "SYMLINK_RO"
	FootprintSymlinkRW       FootprintLinkKind = "SYMLINK_RW"
)

type FootprintEntry struct {
	SpacePath string            `json:"space_path"`
	LinkKind  FootprintLinkKind `json:"link_kind"`
	EdgeCount int               `json:"edge_count"`
}

func RebuildSpaceAdjacency(onto EffectiveOntology, state SpaceState) AdjacencyIndex
func SyncCatalogFootprint(cat CatalogState, state SpaceState) CatalogState
```
- **`RebuildSpaceAdjacency` 跳过标量角色**：对照 `onto.Terms[pred].Roles`，仅对非标量实体角色（`EntityKind != "" && EntityKind != "string"`）建立两两双向邻接边，避免把 `"true"`/`"south"` 等标量字面量误建成假实体中心节点；
- **防过期缓存刷新**：在 `governance.go`、`hoist.go`、`leaf_split.go` 与 `UnlinkSymlink` 落账后直接调用 `state.Adjacency = RebuildSpaceAdjacency(onto, state)`；在未携带 `onto` 的 `ApplySymlinkProjection` 中将 `via.Adjacency = AdjacencyIndex{}` 置空失效，由 `PreviewEntityGraph` 遇到空索引时按需重算。

---

### 3.2 `graph_preview.go` `< 5ms` 预览与上提建议算法

```go
const DefaultSuperNodeDegreeThreshold = 50
const DefaultMaxPreviewHops = 2

type HoistRecommendation string

const (
	RecommendKeepLocal            HoistRecommendation = "KEEP_LOCAL"
	RecommendCreateSymlink        HoistRecommendation = "CREATE_SYMLINK"
	RecommendHoistToLCA           HoistRecommendation = "HOIST_TO_LCA"
	RecommendBlockedByPermissions HoistRecommendation = "BLOCKED_BY_RESTRICTED_REFS"
)

type GraphPreviewReq struct {
	EntityID                 string `json:"entity_id"`
	MaxHops                  int    `json:"max_hops,omitempty"`                   // <=0 默认 2，上限钳制为 2
	SuperNodeDegreeThreshold int    `json:"super_node_degree_threshold,omitempty"` // <=0 默认 50
}

type GraphNode struct {
	EntityID        string   `json:"entity_id"`
	EntityKind      string   `json:"entity_kind,omitempty"`
	VisibleSpaces   []string `json:"visible_spaces"`
	TotalDegree     int      `json:"total_degree"`
	FoldedSuperNode bool     `json:"folded_super_node,omitempty"`
}

type GraphEdge struct {
	SpacePath   string `json:"space_path"`
	FromEntity  string `json:"from_entity"`
	ToEntity    string `json:"to_entity"`
	Predicate   string `json:"predicate"`
	IsCandidate bool   `json:"is_candidate,omitempty"`
}

type GraphPreviewResp struct {
	RootEntityID                 string              `json:"root_entity_id"`
	Nodes                        []GraphNode         `json:"nodes"` // 按 EntityID 排序
	Edges                        []GraphEdge         `json:"edges"` // 按 (SpacePath, FromEntity, ToEntity, Predicate) 排序
	VisibleFootprints            []FootprintEntry    `json:"visible_footprints"`
	RestrictedRefs               int                 `json:"restricted_refs"`
	HoistBlockedByRestrictedRefs bool                `json:"hoist_blocked_by_restricted_refs"`
	RecommendedLCA               string              `json:"recommended_lca,omitempty"`
	AffectedSiblingSpaces        int                 `json:"affected_sibling_spaces"`
	Recommendation               HoistRecommendation `json:"recommendation"`
}

func PreviewEntityGraph(
	cat CatalogState,
	spaces map[string]SpaceState,
	principal protocol.CallerPrincipal,
	req GraphPreviewReq,
) (GraphPreviewResp, error)
```

精确执行步骤：
1. 校验 `principal.Validate()` 与 `strings.TrimSpace(req.EntityID) != ""`；
2. 查 `footprints := cat.EntityFootprints[req.EntityID]`，按 `EffectivePermissions(cat, principal, fp.SpacePath).Has(PermRead)` 将足迹切分为 `visibleFootprints` 与 `restrictedCount`：
   - **若 `len(visibleFootprints) == 0`**：**无论 `restrictedCount` 是 `0` 还是 `10`，一律返回 `GraphPreviewResp{}, ErrEntityNotFound`**（零侧信道探测泄漏！）；
3. 在可读空间集合上做受限 BFS（最多 `MaxHops` 跳，`1 <= MaxHops <= 2`；**所有 `GraphNode.TotalDegree`（含根节点）仅统计调用方可读空间内的度数总和，绝不计入无权空间度数**）：
   - 根节点（第 0 跳 `req.EntityID`）始终展开其直接邻居（若根节点自身也是超节点，第 1 跳最多截取前 `threshold` 条确定性排序边并标 `FoldedSuperNode: true`）；
   - 对第 1 跳邻居 `nbr`：统计其在可读空间内的总度数 `deg`；若 `deg > threshold`，将其标为 `FoldedSuperNode: true, TotalDegree: deg`，**不再展开其第 2 跳邻居**！
4. 计算上提建议 `Recommendation`：
   - 若 `restrictedCount > 0`：`HoistBlockedByRestrictedRefs = true`，`Recommendation = RecommendBlockedByPermissions`；
   - 否则若仅出现在 `1` 个可读空间：`RecommendedLCA = visibleSpaces[0]`，`Recommendation = RecommendKeepLocal`；
   - 否则求 `lca := LowestCommonAncestor(visibleSpaces)`，统计 **`cat.Spaces` 中满足 `IsStrictAncestor(lca, p) && !slices.Contains(visibleSpaces, p)` 的空间个数作为 `AffectedSiblingSpaces`（恒 `>= 0`！）**：若 `lca == "/"` 且 `AffectedSiblingSpaces >= 3`（远房跨大区局部共享，上提根部波及过广）建议 `RecommendCreateSymlink`，否则建议 `RecommendHoistToLCA`！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestPreviewEntityGraph_Under5msWith10000EdgeSuperNodeHub`：构造中心超节点 `"city:shanghai"` 挂载 `10,000` 个无关房源节点，目标客户 `"client:vip_1"` 同时连着 `"city:shanghai"` 与另一位担保人 `"person:guarantor"`；运行 2 跳 `PreviewEntityGraph` 断言：`"city:shanghai"` 被自动折叠（`FoldedSuperNode == true, TotalDegree == 10001`），结果仅含客户、上海摘要、担保人及其 2 跳节点（绝不拉出 10,000 套无关房源！），且单次预览耗时在现代 CPU 上 **`< 5ms`**（为防极端 CI 抖动，测试内可做 20 次平均耗时 `< 5ms` 断言）；
2. `TestPreviewEntityGraph_ZeroSideChannelAndRestrictedRefsGate`：
   - 实体 `"secret:proj_x"` 仅存在于 `/internal/hr`（`VaultFence: true`）：普通销售 `user:bob` 调 `PreviewEntityGraph` 得到 `ErrEntityNotFound`（完全无法区分该实体不存在还是无权限！）；
   - 跨界实体 `"person:candidate_z"` 同时出现在 `/sales/pudong`（`bob` 可读）与 `/internal/hr`（`bob` 不可读）：`bob` 调预览可见 `/sales/pudong` 的边，看不见 `/internal/hr` 的空间名和边，同时收到 `RestrictedRefs == 1`、`HoistBlockedByRestrictedRefs == true`、`Recommendation == RecommendBlockedByPermissions`；
3. `TestPreviewEntityGraph_LCAVsSymlinkAdvisor`：同大区 `/china/sh/pudong` 与 `/china/sh/xuhui` 共享实体推荐 `HOIST_TO_LCA`（`/china/sh`）；跨洲远房 `/china/sh/pudong` 与 `/overseas/sg/marina`（根 `/` 下存在大量其他兄弟目录）推荐 `CREATE_SYMLINK`；
4. `TestGraphPreview_Adversarial`：覆盖 `POSSIBLY_SAME` 候选边显示 `IsCandidate: true`、三元谓词角色两两双向可达、多次调用返回的 `Nodes` 与 `Edges` 顺序 100% 稳定零抖动。

```powershell
go run ./scripts/check-go-quality.go
```
