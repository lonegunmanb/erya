# 分片 011：不可篡改证据账本、`2P-Set` 乱序撤回森林、同源转载独立根折叠与可逆 `ScopedMention` 聚类

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §1、§2.1。
> **前置依赖**：`009`（`CallerPrincipal` 校验与空间路径）、`010`（`EffectiveOntology` 词表元数校验）。
> **工作量预算**：`C=3, B=1, L=1 (≈900 LOC), S=5, G=0 => SWU=10`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片构建 `erya` 区别于 Graphiti / Drools / Foundry 的**证据地基**——不依赖大模型、可按任意乱序重放收敛的证据账本 `SpaceLedger`：
1. **只追加不可变观测与 `2P-Set` 乱序撤回树（`evidence.go` + `ledger.go`）**：`Observation` 原文摘录永久保留不可篡改；撤回统一追加 `Tombstone`，支持**孤儿撤回先于目标观测/声明到达**、**撤回观测级联撤下其名下所有声明与提及连接**、**对墓碑自身的撤回（恢复误撤项）**，以及按任意历史切面 `AsOfSeq` 查询有效集。
2. **穿透同源转载与阻断互证环路的独立根折叠（`ResolveIndependentRoots`）**：报纸、电视台、网文三篇 `HEARSAY_REPOST` 引用同一名 `FIRSTHAND_WITNESS` 时自动穿透折叠为 **`1` 个独立根源**；若两条转载相互引用（`A -> B -> A`）找不到任何独立现场记录/亲历证人，或唯一源头证人已撤回证词，独立根集合精确归 **`0`**！
3. **源级局部提及 `ScopedMention` 与可逆等价聚类（`mentions.go`）**：所有声明只绑定 `<obs_or_scope>:<local_key>` 提及（绝不在入账时破坏性合并两个“黑色箱子”！）；`POSSIBLY_SAME` 仅作候选线索保持实体分离，`SAME_AS` 用确定性并查集合并代表元，`CANNOT_LINK` 硬性阻断错并（遇到 `A == B, B == C, A != C` 三角矛盾时拒绝合并该冲突连通块并明确标记 `ConflictClusters`，撤回 `SAME_AS` 即可零损拆回原样）。

---

## 2. 精确文件清单（共 5 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加证据账本、提及与声明校验错误哨兵 |
| Create | `internal/domain/evidence.go` | `domain` | `SourceKind`、`Observation`、`ScopedMention`、`Polarity`、`Claim`、`MentionLinkKind`、`MentionLink`、`TombstoneTargetKind`、`Tombstone` |
| Create | `internal/domain/ledger.go` | `domain` | `SpaceLedger`（含值接收者 `Clone()`）、幂等乱序追加函数、`Is*Active(asOfSeq)` 与 `ResolveIndependentRoots` |
| Create | `internal/domain/mentions.go` | `domain` | `MentionResolution`、`ConflictCluster`、`ResolveCanonicalMentions`（确定性并查集 + `CANNOT_LINK` 保护） |
| Create | `internal/domain/ledger_test.go` | `domain_test` | 3:1 转载折叠、互引环路归零、乱序到达交换律验证、错并无损拆回与 `TestEvidenceLedger_Adversarial` |

---

## 3. 保姆级实现细则（防空键误并与死循环！）

### 3.1 追加错误哨兵（`errors.go`）

```go
var (
	ErrInvalidObservation = errors.New("domain: invalid observation")
	ErrInvalidMention     = errors.New("domain: invalid scoped mention")
	ErrInvalidClaim       = errors.New("domain: invalid claim")
	ErrInvalidMentionLink = errors.New("domain: invalid mention link")
	ErrInvalidTombstone   = errors.New("domain: invalid retraction tombstone")
	ErrConflictingID      = errors.New("domain: duplicate ID with conflicting payload")
)
```

---

### 3.2 `internal/domain/evidence.go` 冻结结构体

```go
type SourceKind string

const (
	SourceDirectRecord     SourceKind = "DIRECT_RECORD"     // 现场监控、结构化失物/交接登记表（独立根）
	SourceFirsthandWitness SourceKind = "FIRSTHAND_WITNESS" // 亲眼目击证词（独立根）
	SourceHearsayRepost    SourceKind = "HEARSAY_REPOST"    // 媒体报道、道听途说、二道转述（非独立根，必须穿透 CitesObsIDs）
)

type Observation struct {
	ID          string                   `json:"id"`
	SpacePath   string                   `json:"space_path"`
	SourceID    string                   `json:"source_id"`
	SourceKind  SourceKind               `json:"source_kind"`
	CitesObsIDs []string                 `json:"cites_obs_ids,omitempty"`
	Excerpt     string                   `json:"excerpt"` // 不可篡改原文依据（支持完整多字节 UTF-8 中文/标点/换行）
	Seq         uint64                   `json:"seq"`
	Author      protocol.CallerPrincipal `json:"author"`
}

type ScopedMention struct {
	ID            string `json:"id"` // 强制包含非空前缀与非空键，如 "obs_1:suitcase_b1"
	ObsID         string `json:"obs_id"`
	EntityKind    string `json:"entity_kind"`
	SurfaceText   string `json:"surface_text"`
	HoistedAnchor string `json:"hoisted_anchor,omitempty"` // 若已关联上级共享实体锚点，选代表元时优先采用
	Seq           uint64 `json:"seq"`
}

type Polarity string

const (
	PolarityPositive Polarity = "POSITIVE" // 断言某关系成立，如 received_money("D", "B1")
	PolarityNegative Polarity = "NEGATIVE" // 明确否认某关系成立，如目击者否认 D 分了钱
)

type Claim struct {
	ID            string                   `json:"id"`
	ObsID         string                   `json:"obs_id"`
	Predicate     string                   `json:"predicate"`
	ArgMentionIDs []string                 `json:"arg_mention_ids"`
	Polarity      Polarity                 `json:"polarity"`
	Seq           uint64                   `json:"seq"`
	Author        protocol.CallerPrincipal `json:"author"`
}

type MentionLinkKind string

const (
	MentionPossiblySame MentionLinkKind = "POSSIBLY_SAME" // 疑似同一物（如两处“黑色箱子”），绝不合并推理！
	MentionSameAs       MentionLinkKind = "SAME_AS"       // 有交接单等强证据支撑的等价合并
	MentionCannotLink   MentionLinkKind = "CANNOT_LINK"   // 明确排除同一物，硬阻断合并
)

type MentionLink struct {
	ID             string                   `json:"id"`
	ObsID          string                   `json:"obs_id"`
	LeftMentionID  string                   `json:"left_mention_id"`
	RightMentionID string                   `json:"right_mention_id"`
	Kind           MentionLinkKind          `json:"kind"`
	Seq            uint64                   `json:"seq"`
	Author         protocol.CallerPrincipal `json:"author"`
}

type TombstoneTargetKind string

const (
	TargetObservation TombstoneTargetKind = "OBSERVATION"
	TargetClaim       TombstoneTargetKind = "CLAIM"
	TargetMentionLink TombstoneTargetKind = "MENTION_LINK"
	TargetTombstone   TombstoneTargetKind = "TOMBSTONE" // 撤回一条误发的撤回墓碑
)

type Tombstone struct {
	ID         string                   `json:"id"`
	TargetKind TombstoneTargetKind      `json:"target_kind"`
	TargetID   string                   `json:"target_id"`
	Reason     string                   `json:"reason"`
	Seq        uint64                   `json:"seq"`
	Author     protocol.CallerPrincipal `json:"author"`
}
```

---

### 3.3 `internal/domain/ledger.go` 与 `mentions.go` 精确算法

```go
type SpaceLedger struct {
	Observations map[string]Observation   `json:"observations,omitempty"`
	Mentions     map[string]ScopedMention `json:"mentions,omitempty"`
	Claims       map[string]Claim         `json:"claims,omitempty"`
	MentionLinks map[string]MentionLink   `json:"mention_links,omitempty"`
	Tombstones   map[string]Tombstone     `json:"tombstones,omitempty"`
}

func NewSpaceLedger() SpaceLedger
func (l SpaceLedger) Clone() SpaceLedger

func AppendObservation(l SpaceLedger, obs Observation) (SpaceLedger, error)
func RegisterMention(l SpaceLedger, onto EffectiveOntology, m ScopedMention) (SpaceLedger, error)
func AppendClaim(l SpaceLedger, onto EffectiveOntology, c Claim) (SpaceLedger, error)
func AppendMentionLink(l SpaceLedger, link MentionLink) (SpaceLedger, error)
func AppendTombstone(l SpaceLedger, t Tombstone) (SpaceLedger, error)

func IsTombstoneEffective(l SpaceLedger, tombstoneID string, asOfSeq uint64) bool
func IsObservationActive(l SpaceLedger, obsID string, asOfSeq uint64) bool
func IsClaimActive(l SpaceLedger, claimID string, asOfSeq uint64) bool
func IsMentionLinkActive(l SpaceLedger, linkID string, asOfSeq uint64) bool
func ResolveIndependentRoots(l SpaceLedger, obsID string, asOfSeq uint64) []string
```

1. **幂等与乱序 `2P-Set` 规则（支持任意顺序重放收敛！）**：
   - 约定 `asOfSeq == 0` 表示包含当前全部已记录序号（即 `max uint64`）；`asOfSeq > 0` 时仅考虑 `item.Seq <= asOfSeq` 的记录与墓碑！
   - **幂等去重 vs 篡改拒绝**：相同 `ID` 再次追加时，若除 `Seq` 外业务载荷完全一致则幂等返回原 `SpaceLedger, nil`；若同一 `ID` 企图覆写不同的 `Excerpt`/`Predicate`/`TargetID` 等内容，立即返回 `ErrConflictingID`（守护原文绝对不可篡改！）。
   - **允许全类型乱序到达（保证 6 种乱序排列 100% 收敛！）**：`AppendTombstone`、`RegisterMention`、`AppendClaim`、`AppendMentionLink` 与 `Observation.CitesObsIDs` **均不要求**所引用的 `ObsID` 或 `TargetID` 在追加瞬间已经入账（仅校验 `ObsID != ""` 与词表元数/角色格式合法）；当 `ObsID` 尚未到达时，对应 `Claim` / `MentionLink` 由 `IsClaimActive` / `IsMentionLinkActive`（两者均须检查 `IsObservationActive(l, item.ObsID, asOfSeq)`）自动判为暂未激活，待 `ObsID` 补齐后立刻生效！
   - **实体角色 vs 标量角色校验（`AppendClaim`）**：对照 `onto.Terms[c.Predicate].Roles[i]`——若 `RoleDef.EntityKind == "" || RoleDef.EntityKind == "string"`（自由标量参数），允许任意非空字符串字面量；否则（实体角色），要求 `c.ArgMentionIDs[i]` 必须匹配 `<non_empty_scope>:<non_empty_key>`，且若已在 `l.Mentions` 注册则其 `EntityKind` 必须匹配 `RoleDef.EntityKind`。
   - **递归撤回森林判定 `IsTombstoneEffective(l, tid, asOfSeq)`**：一条 `t.Seq <= asOfSeq` 的墓碑 `t` 生效，当且仅当不存在任何指向 `(TargetTombstone, tid)` 且自身递归生效（用 `visiting map[string]bool` 防环）的反撤回墓碑！
   - **级联失活**：`IsClaimActive(l, cid, asOfSeq)`（及 `IsMentionLinkActive(l, lid, asOfSeq)`）为真，当且仅当记录存在、`Seq <= asOfSeq`、不存在生效的对应目标墓碑，**且其所属 `IsObservationActive(l, item.ObsID, asOfSeq)` 也为真**！（撤回证人观测 `obs_w1` 时，哪怕原文 `Observations["obs_w1"].Excerpt` 完好保留供审计，挂在它名下的声明与提及链接自动失活！）。
2. **独立目击根折叠算法 `ResolveIndependentRoots(l, obsID, asOfSeq) []string`（迭代 BFS，杜绝环路污染缓存！）**：
   - 若 `!IsObservationActive(l, obsID, asOfSeq)` → 返回 `nil`；
   - 使用**迭代队列 BFS + `visited := map[string]bool{}`**（不要把递归 `visiting` 与 `memo` 混用以免在 `rep_a <-> rep_b -> obs_w1` 环路上误缓存空集）：
     - 弹出 `cur`：若 `visited[cur]` 或 `!IsObservationActive(l, cur, asOfSeq)` 则跳过；标记 `visited[cur] = true`；
     - 若 `obs.SourceKind` 为 `DIRECT_RECORD` 或 `FIRSTHAND_WITNESS` 且 `len(obs.CitesObsIDs) == 0`：记入 `roots[obs.ID] = true`；
     - 否则（包括 `HEARSAY_REPOST` 或显式填了 `CitesObsIDs` 的记录）：将所有未访问的 `citedID` 入队（无 `CitesObsIDs` 的 `HEARSAY_REPOST` 不入队任何节点，自然产出 `0` 根）；
   - 返回**去重并按字典序升序排序**的 `[]string`。
3. **可逆提及聚类 `ResolveCanonicalMentions(l SpaceLedger, asOfSeq uint64) MentionResolution`（`mentions.go`）**：
   ```go
   type ConflictCluster struct {
       Members           []string `json:"members"` // 排序后的冲突连通块成员 ID
       ViolatedLinkIDs   []string `json:"violated_link_ids"`
   }

   type MentionResolution struct {
       CanonicalByMention map[string]string   `json:"canonical_by_mention"` // mentionID -> canonicalID
       ClusterMembers     map[string][]string `json:"cluster_members"`      // canonicalID -> sorted member IDs
       PossiblySamePairs  [][2]string         `json:"possibly_same_pairs,omitempty"`
       Conflicts          []ConflictCluster   `json:"conflicts,omitempty"`
   }

   func ResolveCanonicalMentions(l SpaceLedger, asOfSeq uint64) MentionResolution
   ```
   - **防空键误并铁律**：每个 `ScopedMention.ID` 校验必须匹配 `<non_empty_scope>:<non_empty_key>`；若某条 `Claim.ArgMentionIDs` 引用了尚未调用 `RegisterMention` 注册的合法 `<scope>:<key>` 字符串，直接以该完整非空字符串自身作为单元素簇 `CanonicalByMention[id] = id`，**严禁因为未查到 `Mentions[id]` 就取零值 `""` 导致两个未注册提及因 `"" == ""` 误并成同一实体**！
   - 收集所有 `IsMentionLinkActive(l, linkID, asOfSeq)` 的连接：
     - `POSSIBLY_SAME`：**绝不并入并查集**，仅规范化为 `[min(L,R), max(L,R)]` 排序存入 `PossiblySamePairs`；
     - 先用所有有效 `SAME_AS` 构造候选连通分量；
     - 检查每条有效 `CANNOT_LINK(L, R)`：若 `L` 和 `R` 落入了同一个 `SAME_AS` 候选连通分量，说明发生了三角矛盾（`A == B, B == C, A != C`）——**Fail-Closed 保护**：将该冲突连通分量记入 `Conflicts`，并将该分量内所有提及**退回各自独立（不执行破坏性合并）**，直到人工或上游撤回错误的 `SAME_AS` 边！
     - 对无冲突的连通分量：若分量内只有 `<= 1` 个不同非空 `HoistedAnchor` 则优先选该 `HoistedAnchor` 作 `canonicalID`（若有 `>= 2` 个不同 `HoistedAnchor` 同样视为冲突退回独立！），否则选分量内**字典序最小的 `MentionID`** 作为唯一确定性 `canonicalID`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestResolveIndependentRoots_ThreeOutletsOneWitnessAndCycleZero`：报纸、电视台、网文 3 条 `HEARSAY_REPOST` 引用同 1 名 `obs_w1`（`FIRSTHAND_WITNESS`），断言三者 `ResolveIndependentRoots` 全部精确返回 `["obs_w1"]`（计数为 `1` 而非 `3`）；当 `obs_w1` 被追加墓碑撤回后，三者根集合瞬间归空 `nil`，且 `obs_w1.Excerpt` 原文依然可读；两条互引转载 `rep1 <-> rep2` 根集合为 `nil`；
2. `TestLedger_OutOfOrderArrivalCommutativity`：把 `[观测1, 声明1, 转载2, 孤儿撤回墓碑, 提及注册, SAME_AS]` 打乱成 **6 种不同乱序排列**（含墓碑先到、转载先于根证人到达）依次送入全新 `SpaceLedger`，断言最终有效声明集、独立根集与 `ResolveCanonicalMentions` 结果 **100% 字节级恒等**，且 `AsOfSeq` 历史切面查询零未来泄漏；
3. `TestMentions_TwoBlackSuitcasesStayDistinctAndReversibleMerge`：事故记录 `obs_acc:black_box` 与失物登记 `obs_lost:black_box` 连 `POSSIBLY_SAME` 时保持 2 个不同 `canonicalID`；补入引用同一登记单的 `SAME_AS` 后合并为 1 个；发现认错后追加 `Tombstone` 撤回该 `SAME_AS`（或加 `CANNOT_LINK`），瞬间无损拆回 2 个实体；
4. `TestEvidenceLedger_Adversarial`：覆盖未注册 `<scope>:<key>` 绝不塌缩为空串 `""`、`A==B + B==C + A!=C` 三角冲突退回独立并记录 `Conflicts`、同 ID 篡改原文报 `ErrConflictingID`、撤回墓碑的墓碑（二次反撤回）精确恢复。

```powershell
go run ./scripts/check-go-quality.go
```
