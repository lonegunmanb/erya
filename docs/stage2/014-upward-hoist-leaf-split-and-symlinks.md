# 分片 014：单向上提（`Hoist`，严禁下移 `Demote`）、零大模型叶空间拆分搬迁与 `RO`/`RW` 软链接单宿主投影

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2.1、§2.2、§3.2。
> **前置依赖**：`009`–`013`（`CatalogState`、`SpaceState`、双门禁治理与 `PrincipleCard`）。
> **工作量预算**：`C=5, B=2, L=1 (≈1200 LOC touched), S=3, G=0 => SWU=11`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片落地空间目录树跨空间知识流动的三大核心机制（全程零运行时 LLM 调用、零双主副本脑裂）：
1. **单向上提（`Child -> Ancestor` Hoist）与硬禁下移（`Demote` 拦截）（`hoist.go`）**：
   - 允许随时将子空间的实体身份锚点 + **显式勾选的公共基准声明**上提到任意严格祖先空间，并通过 `BuildChildBaselineSnapshot` 打包为只读 `BaselineFact` 向下透传，保证原空间与兄弟空间推理链 100% 不断裂，且子空间未勾选的私密细节绝不连带泄漏到父空间；
   - **任何企图从祖先空间向子孙空间下移（`Ancestor -> Child`）或向非祖先平行分支直接 Hoist 的请求，一律硬拒绝（`ErrDemotionForbidden` / `ErrInvalidHoistTarget`）**；
   - 严格遵守跨目录双门禁（若祖先目录为 `REVIEW_REQUIRED` 且发起者为 `AGENT`，在祖先空间生成待批注 `PendingRevision` 而非越权直改公共基准）。
2. **零大模型确定性叶空间拆分搬迁（`leaf_split.go`）**：
   - 当早期混装的默认叶空间（如 `/general`）按 `SourceID` 或谓词路由表拆分为 `/residential` 与 `/commercial` 时：**所有生效与历史 `Tombstone` 撤回墓碑强制跟随其目标观测/声明迁往同一新空间**（绝不因分家让已撤回谣言“死而复生”！）；跨目标空间的 `SAME_AS` 实锤共享实体自动顺势上提至最近公共祖先；跨界弱候选边 `POSSIBLY_SAME` 自动剪断记录。
3. **`RO` / `RW` 飞线软链接防环、写穿预检、脱敏投影与断链撤回（`symlink.go`）**：
   - 在 `CatalogState` 维护单跳直连宿主软链接表（禁自链、禁祖先/子孙冗余链、**禁软链接套软链接 `A -> B -> C`**）；
   - 提供供 L3 控制面直连宿主路由前调用的 `ResolveWriteThroughTarget`（校验 `Active`、`Mode == RW`、`SymlinkEpoch` 围栏及 `ViaSpace` 入口门禁）；
   - 宿主通过 `BuildSymlinkProjection` 生成经宿主 `PrincipleCard` 白名单过滤的只读投影快照推送至订阅方 `SymlinkProjections[linkID]`；`UnlinkSymlink` 时递增 `SymlinkEpoch`、清空对应投影并自动重算订阅方撤回波及收据！

---

## 2. 精确文件清单（共 6 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加上提/禁下移、叶空间拆分与软链接错误哨兵 |
| Modify | `internal/domain/catalog.go` | `domain` | 为 `CatalogState` 增加 `Symlinks map[string]SymlinkDef` 字段并同步补齐 `Clone()` |
| Create | `internal/domain/hoist.go` | `domain` | `HoistEntityReq`、`HoistResult`、`BuildChildBaselineSnapshot`、`PlanAndApplyHoist` |
| Create | `internal/domain/leaf_split.go` | `domain` | `LeafSplitPlan`、`LeafSplitResult`、`SplitLeafSpace`（墓碑同行 + 共享实体自动上提） |
| Create | `internal/domain/symlink.go` | `domain` | `SymlinkMode`、`SymlinkDef`、`RegisterSymlink`、`RedirectSymlinksAfterHoist`、`ResolveWriteThroughTarget`、`BuildSymlinkProjection`、`ApplySymlinkProjection`、`UnlinkSymlink` |
| Create | `internal/domain/space_flow_test.go` | `domain_test` | 上提与禁下移、`/general` 无损分家、软链接写穿/脱敏投影/断链撤回与 `TestSpaceFlow_Adversarial` |

---

## 3. 保姆级实现细则（含 `CatalogState` 增量字段与防踩坑细则）

### 3.1 追加错误哨兵（`errors.go`）与 `CatalogState` 精确扩展（`catalog.go`）

在 `errors.go` 追加：
```go
var (
	ErrDemotionForbidden  = errors.New("domain: downward entity demotion from ancestor to descendant is forbidden")
	ErrInvalidHoistTarget = errors.New("domain: hoist target must be a strict ancestor space")
	ErrInvalidSplitPlan   = errors.New("domain: invalid leaf space split plan")
	ErrInvalidSymlink     = errors.New("domain: invalid or chained symlink definition")
	ErrSymlinkReadOnly    = errors.New("domain: symlink is READ_ONLY and forbids write-through")
	ErrStaleSymlinkEpoch  = errors.New("domain: stale or unlinked symlink epoch")
)
```

在 `catalog.go` 的 `CatalogState` 中增加 1 个字段，**并务必在 `CatalogState.Clone()` 中深拷贝该 Map**：
```go
type CatalogState struct {
	Spaces        map[string]SpaceNode    `json:"spaces"`
	AgentCeilings map[string]AgentCeiling `json:"agent_ceilings,omitempty"`
	Symlinks      map[string]SymlinkDef   `json:"symlinks,omitempty"` // key = LinkID
}
```

---

### 3.2 `internal/domain/hoist.go` 单向上提与公共基准透传

```go
type HoistEntityReq struct {
	CanonicalEntityID string   `json:"canonical_entity_id"` // 子空间内的规范提及/实体 ID
	GlobalAnchorID    string   `json:"global_anchor_id"`    // 上提后的稳定锚点 ID，如 "anchor:client_zhang"
	SelectedClaimIDs  []string `json:"selected_claim_ids,omitempty"` // 显式勾选随之上提为公共基准的声明（未勾选的留在原空间！）
	Summary           string   `json:"summary"`
}

type HoistResult struct {
	Outcome         ApplyOutcome     `json:"outcome"` // COMMITTED 或在祖先空间 QUEUED_FOR_REVIEW
	AncestorPending *PendingRevision `json:"ancestor_pending,omitempty"`
	ExportedFacts   []BaselineFact   `json:"exported_facts,omitempty"`
}

func BuildChildBaselineSnapshot(ancestorOntologies []OntologyLayer, ancestor SpaceState) ([]BaselineFact, error)

func PlanAndApplyHoist(
	cat CatalogState,
	ancestorParentOntologies []OntologyLayer,
	child SpaceState,
	ancestor SpaceState,
	principal protocol.CallerPrincipal,
	req HoistEntityReq,
) (nextChild SpaceState, nextAncestor SpaceState, res HoistResult, err error)
```
- **硬拦截下移与平行误提**：
  - 若 `ancestor.SpacePath == child.SpacePath` 或 `IsStrictAncestor(child.SpacePath, ancestor.SpacePath)` → **立即返回 `ErrDemotionForbidden`**！
  - 若 `!IsStrictAncestor(ancestor.SpacePath, child.SpacePath)` → 返回 `ErrInvalidHoistTarget`！
- **只提锚点与勾选属性，不端私密老底**：
  - 在 `ancestor` 构造仅包含共享锚点提及与 `SelectedClaimIDs`（其源 `Observation` 必须当前有效且拥有独立根，仅复制脱敏摘要或被选声明，不把原空间未勾选的私密声明拷上去）的 `WriteMutation`；
  - 入口门禁校验 `child`（若 `principal.Kind == PrincipalAgent` 且 `EffectiveAgentMode(cat, child.SpacePath) == AgentModeReadOnly` 则拒绝），落账门禁走 `ApplySpaceMutation` 提交到 `ancestor`：
    - 若 `ancestor` 为 `REVIEW_REQUIRED` 且发起者为 `AGENT`：返回 `OutcomeQueuedForReview`（`child` 暂不改写，等祖先人类批注通过后再刷快照）；
    - 若在 `ancestor` 直接 `OutcomeCommitted`：在 `child` 将对应提及簇的 `HoistedAnchor` 设为 `req.GlobalAnchorID`，并调用 `BuildChildBaselineSnapshot` 刷新 `child.InheritedBaseline`（仅导出 `ancestor` 中谓词带 `TermDef.PublicBaseline == true` 或带 `HoistedAnchor` 且 `Status == StatusSupported` 的事实，自动合并 `ancestor.InheritedBaseline` 实现多层向下传递！）。

---

### 3.3 `internal/domain/leaf_split.go` 零大模型叶空间拆分

```go
type LeafSplitPlan struct {
	TargetSpacePaths []string          `json:"target_space_paths"`         // 至少 2 个已创建的目标叶空间路径
	RouteBySourceID  map[string]string `json:"route_by_source_id"`         // SourceID -> targetSpacePath
	DefaultTarget    string            `json:"default_target,omitempty"`   // 未命中 SourceID 时的兜底目标空间（为空则有未命中项时报错 Fail-Closed）
}

type LeafSplitResult struct {
	TargetStates      map[string]SpaceState `json:"target_states"`
	SharedAncestor    SpaceState            `json:"shared_ancestor"`
	HoistedAnchors    []string              `json:"hoisted_anchors,omitempty"`
	MovedTombstoneIDs []string              `json:"moved_tombstone_ids,omitempty"`
	PrunedWeakLinkIDs []string              `json:"pruned_weak_link_ids,omitempty"`
}

func SplitLeafSpace(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	src SpaceState,
	targets map[string]SpaceState,
	sharedAncestor SpaceState,
	admin protocol.CallerPrincipal,
	plan LeafSplitPlan,
) (LeafSplitResult, error)
```
- 要求 `admin.IsHumanGovernanceAuthorized()`，且 `sharedAncestor.SpacePath` 是所有 `TargetSpacePaths` 的公共祖先；请将 `SplitLeafSpace` 拆分为 3 个 `< 45` 行私有纯辅助函数（`routeObservationsAndClaims`、`partitionLinksAndHoistShared`、`migrateTombstonesAndAdvanceSeq`）以严守 `funlen <= 80`：
  1. 属于该 `Observation` 的 `ScopedMention` 与 `Claim` 随该 `Observation` 迁入 `dest`；
  2. 两端提及落在同一 `dest` 的 `MentionLink` 迁入 `dest`；两端跨越不同目标空间的 `POSSIBLY_SAME` 剪断记入 `PrunedWeakLinkIDs`；两端跨越不同目标空间的有效 `SAME_AS` 连通簇自动生成稳定共享锚点 `anchor:split:<canonicalID>` 上提至 `sharedAncestor` 并刷新各目标空间的 `InheritedBaseline`；
  3. **墓碑强制同行与序号推进铁律**：遍历 `src.Ledger.Tombstones`（不动点迭代以覆盖“撤回墓碑的反撤回墓碑”），凡指向已迁入 `dest` 的 `Observation`、`Claim`、`MentionLink` 或 `Tombstone` 的墓碑，**100% 同步迁入同一个 `dest`**；迁移完毕后将每个目标空间的 `dest.NextSeq` 推进至 `max(dest.NextSeq, maxMigratedSeq+1)`，避免拆分后新写入与历史序号碰撞！

---

### 3.4 `internal/domain/symlink.go` `RO` / `RW` 软链接与单宿主投影

```go
type SymlinkMode string

const (
	SymlinkRO SymlinkMode = "RO"
	SymlinkRW SymlinkMode = "RW"
)

type SymlinkDef struct {
	LinkID            string      `json:"link_id"`
	ViaSpacePath      string      `json:"via_space_path"`  // 挂载软链接的订阅空间 B
	HostSpacePath     string      `json:"host_space_path"` // 持有单一真身账本的宿主空间 A
	EntityID          string      `json:"entity_id"`       // 共享的目标规范实体/锚点 ID
	Mode              SymlinkMode `json:"mode"`
	AllowedPredicates []string    `json:"allowed_predicates,omitempty"` // 为空时仅投影宿主 PublicBaseline 谓词
	Epoch             uint64      `json:"epoch"`
	Active            bool        `json:"active"`
	ApprovedByUser    string      `json:"approved_by_user"`
}

func RegisterSymlink(cat CatalogState, approver protocol.CallerPrincipal, def SymlinkDef) (CatalogState, error)
func RedirectSymlinksAfterHoist(cat CatalogState, oldHostPath, newAncestorHostPath, oldEntityID, newAnchorID string) CatalogState
func ResolveWriteThroughTarget(cat CatalogState, viaSpacePath, linkID string, expectedEpoch uint64, caller protocol.CallerPrincipal) (SymlinkDef, error)
func BuildSymlinkProjection(hostOnto EffectiveOntology, host SpaceState, link SymlinkDef) ([]BaselineFact, error)
func ApplySymlinkProjection(via SpaceState, linkID string, facts []BaselineFact) SpaceState
func UnlinkSymlink(cat CatalogState, viaOnto EffectiveOntology, via SpaceState, actor protocol.CallerPrincipal, linkID string) (CatalogState, SpaceState, []string, error)
```
- `RegisterSymlink` 三条防线：① `approver.IsHumanGovernanceAuthorized()` 且对 `HostSpacePath` 与 `ViaSpacePath` 均拥有 `PermGovern`；② `HostSpacePath` 与 `ViaSpacePath` 均存在、互不相等且**互不为祖先/子孙**（祖先/子孙直接走目录继承/Hoist，无需飞线）；③ **禁套娃与防环**：`HostSpacePath` 中针对同一 `EntityID` 不得本身又是软链接订阅方（确保直指唯一真实宿主！）。
- `RedirectSymlinksAfterHoist`：当原宿主将实体上提到 `newAncestorHostPath` 时，遍历活跃软链接——若 `newAncestorHostPath` 已经是 `link.ViaSpacePath` 的祖先（自然继承可见了），自动消解关闭该软链接（`Active = false, Epoch++`）；否则自动将 `HostSpacePath` 重定向至 `newAncestorHostPath`（`EntityID = newAnchorID, Epoch++`）。
- `ResolveWriteThroughTarget`：校验 `link.Active`（否则 `ErrStaleSymlinkEpoch`）、`link.ViaSpacePath == viaSpacePath`、`link.Mode == SymlinkRW`（`RO` 报 `ErrSymlinkReadOnly`）、`link.Epoch == expectedEpoch`（不匹配报 `ErrStaleSymlinkEpoch`）、调用者对两边均有 `PermWrite`，且若调用者为 `AGENT` 则 `EffectiveAgentMode(cat, viaSpacePath) != AgentModeReadOnly`。
- `BuildSymlinkProjection(hostOnto, host, link)`：要求 `link.Active`（否则 `ErrStaleSymlinkEpoch`）；在 `host` 上执行 `EvaluateSpace`，**仅筛选 `Status == StatusSupported` 且 `slices.Contains(fact.Args, link.EntityID)`（绝不泄漏宿主中其他无关实体的事实！）**的事实；谓词白名单规则：若 `len(link.AllowedPredicates) > 0` 则仅保留命中 `AllowedPredicates` 的谓词（且对非 `PublicBaseline` 谓词须通过 `hostOnto` 的 `PrincipleCard` `Purpose: "symlink_projection"` 校验），否则默认仅保留 `TermDef.PublicBaseline == true` 的谓词。
- `UnlinkSymlink`：要求 `actor.IsHumanGovernanceAuthorized()` 且对 **`link.HostSpacePath` 或 `link.ViaSpacePath` 任意一方**拥有 `PermGovern`（允许任一方人类管理员单边断链止损！）；将 `link.Active = false`、`link.Epoch++`，删除 `via.SymlinkProjections[linkID]`，对 `via` 重跑 `EvaluateSpace` + `ReconcileInquiriesAndReceipts`，返回自动转为 `NeedsReview` 的 `flaggedReceiptIDs`！

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestHoist_MonotonicUpwardSelectiveAttributesAndForbidsDemotion`：`/sales/pudong` 将客户锚点与公开偏好上提到 `/sales`，私密通话摘录留在 `/sales/pudong` 不外泄，兄弟 `/sales/xuhui` 通过 `BuildChildBaselineSnapshot` 立即推导出关联结论；企图从 `/sales` 下移回 `/sales/pudong` 立即报 `ErrDemotionForbidden`；
2. `TestSplitLeafSpace_TombstonesTravelWithTargetsZeroResurrection`：`/general` 含住宅与商业混合观测及 1 条已撤回商业谣言 + 1 个跨界 `SAME_AS` 共享物业实体；拆分为 `/residential` 与 `/commercial` 后，断言已撤回谣言在 `/commercial` 中仍为 `WITHDRAWN`（绝未复活！），共享物业实体自动上提至 `/`；
3. `TestSymlink_WriteThroughGuardDesensitizedProjectionAndUnlinkRetract`：建立 `/overseas/sg` 到 `/china/pudong` 的 `RW` 软链接，验证 `RO` 拒绝写穿、过期 `Epoch` 拒绝写穿、投影仅含授权谓词，执行 `UnlinkSymlink` 后 `/overseas/sg` 依赖该投影的派生结论自动撤回且关联 `JudgmentReceipt` 被标为 `NeedsReview`；
4. `TestSpaceFlow_Adversarial`：覆盖软链接套娃 `C -> B -> A` 被拒、宿主上提至公共祖先时软链接自动消解、`AGENT` 向 `REVIEW_REQUIRED` 父目录发起 Hoist 进入父目录待审队列不越权直改。

```powershell
go run ./scripts/check-go-quality.go
```
