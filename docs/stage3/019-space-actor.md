# 分片 019：`SpaceActor(space_path)` —— 单空间证据入账、维基审批/回退、软链接投影推送与锁外只读推理 Actor

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2、§3、§4.2。
> **前置依赖**：`017`（`EventJournalActor`）、`018`（`SpaceCatalogActor`）、Stage 2（`012`–`016` `SpaceState`/`governance`/`symlink`/`events`）。
> **工作量预算**：`C=4, B=3, L=0 (0 LOC touched), S=3, G=2 (TLA+) => SWU=12`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`SpaceActor(space_path)` 是每个知识空间目录（如 `/general`、`/sales/pudong`）的串行写入与局部推理引擎：
1. **模型先行规约（`contracts/actors/space_spec.go`）**：
   - `ApplyMutation`：执行 `domain.ApplySpaceMutation` + `domain.DiffCognitiveEvents`；
     - `MutCommitted`：递增 `RevisionEpoch`，向 `EventJournalActor("global").AppendBatch` 发 `SPACE_TO_JOURNAL` Outbox、向 `SpaceCatalogActor("global").SyncFootprint` 发 `SPACE_TO_CATALOG` Outbox；若本空间是 `RW`/`RO` 软链接宿主且 `req.NotifyViaSpace != ""`，将该订阅空间入队 `ProjectionQueue` 并 **`s.WakeSelf("DispatchProjection", "host_mutated")`**（绝不同步 RPC 调另一个 `SpaceActor` 避免双 Actor 互锁！）；
     - `MutQueuedForReview`：在 `REVIEW_REQUIRED` 下将变更排入 `PendingQueue`，仅向 `EventJournalActor` 发 `EventPendingQueued` Outbox；
     - `MutRejected`：权限/`AgentMode`/校验失败返回 `Accepted: false, ErrorCode`（零状态污染）。
   - `ReviewPending`：执行 `domain.ReviewPendingRevision`（人类必填批注）；批准时同 `MutCommitted` 发事件与足迹同步；驳回时仅发 `EventPendingReviewed`；
   - `RollbackBotBatch`：执行 `domain.RollbackAgentBatch`（默认保护人类批注通过的修订），发 `EventBotBatchRolledBack` + 变更事件与足迹同步；
   - `DispatchProjection`（`trigger=wake reminder=space-proj-retry`，带 `s.SingleFlight()`）：从 `ProjectionQueue` 队首弹出目标订阅空间 `viaSpace`，发射 `SYMLINK_PROJECTION` Outbox 到 `SpaceActor(viaSpace).ReceiveProjection`，若队列未空继续 `WakeSelf`；
   - `ReceiveProjection`：接收宿主投影推送或断链通知（支持 `Epoch` 过期围栏：旧 `Epoch` 返回 `StaleEpoch: true` 让 `RelayBus` 直接 `AckStaleOrDeleted` 消账！），刷新 `SymlinkProjections` 与 `Adjacency` 并重算受波及收据；
   - `QuerySpace`（`query=true`）：锁外只读执行 `EvaluateSpace`、`DiffSpaceRevisions`、`ReplayCandidateRule` 或返回 `SpaceState` 快照（供 `< 5ms` `PreviewEntityGraph` 读取）。
2. **TLA+ 形式化安全与活性保证**：证明 `InvRevisionNonNegative` 与 `LiveProjectionQueueDrains`（一旦订阅空间 `"s2"` 入队 `ProjectionQueue`，在弱公平性下必然最终完成投影推送并出队！）。

---

## 2. 精确文件清单（共 11 项变更，禁止增删改名）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `tools/specgen/validate.go` | `specgen` | 放宽 `[SPEC005]`：当 `EmitBoundary == "SYMLINK_PROJECTION"` 时允许 `SpaceActor` 向另一实例 `SpaceActor` 发射跨实例投影 Outbox |
| Modify | `tools/specgen/parser_validate_test.go` | `specgen_test` | 为 `SYMLINK_PROJECTION` 同类型跨实例 `Emit` 放行与非投影自发 `Emit` 拦截补一条单测 |
| Create | `contracts/actors/space/space_spec.go` | `space` | `SpaceActor` 受限 Go 状态机规约与投影队列排空活性 |
| Create | `internal/actor/space/types.go` | `space` | 纯值包装结构体 `SpaceDomain`（含 `State domain.SpaceState`、`LastEvents`、`PendingProjections` 及值接收者 `Clone()`） |
| Create (Gen) | `internal/actor/space/domain_iface.gen.go` | `space` | 由 `specgen --go-out internal/actor/space` 生成（禁止手改） |
| Create (Gen) | `internal/actor/space/space_actor.gen.go` | `space` | 由 `specgen --go-out internal/actor/space` 生成（禁止手改） |
| Create | `internal/actor/space/domain/logic.go` | `domain` | 实现 `space.SpaceDomainLogic`（受 `tools/hookspurity` 守护，严格遵守 `funlen <= 80`） |
| Create | `internal/actor/space/domain/logic_test.go` | `domain_test` | `MemHarness` 四幕剧 + 批注/回退 + 软链接投影推送、`TestGeneratedGoMatchesSpec` 与 `TestSpaceActor_Adversarial` |
| Create (Gen) | `verification/tla/generated/Space.tla` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Create (Gen) | `verification/tla/generated/Space.cfg` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Modify (Gen) | `verification/tla/generated/proofs.lock.json` | — | 运行 `scripts/verify-tla.ps1` 自动更新 `Space` 锁指纹 |

---

## 3. 保姆级实现细则（冻结 `space_spec.go` 与零值初始化护栏）

### 3.1 `contracts/actors/space/space_spec.go` 与 `internal/actor/space/types.go` 完整冻结规约

`internal/actor/space/types.go`（纯值结构体 + 值接收者 `Clone()`，在 `logic.go` 中通过 `domain.DiffCognitiveEvents` 与 `domain.BuildSymlinkProjection` 填充，供 `021` 的 `SpaceOutboxTransformer` 直接装配完整出站载荷！）：
```go
package space

import "github.com/lonegunmanb/erya/internal/domain"

type PendingProjPayload struct {
	LinkID string                `json:"link_id"`
	Epoch  uint64                `json:"epoch"`
	Facts  []domain.BaselineFact `json:"facts,omitempty"`
}

type SpaceDomain struct {
	State              domain.SpaceState             `json:"state"`
	LastEvents         []domain.CognitiveEvent       `json:"last_events,omitempty"`
	PendingProjections map[string]PendingProjPayload `json:"pending_projections,omitempty"` // key = viaSpacePath
}

func (d SpaceDomain) Clone() SpaceDomain // 值接收者深拷贝 State、LastEvents 与 PendingProjections！
```

`contracts/actors/space/space_spec.go`：

```go
package space

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=ViaSpaces set={"s2","s3"}
//tla:bound name=MaxRev int=3
//tla:bound name=MaxProjQueue int=2
//tla:bound name=MaxOutbox int=4

type MutOutcome string

const (
	MutCommitted          MutOutcome = "COMMITTED"
	MutCommittedWithProj  MutOutcome = "COMMITTED_WITH_PROJ"
	MutQueuedForReview    MutOutcome = "QUEUED_FOR_REVIEW"
	MutRejected           MutOutcome = "REJECTED"
)

type ReviewOutcome string

const (
	ReviewApproved ReviewOutcome = "APPROVED"
	ReviewRejected ReviewOutcome = "REJECTED"
	ReviewDenied   ReviewOutcome = "DENIED"
)

type RollbackOutcome string

const (
	RollbackDone   RollbackOutcome = "ROLLED_BACK"
	RollbackNoOp   RollbackOutcome = "NO_OP"
	RollbackDenied RollbackOutcome = "DENIED"
)

type ReceiveProjOutcome string

const (
	ProjApplied ReceiveProjOutcome = "APPLIED"
	ProjStale   ReceiveProjOutcome = "STALE"
)

type QueryKind string

const (
	QueryEvalSnapshot QueryKind = "EVAL_SNAPSHOT"
	QueryRevisionDiff QueryKind = "REVISION_DIFF"
	QueryReplayRule   QueryKind = "REPLAY_RULE"
	QueryRawState     QueryKind = "RAW_STATE"
)

type ApplyMutationReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Principal          protocol.CallerPrincipal `json:"principal"`
	ViaSymlink         string                   `json:"via_symlink,omitempty"`
	NotifyViaSpace     string                   `json:"notify_via_space,omitempty"` //tla:set_of=ViaSpaces
	NotifyLinkID       string                   `json:"notify_link_id,omitempty"`
	Summary            string                   `json:"summary"`
	Mutation           domain.WriteMutation     `json:"mutation"`
}

type ApplyMutationResp struct {
	Accepted  bool                    `json:"accepted"`
	ErrorCode string                  `json:"error_code,omitempty"`
	Result    domain.ApplyResult      `json:"result"`
	Events    []domain.CognitiveEvent `json:"events,omitempty"`
}

type ReviewPendingReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Reviewer           protocol.CallerPrincipal `json:"reviewer"`
	PendingID          string                   `json:"pending_id"`
	Approve            bool                     `json:"approve"`
	Comment            string                   `json:"comment"`
}

type ReviewPendingResp struct {
	Accepted  bool                    `json:"accepted"`
	ErrorCode string                  `json:"error_code,omitempty"`
	Result    domain.ApplyResult      `json:"result"`
	Events    []domain.CognitiveEvent `json:"events,omitempty"`
}

type RollbackBotReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Admin              protocol.CallerPrincipal `json:"admin"`
	Req                domain.BotRollbackReq    `json:"req"`
}

type RollbackBotResp struct {
	Accepted  bool                     `json:"accepted"`
	ErrorCode string                   `json:"error_code,omitempty"`
	Result    domain.BotRollbackResult `json:"result"`
	Events    []domain.CognitiveEvent  `json:"events,omitempty"`
}

type DispatchProjReq struct{}
type DispatchProjResp struct {
	Dispatched bool `json:"dispatched"`
}

type ReceiveProjReq struct {
	SpacePath          string                 `json:"space_path"`
	AncestorOntologies []domain.OntologyLayer `json:"ancestor_ontologies,omitempty"`
	LinkID             string                 `json:"link_id"`
	Epoch              uint64                 `json:"epoch"`
	Unlinked           bool                   `json:"unlinked,omitempty"`
	Facts              []domain.BaselineFact  `json:"facts,omitempty"`
}

type ReceiveProjResp struct {
	Accepted          bool     `json:"accepted"`
	StaleEpoch        bool     `json:"stale_epoch,omitempty"`
	FlaggedReceiptIDs []string `json:"flagged_receipt_ids,omitempty"`
}

type QuerySpaceReq struct {
	SpacePath          string                 `json:"space_path"`
	Kind               QueryKind              `json:"kind"`
	AncestorOntologies []domain.OntologyLayer `json:"ancestor_ontologies,omitempty"`
	CaseID             string                 `json:"case_id,omitempty"`
	EvalOpts           domain.EvalOptions     `json:"eval_opts,omitempty"`
	FromRevID          uint64                 `json:"from_rev_id,omitempty"`
	ToRevID            uint64                 `json:"to_rev_id,omitempty"`
	CandidateRule      *domain.RuleDef        `json:"candidate_rule,omitempty"`
	MaskAfterSeq       uint64                 `json:"mask_after_seq,omitempty"`
}

type QuerySpaceResp struct {
	State        *domain.SpaceState   `json:"state,omitempty"`
	Snapshot     *domain.EvalSnapshot `json:"snapshot,omitempty"`
	Diff         *domain.RevisionDiff `json:"diff,omitempty"`
	ReplayReport *domain.ReplayReport `json:"replay_report,omitempty"`
}

type SpaceCtrl struct {
	RevisionEpoch   uint64   //erya:default=0 //tla:bound=MaxRev
	ProjectionQueue []string //tla:seq //tla:bound=MaxProjQueue
	LinkEpoch       uint64   //erya:default=0 //tla:bound=MaxRev
}

type SpaceDomainLogic interface {
	actorspec.Domain
	DecideApplyMutation(req ApplyMutationReq) MutOutcome
	DecideReviewPending(req ReviewPendingReq) ReviewOutcome
	DecideRollbackBot(req RollbackBotReq) RollbackOutcome
	DecideReceiveProjection(req ReceiveProjReq) ReceiveProjOutcome
	QuerySpace(req QuerySpaceReq) QuerySpaceResp
}

//erya:actor_spec name=Space actor_type=SpaceActor ctrl=SpaceCtrl domain_state=SpaceDomain boundary=SPACE_TO_JOURNAL ack_reminder=space-outbox-ack
type SpaceSpec struct {
	actorspec.Ctx
	ctrl SpaceCtrl
	dom  SpaceDomainLogic
}

//erya:rpc trigger=rpc
func (s *SpaceSpec) ApplyMutation(req ApplyMutationReq) ApplyMutationResp {
	switch actorspec.Eval(s.dom.DecideApplyMutation(req)) {
	case MutCommitted:
		s.ctrl.RevisionEpoch = s.ctrl.RevisionEpoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "rev_epoch", s.ctrl.RevisionEpoch)
		s.Emit("SPACE_TO_CATALOG", "SpaceCatalogActor", "global", "SyncFootprint", "rev_epoch", s.ctrl.RevisionEpoch)
		return actorspec.DomainResp[ApplyMutationResp]()
	case MutCommittedWithProj:
		s.BranchRequire(!actorspec.SeqHas(s.ctrl.ProjectionQueue, req.NotifyViaSpace))
		s.ctrl.RevisionEpoch = s.ctrl.RevisionEpoch + 1
		s.ctrl.ProjectionQueue = actorspec.SeqAppend(s.ctrl.ProjectionQueue, req.NotifyViaSpace)
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "rev_epoch", s.ctrl.RevisionEpoch)
		s.Emit("SPACE_TO_CATALOG", "SpaceCatalogActor", "global", "SyncFootprint", "rev_epoch", s.ctrl.RevisionEpoch)
	case MutQueuedForReview:
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "pending", "true")
		return actorspec.DomainResp[ApplyMutationResp]()
	case MutRejected:
		return actorspec.DomainResp[ApplyMutationResp]()
	}
	s.WakeSelf("DispatchProjection", "host_mutated")
	return actorspec.DomainResp[ApplyMutationResp]()
}

//erya:rpc trigger=rpc
func (s *SpaceSpec) ReviewPending(req ReviewPendingReq) ReviewPendingResp {
	switch actorspec.Eval(s.dom.DecideReviewPending(req)) {
	case ReviewApproved:
		s.ctrl.RevisionEpoch = s.ctrl.RevisionEpoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "rev_epoch", s.ctrl.RevisionEpoch)
		s.Emit("SPACE_TO_CATALOG", "SpaceCatalogActor", "global", "SyncFootprint", "rev_epoch", s.ctrl.RevisionEpoch)
		return actorspec.DomainResp[ReviewPendingResp]()
	case ReviewRejected:
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "pending_rejected", "true")
		return actorspec.DomainResp[ReviewPendingResp]()
	case ReviewDenied:
		return actorspec.DomainResp[ReviewPendingResp]()
	}
	return actorspec.DomainResp[ReviewPendingResp]()
}

//erya:rpc trigger=rpc
func (s *SpaceSpec) RollbackBotBatch(req RollbackBotReq) RollbackBotResp {
	switch actorspec.Eval(s.dom.DecideRollbackBot(req)) {
	case RollbackDone:
		s.ctrl.RevisionEpoch = s.ctrl.RevisionEpoch + 1
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "rev_epoch", s.ctrl.RevisionEpoch)
		s.Emit("SPACE_TO_CATALOG", "SpaceCatalogActor", "global", "SyncFootprint", "rev_epoch", s.ctrl.RevisionEpoch)
		return actorspec.DomainResp[RollbackBotResp]()
	case RollbackNoOp:
		return actorspec.DomainResp[RollbackBotResp]()
	case RollbackDenied:
		return actorspec.DomainResp[RollbackBotResp]()
	}
	return actorspec.DomainResp[RollbackBotResp]()
}

//erya:rpc trigger=wake reminder=space-proj-retry
func (s *SpaceSpec) DispatchProjection(req DispatchProjReq) DispatchProjResp {
	s.SingleFlight()
	s.Require(actorspec.SeqLen(s.ctrl.ProjectionQueue) > 0)
	via := actorspec.PinID(actorspec.SeqHead(s.ctrl.ProjectionQueue))
	s.ctrl.ProjectionQueue = actorspec.SeqTail(s.ctrl.ProjectionQueue)
	s.Emit("SYMLINK_PROJECTION", "SpaceActor", via, "ReceiveProjection", "via_space", via)
	if actorspec.SeqLen(s.ctrl.ProjectionQueue) > 0 {
		s.ScheduleReminder("space-proj-retry", 5*time.Second)
	}
	if actorspec.SeqLen(s.ctrl.ProjectionQueue) > 0 {
		s.WakeSelf("DispatchProjection", "drain_next_proj")
	}
	if actorspec.SeqLen(s.ctrl.ProjectionQueue) == 0 {
		s.CancelReminder("space-proj-retry")
	}
	return DispatchProjResp{Dispatched: true}
}

//erya:rpc trigger=rpc
func (s *SpaceSpec) ReceiveProjection(req ReceiveProjReq) ReceiveProjResp {
	switch actorspec.Eval(s.dom.DecideReceiveProjection(req)) {
	case ProjApplied:
		s.ctrl.LinkEpoch = s.ctrl.LinkEpoch + 1
		return actorspec.DomainResp[ReceiveProjResp]()
	case ProjStale:
		return actorspec.DomainResp[ReceiveProjResp]()
	}
	return actorspec.DomainResp[ReceiveProjResp]()
}

//erya:rpc query=true
func (s *SpaceSpec) QuerySpace(req QuerySpaceReq) QuerySpaceResp {
	return s.dom.QuerySpace(req)
}

//tla:invariant name=ProjectionRequiresCommittedRevision
func (s *SpaceSpec) InvProjectionRequiresCommittedRevision() bool {
	return actorspec.Implies(actorspec.SeqLen(s.ctrl.ProjectionQueue) > 0, s.ctrl.RevisionEpoch >= 1)
}

//tla:liveness name=ProjectionQueueDrains
func (s *SpaceSpec) LiveProjectionQueueDrains() bool {
	return actorspec.Implies(actorspec.SeqHas(s.ctrl.ProjectionQueue, "s2"), !actorspec.SeqHas(s.ctrl.ProjectionQueue, "s2"))
}
```

---

### 3.2 `internal/actor/space/domain/logic.go` 关键护栏（防 `funlen > 80` 与零值陷阱！）

- 定义无状态 `type Logic struct{}`（零可变字段，100% 通过 `hookspurity`！），若首次激活 `dom.State.SpacePath == ""`，用 `domain.NewSpaceState(req.SpacePath)` 初始化；
- **`DecideApplyMutation` 暂存事件与脱敏投影**：落账成功后计算 `events := domain.DiffCognitiveEvents(...)` 存入 `nextDom.LastEvents`；若 `req.NotifyViaSpace != ""` 且 `req.NotifyLinkID != ""` 且 `!slices.Contains(ctrl.ProjectionQueue, req.NotifyViaSpace)`，通过 `domain.BuildSymlinkProjection(hostOnto, nextDom.State, link)` 算出经 `PrincipleCard` 过滤的只读投影存入 `nextDom.PendingProjections[req.NotifyViaSpace]` 并返回 `MutCommittedWithProj`（否则返回 `MutCommitted`，绝不触发 `ErrBranchContractViolation`！）；
- **`DecideReceiveProjection` 过期围栏**：若 `req.Epoch > 0 && req.Epoch < ctrl.LinkEpoch`，返回 `ProjStale` + `&space.ReceiveProjResp{Accepted: false, StaleEpoch: true}`（被 `protocol.ClassifyAckVerdict` 识别为 `AckStaleOrDeleted` 立即消账！）；否则若 `req.Unlinked` 清空 `SymlinkProjections[req.LinkID]` 并重跑 `EvaluateSpace` + `ReconcileInquiriesAndReceipts` 返回 `FlaggedReceiptIDs`，非断链则调 `domain.ApplySymlinkProjection`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestGeneratedGoMatchesSpec`：校验 `domain_iface.gen.go` 与 `space_actor.gen.go` 与 `specgen.GenerateGo` 逐字节一致；
2. `TestSpaceActor_ThreeGearModesReviewAndBotRollback`：在 `MemHarness` 上验证 `REVIEW_REQUIRED` 入队→人类批注转正→`AUTOPILOT` 误写→`RollbackBotBatch` 保留人审项、撤回误写并触发收据 `NeedsReview`；
3. `TestSpaceActor_ProjectionQueueDrainAndStaleEpochFence`：宿主写入触发 `WakeSelf("DispatchProjection")` 排空 `ProjectionQueue` 发出 `SYMLINK_PROJECTION` Outbox；订阅方 `ReceiveProjection` 接受新 `Epoch` 并以 `StaleEpoch: true` 拒绝旧 `Epoch`；
4. `TestSpaceActor_Adversarial`：覆盖 `QuerySpace` 四种模式（`EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`）、空 `SpaceState{}` 冷激活初始化、`SimulateDeactivate` 恢复后推理结论恒等。

```powershell
go run ./tools/specgen/cmd/specgen --spec contracts/actors/space/space_spec.go --go-out internal/actor/space --tla-out verification/tla/generated
pwsh -NoProfile -File ./scripts/verify-tla.ps1
go run ./scripts/check-go-quality.go
```
