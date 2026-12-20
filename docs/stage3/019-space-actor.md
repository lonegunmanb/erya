# 分片 019：`SpaceActor(space_path)` —— 单空间证据入账、维基审批/回退、软链接投影推送与锁外只读推理 Actor

> **上位规范**：执行本分片前必须完整通读 [README.md](./README.md) 与 [../architecture-contract.md](../architecture-contract.md) §2、§3、§4.2。
> **前置依赖**：`017`（`EventJournalActor`）、`018`（`SpaceCatalogActor`）、Stage 2（`012`–`016` `SpaceState`/`governance`/`symlink`/`events`）。
> **工作量预算**：`C=4, B=3, L=0 (0 LOC touched), S=3, G=2 (TLA+) => SWU=12`（上限 `<=12`；单文件行子能力 `<=2`；禁止 `*.go` 通配）

---

## 1. 目标与严格边界（给开发 Agent 的明确指令）

`SpaceActor(space_path)` 是每个知识空间目录（如 `/general`、`/sales/pudong`）的串行写入与局部推理引擎：
1. **模型先行规约（`contracts/actors/space/space_spec.go`）**：
   - `ApplyMutation`：执行 `domain.ApplySpaceMutation` + `domain.DiffCognitiveEvents`；
     - `MutCommitted`：递增 `RevisionEpoch`，向 `EventJournalActor("global").AppendBatch` 发 `SPACE_TO_JOURNAL` Outbox、向 `SpaceCatalogActor("global").SyncFootprint` 发 `SPACE_TO_CATALOG` Outbox；
     - `MutCommittedWithProj`：在上述提交基础上将 `req.NotifyViaSpace` 追加到 `ProjectionQueue`（不按 via 去重：同一 via 因多个独立 `LinkID` 可分别入队；domain 仅在已排队的 via 条目数已覆盖该 via 的全部待推送链接时返回 `MutCommitted`）；`PendingProjections` 为 `map[viaSpacePath]map[linkID]PendingProjPayload` 两级映射，每次相关已提交写入只刷新 `PendingProjections[via][linkID]`（同链接修正/撤回覆盖旧快照，不同链接互不覆盖；链接缺失或构建失败只删除对应链接条目）；分支结束后 **`s.ScheduleReminder("space-proj-retry", 5*time.Second)` 持久化重试（已 armed 的 deadline 不重置）并 `s.WakeSelf("DispatchProjection", "host_mutated")`**；提醒注册失败不回滚已提交的 ledger/控制面/Outbox/队列/deadline，后续写入或 reconcile 会重新注册重试；
     - `MutQueuedForReview`：在 `REVIEW_REQUIRED` 下将变更排入 `PendingQueue`，仅向 `EventJournalActor` 发 `EventPendingQueued` Outbox；
     - `MutRejected`：权限/`AgentMode`/校验失败返回 `Accepted: false, ErrorCode`（零状态污染）。
   - `ReviewPending`：执行 `domain.ReviewPendingRevision`（人类必填批注）；批准时同 `MutCommitted` 发事件与足迹同步；驳回时仅发 `EventPendingReviewed`；
   - `RollbackBotBatch`：执行 `domain.RollbackAgentBatch`（默认保护人类批注通过的修订），发 `EventBotBatchRolledBack` + 变更事件与足迹同步；
   - `DispatchProjection`（`trigger=wake reminder=space-proj-retry`，带 `s.SingleFlight()`）：从 `ProjectionQueue` 队首弹出一个订阅条目并发射 `SYMLINK_PROJECTION` Outbox 到 `SpaceActor(viaSpace).ReceiveProjection`；队列未空时保留既有 `space-proj-retry` 提醒与 deadline 并继续 `WakeSelf`，仅队列耗尽才 `CancelReminder("space-proj-retry")`；首次入队即持久化重试，瞬时派发/保存失败不会丢失重试触发；
   - `ReceiveProjection`：接收宿主投影推送或断链通知（按 `LinkID` 持久记录最近观测到的 catalog generation 做 `Epoch` 过期围栏：同代重复刷新可接受，旧代返回 `StaleEpoch: true` 让 `RelayBus` 直接 `AckStaleOrDeleted` 消账，断链也更新观测 generation），刷新 `SymlinkProjections` 与 `Adjacency` 并重算受波及收据；
   - `QuerySpace`（`query=true`）：锁外只读执行 `EvaluateSpace`、`DiffSpaceRevisions`、`ReplayCandidateRule` 或返回 `SpaceState` 快照（供 `< 5ms` `PreviewEntityGraph` 读取）。
2. **TLA+ 形式化安全与活性保证**：证明 `InvRevisionNonNegative` 与 `LiveProjectionQueueDrains`（一旦订阅空间 `"s2"` 入队 `ProjectionQueue`，必然最终完成投影推送并出队）；wake 入口仅接受已投递唤醒（reminder 注册本身不足以触发），唤醒消费入口/排空采用强公平性 `SF_vars(...)`，其余内部/提醒动作保持弱公平性；`DropWake_DispatchProjection` 建模消费者可用且 deadline 仍存在时的唤醒丢失（纳入 `Next` 但不纳入公平性），丢失后经 `ElapseReminder_*` -> `FireReminder_*`（deadline 过期）-> `DispatchProjection_Entry` 恢复；模型允许唤醒合并期间继续到达宿主写入（per-branch wake guards），因此多订阅方尾部重试分支可达并受检。

---

## 2. 精确文件清单（共 11 项实现交付物变更，禁止增删改名；不含工作区规范要求的治理文档 `specs/019-space-actor/{spec,plan,tasks}.md`）

| 操作 | 相对路径 | 包名 | 职责说明 |
| :---: | :--- | :--- | :--- |
| Modify | `tools/specgen/validate.go` | `specgen` | 定向放宽 `[SPEC005]`：仅当发送方与目标同为 `SpaceActor` 且 `EmitBoundary == "SYMLINK_PROJECTION"` 时允许同类型投影 Outbox，其他 Actor 仍禁止自发射 |
| Modify | `tools/specgen/parser_validate_test.go` | `specgen_test` | 校验 `SpaceActor` 投影自发射放行、其他 Actor 同边界投影自发射拦截以及非投影自发 `Emit` 拦截 |
| Create | `contracts/actors/space/space_spec.go` | `space` | `SpaceActor` 受限 Go 状态机规约与投影队列排空活性 |
| Create | `internal/actor/space/types.go` | `space` | 纯值包装结构体 `SpaceDomain`（含 `State domain.SpaceState`、`LastEvents`、两级 `PendingProjections map[via]map[linkID]`、`LinkEpochs` 及值接收者 `Clone()` 深拷贝） |
| Create (Gen) | `internal/actor/space/domain_iface.gen.go` | `space` | 由 `specgen --go-out internal/actor/space` 生成（禁止手改） |
| Create (Gen) | `internal/actor/space/space_actor.gen.go` | `space` | 由 `specgen --go-out internal/actor/space` 生成（禁止手改） |
| Create | `internal/actor/space/domain/logic.go` | `domain` | 实现 `space.SpaceDomainLogic`（受 `tools/hookspurity` 守护，严格遵守 `funlen <= 80`） |
| Create | `internal/actor/space/domain/logic_test.go` | `domain_test` | `MemHarness` 四幕剧 + 批注/回退 + 软链接投影推送、`TestGeneratedGoMatchesSpec` 与 `TestSpaceActor_Adversarial` |
| Create (Gen) | `verification/tla/generated/Space.tla` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Create (Gen) | `verification/tla/generated/Space.cfg` | — | 由 `specgen --tla-out verification/tla/generated` 生成 |
| Modify (Gen) | `verification/tla/generated/proofs.lock.json` | — | 运行 `go run ./scripts/verify-tla.go` 自动更新 `Space` 锁指纹 |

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
	PendingProjections map[string]map[string]PendingProjPayload `json:"pending_projections,omitempty"` // key = viaSpacePath -> linkID
	LinkEpochs         map[string]uint64             `json:"link_epochs,omitempty"`         // key = linkID, last observed catalog generation
}

func (d SpaceDomain) Clone() SpaceDomain // 值接收者深拷贝 State、LastEvents、PendingProjections 与 LinkEpochs！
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
	MutCommitted         MutOutcome = "COMMITTED"
	MutCommittedWithProj MutOutcome = "COMMITTED_WITH_PROJ"
	MutQueuedForReview   MutOutcome = "QUEUED_FOR_REVIEW"
	MutRejected          MutOutcome = "REJECTED"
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
	s.ScheduleReminder("space-proj-retry", 5*time.Second)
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
- **`DecideApplyMutation` 暂存事件与脱敏投影**：落账成功后计算 `events := domain.DiffCognitiveEvents(...)` 存入 `nextDom.LastEvents`；每个已提交且带 `req.NotifyViaSpace != ""`/`req.NotifyLinkID != ""` 的写入都通过 `domain.BuildSymlinkProjection(hostOnto, nextDom.State, link)` 重建经 `PrincipleCard` 过滤的只读投影并刷新 `nextDom.PendingProjections[req.NotifyViaSpace][link.LinkID]`（同链接覆盖旧快照、不同链接互不覆盖；链接缺失或构建失败时仅删除该链接 pending 条目），保证唤醒合并窗口内的后续修正/撤回不会沿用旧快照；统计 `ctrl.ProjectionQueue` 中该 via 的已入队条目数，若已覆盖 `PendingProjections[via]` 的全部链接数则返回 `MutCommitted`，否则返回 `MutCommittedWithProj` 追加一个该 via 的队列条目；
- **`DecideReceiveProjection` 过期围栏**：从持久化 `dom.LinkEpochs[req.LinkID]` 读取该链接最近观测到的 catalog generation；仅当 `req.Epoch > 0 && req.Epoch < lastEpoch` 时返回 `ProjStale` + `&space.ReceiveProjResp{Accepted: false, StaleEpoch: true}`（被 `protocol.ClassifyAckVerdict` 识别为 `AckStaleOrDeleted` 立即消账！），同代重复刷新始终接受，接受更高 generation（含断链 `Unlinked`）时以最大值更新 `dom.LinkEpochs[req.LinkID]`；否则若 `req.Unlinked` 清空 `SymlinkProjections[req.LinkID]` 并重跑 `EvaluateSpace` + `ReconcileInquiriesAndReceipts` 返回 `FlaggedReceiptIDs`，非断链则调 `domain.ApplySymlinkProjection`。

---

## 4. 必测 TDD 用例与验收门禁命令

1. `TestGeneratedGoMatchesSpec`：校验 `domain_iface.gen.go` 与 `space_actor.gen.go` 与 `specgen.GenerateGo` 逐字节一致；
2. `TestSpaceActor_ThreeGearModesReviewAndBotRollback`：在 `MemHarness` 上验证 `REVIEW_REQUIRED` 入队→人类批注转正→`AUTOPILOT` 误写→`RollbackBotBatch` 保留人审项、撤回误写并触发收据 `NeedsReview`；
3. `TestSpaceActor_ProjectionQueueDrainAndStaleEpochFence`：宿主写入触发 `WakeSelf("DispatchProjection")` 排空 `ProjectionQueue` 发出 `SYMLINK_PROJECTION` Outbox；订阅方 `ReceiveProjection` 持续接受同 generation 的多次刷新，接受更高 catalog generation，并以 `StaleEpoch: true` 拒绝旧 generation（含断链后观测 generation 更新）；各修订分支（提交、投影提交、审批、回退）的 journal/catalog Outbox 载荷 `rev_epoch` 与落账 `RevisionEpoch` 一致；
4. `TestSpaceActor_ProjectionQueueRetryDurability`：首次入队即持久化 `space-proj-retry` 重试提醒，瞬时派发保存失败后经 `SimulateDeactivate` + 过期提醒可恢复排空；多订阅方队尾存在时保留提醒/deadline/注册，尾派发瞬时失败后仍可重试排空；`TestSpaceActor_ReminderRegistrationFailurePreservesCommit` 验证注册失败不回滚已提交 revision/队列/deadline/outbox，恢复后 epoch 不重复；`TestSpaceActor_CoalescingDistinctLinksSameSubscriber` 验证同一订阅方多个 LinkID 的待推送快照并存并分别派发；
5. `TestSpaceActor_Adversarial`：覆盖 `QuerySpace` 四种模式（`EVAL_SNAPSHOT`/`REVISION_DIFF`/`REPLAY_RULE`/`RAW_STATE`）、空 `SpaceState{}` 冷激活初始化、`SimulateDeactivate` 恢复后推理结论恒等、队列去重合并时撤回事实刷新（派发载荷不含已撤回事实）以及 `LinkEpochs` 持久化。

```powershell
go run ./tools/specgen/cmd/specgen --spec contracts/actors/space/space_spec.go --go-out internal/actor/space --tla-out verification/tla/generated
go run ./scripts/verify-tla.go
go run ./scripts/check-go-quality.go
```
