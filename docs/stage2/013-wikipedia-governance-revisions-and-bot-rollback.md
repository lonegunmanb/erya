# 分片 013：维基百科式空间协作治理 —— 三档 `AgentMode`、人类批注队列（`PendingRevision`）、认知历史 `Diff` 与故障 Agent 批量回退

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §3.1、§3.2、§3.3。
> **前置依赖**：`009`（双主体权限与目录 `AgentMode`）、`010`（本体层）、`011`（证据账本）、`012`（五态推理与收据对账）。
> **工作量预算**：`C=4, B=2, L=1 (≈900 LOC touched), S=2, G=0 => SWU=9`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

本分片将 `OntologyLayer`、`SpaceLedger`、`Inquiry`/`JudgmentReceipt` 组装为单空间聚合根 `SpaceState`（未来 `SpaceActor` 的 `Domain` 状态），并在纯确定性领域核内完整实现借鉴维基百科（MediaWiki）的三档目录治理闭环：
1. **单空间聚合根 `SpaceState`（`space_state.go`）**：整合本体、专案描图纸、证据账本、继承基准快照、软链接投影槽、追问/收据、正式修订历史 `Revisions` 与待审修订队列 `PendingQueue`，实现值接收者快速深拷贝 `Clone() SpaceState`。
2. **三档 `AgentMode` 与跨目录双门禁入账（`ApplySpaceMutation`）**：
   - `READ_ONLY`：Agent 写入硬拒绝，仅获权人类 `User` 可编辑；
   - `REVIEW_REQUIRED`：Agent 提交的原子变更包先在影子副本上做全量合法性校验（拒绝脏数据污染待审队列），通过后进入 `PendingQueue`（附波及摘要），**正式账本与正式推理视图纹丝不动**；
   - `AUTOPILOT`：校验通过立即转正入账、打 `[Bot]` 修订标与 `BatchID` 并对账 `Inquiry`/`JudgmentReceipt`；
   - 经 `viaSymlink` 发起写穿时强制先过入口门禁（`ViaSpace` 为 `READ_ONLY` 时直接拒绝 Agent）。
3. **人类审阅批注转正/驳回（`ReviewPendingRevision`）与任意两版认知 `Diff`（`DiffSpaceRevisions`）**：仅获权人类 `User` 可审批 `PendingRevision`，**必须填写非空批注（`Comment`）**；同意则原子转正并留存批注签名，驳回则保留结构化驳回批注供上游对齐学习；支持计算任意两个 `RevID` 之间的精确五态信念变化 `Diff`。
4. **故障 Agent 一键批量回退（`RollbackAgentBatch` / `Bot Rollback`）**：管理员按 `(AgentIdentity, BatchID 或 RevID 区间)` 一键回退异常 Bot 批次——自动跳过已被人类显式批注通过的 `REVIEW_REQUIRED` 修订（除非显式指定 `IncludeHumanApproved: true`），批量追加 `Tombstone` 撤回该批次观测/声明/提及链接，重算受波及收据并生成回退审计修订。

---

## 2. 精确文件清单（共 5 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `internal/domain/errors.go` | `domain` | 追加 `AgentMode` 拦截、待审单审批与版本查询错误哨兵 |
| Create | `internal/domain/revision.go` | `domain` | `WriteMutation`、`PendingStatus`、`ReviewAnnotation`、`PendingRevision`、`Revision`、`FactStatusDiff`、`RevisionDiff` |
| Create | `internal/domain/space_state.go` | `domain` | `SpaceState`、`NewSpaceState`、`Clone()`、`EffectiveBaselineFacts` |
| Create | `internal/domain/governance.go` | `domain` | `ApplyOutcome`、`ApplySpaceMutation`、`ReviewPendingRevision`、`DiffSpaceRevisions`、`RollbackAgentBatch` |
| Create | `internal/domain/governance_test.go` | `domain_test` | 三档行为、人类批注闭环、认知历史 Diff、Bot 批量回退（含人审项保护）与 `TestGovernance_Adversarial` |

---

## 3. 保姆级实现细则（单函数 `<= 80` 行，全值接收者！）

### 3.1 追加错误哨兵（`errors.go`）

```go
var (
	ErrAgentModeReadOnly   = errors.New("domain: space agent_mode is READ_ONLY for agent writes")
	ErrEmptyMutation       = errors.New("domain: write mutation contains no changes")
	ErrReviewCommentEmpty  = errors.New("domain: human review annotation comment is required")
	ErrPendingNotFound     = errors.New("domain: pending revision not found or already resolved")
	ErrRevisionNotFound    = errors.New("domain: revision ID not found")
)
```

---

### 3.2 `internal/domain/revision.go` 与 `space_state.go` 冻结结构体

```go
// WriteMutation bundles an atomic Wikipedia-style edit (e.g. one observation + mentions + claims).
type WriteMutation struct {
	CaseID       string          `json:"case_id,omitempty"` // 非空时词表/规则写入 CaseOverlays[CaseID]
	Observations []Observation   `json:"observations,omitempty"`
	Mentions     []ScopedMention `json:"mentions,omitempty"`
	Claims       []Claim         `json:"claims,omitempty"`
	MentionLinks []MentionLink   `json:"mention_links,omitempty"`
	Tombstones   []Tombstone     `json:"tombstones,omitempty"`
	Terms        []TermDef       `json:"terms,omitempty"`
	Rules        []RuleDef       `json:"rules,omitempty"`
}

func (m WriteMutation) IsEmpty() bool

type PendingStatus string

const (
	PendingQueued   PendingStatus = "PENDING"
	PendingApproved PendingStatus = "APPROVED"
	PendingRejected PendingStatus = "REJECTED"
)

type ReviewAnnotation struct {
	Reviewer    protocol.CallerPrincipal `json:"reviewer"`
	Decision    PendingStatus            `json:"decision"`
	Comment     string                   `json:"comment"` // 必填人类批注
	ReviewedSeq uint64                   `json:"reviewed_seq"`
}

type PendingRevision struct {
	ID          string                   `json:"id"` // 格式: "pend-1", "pend-2"...
	SpacePath   string                   `json:"space_path"`
	ViaSymlink  string                   `json:"via_symlink,omitempty"`
	Author      protocol.CallerPrincipal `json:"author"`
	Summary     string                   `json:"summary"`
	Mutation    WriteMutation            `json:"mutation"`
	QueuedSeq   uint64                   `json:"queued_seq"`
	Status      PendingStatus            `json:"status"`
	Annotation  *ReviewAnnotation        `json:"annotation,omitempty"`
}

type Revision struct {
	RevID             uint64                   `json:"rev_id"`
	SpacePath         string                   `json:"space_path"`
	ViaSymlink        string                   `json:"via_symlink,omitempty"`
	Author            protocol.CallerPrincipal `json:"author"`
	IsBot             bool                     `json:"is_bot"`
	BatchID           string                   `json:"batch_id,omitempty"`
	Summary           string                   `json:"summary"`
	ApprovedBy        *ReviewAnnotation        `json:"approved_by,omitempty"`
	CommittedAtSeq    uint64                   `json:"committed_at_seq"`
	AddedObsIDs       []string                 `json:"added_obs_ids,omitempty"`
	AddedClaimIDs     []string                 `json:"added_claim_ids,omitempty"`
	AddedLinkIDs      []string                 `json:"added_link_ids,omitempty"`
	AddedTombstoneIDs []string                 `json:"added_tombstone_ids,omitempty"`
}

type SpaceState struct {
	SpacePath          string                    `json:"space_path"`
	Ontology           OntologyLayer             `json:"ontology"`
	CaseOverlays       map[string]OntologyLayer  `json:"case_overlays,omitempty"`
	Ledger             SpaceLedger               `json:"ledger"`
	InheritedBaseline  []BaselineFact            `json:"inherited_baseline,omitempty"`
	SymlinkProjections map[string][]BaselineFact `json:"symlink_projections,omitempty"`
	Inquiries          map[string]Inquiry        `json:"inquiries,omitempty"`
	Receipts           map[string]JudgmentReceipt `json:"receipts,omitempty"`
	Revisions          []Revision                `json:"revisions,omitempty"`
	PendingQueue       []PendingRevision         `json:"pending_queue,omitempty"`
	NextSeq            uint64                    `json:"next_seq"`
	NextRevID          uint64                    `json:"next_rev_id"`
	NextPendingID      uint64                    `json:"next_pending_id"`
}

func NewSpaceState(spacePath string) (SpaceState, error) // 必须初始化 NextSeq: 1, NextRevID: 1, NextPendingID: 1 (1-indexed!)
func (s SpaceState) Clone() SpaceState                   // 值接收者！深拷贝全部嵌套切片、Map（nil Map 自动补齐非 nil）与指针字段
func EffectiveBaselineFacts(s SpaceState) []BaselineFact // 按 SymlinkProjections 键字典序确定性合并 InheritedBaseline 与各软链接投影！
```

---

### 3.3 `internal/domain/governance.go` 精确规则

```go
type ApplyOutcome string

const (
	OutcomeCommitted       ApplyOutcome = "COMMITTED"
	OutcomeQueuedForReview ApplyOutcome = "QUEUED_FOR_REVIEW"
	OutcomeRejected        ApplyOutcome = "REJECTED"
)

type ApplyResult struct {
	Outcome             ApplyOutcome     `json:"outcome"`
	Revision            *Revision        `json:"revision,omitempty"`
	Pending             *PendingRevision `json:"pending,omitempty"`
	FlaggedReceiptIDs   []string         `json:"flagged_receipt_ids,omitempty"`
	ReopenedInquiries   []string         `json:"reopened_inquiries,omitempty"`
	SupersededInquiries []string         `json:"superseded_inquiries,omitempty"`
}

type FactStatusDiff struct {
	FactKey      string          `json:"fact_key"`
	BeforeStatus EpistemicStatus `json:"before_status"`
	AfterStatus  EpistemicStatus `json:"after_status"`
	AddedRoots   []string        `json:"added_roots,omitempty"`
	RemovedRoots []string        `json:"removed_roots,omitempty"`
}

type RevisionDiff struct {
	FromRevID uint64           `json:"from_rev_id"`
	ToRevID   uint64           `json:"to_rev_id"`
	Changes   []FactStatusDiff `json:"changes,omitempty"`
}

type BotRollbackReq struct {
	AgentIdentity        string `json:"agent_identity"` // 必填，如 "agent:extractor_v1"
	BatchID              string `json:"batch_id,omitempty"`
	FromRevID            uint64 `json:"from_rev_id,omitempty"`
	ToRevID              uint64 `json:"to_rev_id,omitempty"`
	Reason               string `json:"reason"`
	IncludeHumanApproved bool   `json:"include_human_approved,omitempty"`
}

type BotRollbackResult struct {
	RollbackRevision   *Revision `json:"rollback_revision,omitempty"`
	RolledBackRevIDs   []uint64  `json:"rolled_back_rev_ids,omitempty"`
	SkippedApprovedIDs []uint64  `json:"skipped_approved_ids,omitempty"`
	TombstoneCount     int       `json:"tombstone_count"`
	FlaggedReceiptIDs  []string  `json:"flagged_receipt_ids,omitempty"`
	ReopenedInquiries  []string  `json:"reopened_inquiries,omitempty"`
}

func ApplySpaceMutation(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	principal protocol.CallerPrincipal,
	viaSymlink string,
	summary string,
	mut WriteMutation,
) (SpaceState, ApplyResult, error)

func ReviewPendingRevision(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	reviewer protocol.CallerPrincipal,
	pendingID string,
	approve bool,
	comment string,
) (SpaceState, ApplyResult, error)

func DiffSpaceRevisions(
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	fromRevID, toRevID uint64,
) (RevisionDiff, error)

func RollbackAgentBatch(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	state SpaceState,
	admin protocol.CallerPrincipal,
	req BotRollbackReq,
) (SpaceState, BotRollbackResult, error)
```

实现关键细节：
1. **双门禁与权限检查（`ApplySpaceMutation`）**：
   - `mut.IsEmpty()` → `ErrEmptyMutation`；
   - 校验 `EffectivePermissions(cat, principal, state.SpacePath)` 必须具备 `PermWrite`（若 `viaSymlink != ""`，对 `viaSymlink` 也必须具备 `PermWrite`），否则 `ErrPermissionDenied`；
   - 若 `principal.Kind == protocol.PrincipalAgent`：
     - **入口门禁**：若 `viaSymlink != ""` 且 `EffectiveAgentMode(cat, viaSymlink) == AgentModeReadOnly` → 返回 `ErrAgentModeReadOnly`；
     - **宿主门禁**：查 `hostMode := EffectiveAgentMode(cat, state.SpacePath)`：
       - `hostMode == AgentModeReadOnly` → 返回 `ErrAgentModeReadOnly`；
       - **影子预校验**：无论 `REVIEW_REQUIRED` 还是 `AUTOPILOT`，都先在 `shadow := state.Clone()` 上尝试执行 `commitMutationOntoState`（含词表、Mangle 规则分层、声明元数校验）；校验失败直接报错，绝不把非法变更排入待审队列！
       - 若 `hostMode == AgentModeReviewRequired`：在 `next := state.Clone()` 上递增 `NextPendingID` 与 `NextSeq`，追加 `PendingRevision{Status: PendingQueued}`，返回 `OutcomeQueuedForReview`（`next.Ledger` 与 `next.Ontology` 保持原样！）；
       - 若 `hostMode == AgentModeAutopilot`：直接返回已提交并完成 `EvaluateSpace` + `ReconcileInquiriesAndReceipts` 的 `shadow` 状态（`Revision.IsBot = true, BatchID = principal.BatchID`）。
2. **`ReviewPendingRevision`**：
   - 强制要求 `reviewer.IsHumanGovernanceAuthorized()`（否则 `ErrGovernanceHumanOnly`）、对 `state.SpacePath` 拥有 `PermWrite` 或 `PermGovern`、且 `strings.TrimSpace(comment) != ""`（否则 `ErrReviewCommentEmpty`）；
   - 定位 `Status == PendingQueued` 的 `pendingID`（不存在或已审批报 `ErrPendingNotFound`）；
   - `approve == false`：标记 `Status = PendingRejected` 并挂载 `Annotation`，账本不变，返回 **`ApplyResult{Outcome: OutcomeRejected, Pending: &updatedPending}`**；
   - `approve == true`：将 `pending.Mutation` 正式提交入账（若 `NextSeq`/`NextRevID` 为 `0` 先修补为 `1`），标记 `Status = PendingApproved`，生成的正式 `Revision` 保留原 `pending.Author`（若原提交者为 Agent 则 `IsBot = true`）并写入 `ApprovedBy = &annotation`，同步返回 `OutcomeCommitted` 及对账产生的 `FlaggedReceiptIDs`/`ReopenedInquiries`/`SupersededInquiries`！
3. **`DiffSpaceRevisions`（⚠️ 防 `AsOfSeq: 0` 语义反转大坑！）**：
   - **切勿对 `fromRevID == 0` 传入 `EvalOptions{AsOfSeq: 0}`（`AsOfSeq == 0` 代表最新全量状态！）**：当 `fromRevID == 0` 时，`beforeSnap` **必须使用空账本 `NewSpaceLedger()`（或直接取空 `EvalSnapshot{}`）**；当 `fromRevID > 0` 时查找 `fromRev.CommittedAtSeq` 传入 `AsOfSeq`；对 `toRevID` 查找 `toRev.CommittedAtSeq` 求 `afterSnap`，按 `FactKey` 字典序输出所有 `BeforeStatus != AfterStatus` 或独立根集合发生增减的条目。
4. **`RollbackAgentBatch`**：
   - 强制要求 `admin.IsHumanGovernanceAuthorized()` 且对 `state.SpacePath` 具有 `PermWrite` 或 `PermGovern`；校验 `req.AgentIdentity` 为合法 `agent:<id>`（`protocol.CallerPrincipal{Kind: protocol.PrincipalAgent, IdentityID: req.AgentIdentity}.Validate()`），且至少指定 `req.BatchID != ""` 或 `req.FromRevID > 0 || req.ToRevID > 0` 之一（否则报 `ErrEmptyMutation`）；
   - 筛选满足 `rev.IsBot && rev.Author.IdentityID == req.AgentIdentity` 且匹配 `BatchID`（若非空）或 `[FromRevID, ToRevID]`（若指定）的修订：
     - 若 `rev.ApprovedBy != nil && !req.IncludeHumanApproved`：记入 `SkippedApprovedIDs` **跳过不回退**（保护人类显式批注确认过的知识！）；
     - 对命中回退的修订：按 `AddedObsIDs`、`AddedClaimIDs`、`AddedLinkIDs` 批量追加确定性 ID 的 `Tombstone`（若某项已被撤回则幂等跳过）；若共产生 `> 0` 条新墓碑，生成一条回退审计 `Revision` 并重跑 `EvaluateSpace` + `ReconcileInquiriesAndReceipts`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestGovernance_ThreeGearAgentModesAndHumanAnnotation`：同一 `agent:extractor` 在 `READ_ONLY` 被拒；在 `REVIEW_REQUIRED` 进入 `PendingQueue` 且提交前 `QueryFactStatus` 仍为 `UNKNOWN`，人类无批注审批被 `ErrReviewCommentEmpty` 拦截，补上批注审批后事实变为 `SUPPORTED` 且 `Revision.ApprovedBy` 留痕；驳回单永久保留驳回批注；
2. `TestGovernance_CrossDirectoryTwoGateRule`：`ViaSpace` 为 `READ_ONLY`、`HostSpace` 为 `AUTOPILOT` 时，Agent 携 `viaSymlink` 写入被入口门禁 `ErrAgentModeReadOnly` 拦截；`ViaSpace` 为 `REVIEW_REQUIRED`、`HostSpace` 为 `AUTOPILOT` 时按宿主 `AUTOPILOT` 直接生效不卡死；
3. `TestGovernance_RevisionDiffAndBotBatchRollback`：故障 Agent 以 `BatchID: "batch-bad-99"` 在 `AUTOPILOT` 下误写 3 条声明、另有 1 条经人类批注通过：执行 `RollbackAgentBatch` 后，3 条自动误写全部被墓碑撤回并触发依赖收据 `NeedsReview`，而人类批注通过的那 1 条完好保留（记入 `SkippedApprovedIDs`），`DiffSpaceRevisions` 清晰展示回退前后状态变化；
4. `TestGovernance_Adversarial`：覆盖 `AGENT` 企图调用 `ReviewPendingRevision` 或 `RollbackAgentBatch` 全部报 `ErrGovernanceHumanOnly`、重复审批同一 `pendingID` 报 `ErrPendingNotFound`、`REVIEW_REQUIRED` 下提交非法 Mangle 规则在入队前即报错拦截。

```powershell
go run ./scripts/check-go-quality.go
```
