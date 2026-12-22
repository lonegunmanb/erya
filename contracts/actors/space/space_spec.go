package space

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=ViaSpaces set={"s2","s3"}
//tla:bound name=MaxRev int=2
//tla:bound name=MaxProjQueue int=2
//tla:bound name=MaxOutbox int=3

type MutOutcome string

const (
	MutCommitted         MutOutcome = "COMMITTED"
	MutCommittedWithProj MutOutcome = "COMMITTED_WITH_PROJ"
	MutQueuedForReview   MutOutcome = "QUEUED_FOR_REVIEW"
	MutRejected          MutOutcome = "REJECTED"
)

type ReviewOutcome string

const (
	ReviewApproved         ReviewOutcome = "APPROVED"
	ReviewApprovedWithProj ReviewOutcome = "APPROVED_WITH_PROJ"
	ReviewRejected         ReviewOutcome = "REJECTED"
	ReviewDenied           ReviewOutcome = "DENIED"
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
	QueryEntitySlice  QueryKind = "ENTITY_SLICE"
	QueryRevisions    QueryKind = "REVISIONS"
	QueryActiveClaims QueryKind = "ACTIVE_CLAIMS"
)

type ApplyMutationReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Principal          protocol.CallerPrincipal `json:"principal"`
	ViaSymlink         string                   `json:"via_symlink,omitempty"`
	NotifyViaSpace     string                   `json:"notify_via_space,omitempty"` //tla:set_of=ViaSpaces
	NotifyLinkID       string                   `json:"notify_link_id,omitempty"`
	FromSpace          string                   `json:"from_space,omitempty"`
	HoistOpID          string                   `json:"hoist_op_id,omitempty"`
	HoistOldHostPath   string                   `json:"hoist_old_host_path,omitempty"`
	HoistNewHostPath   string                   `json:"hoist_new_host_path,omitempty"`
	HoistOldEntityID   string                   `json:"hoist_old_entity_id,omitempty"`
	HoistNewAnchorID   string                   `json:"hoist_new_anchor_id,omitempty"`
	ViaSymlinkLinkID   string                   `json:"via_symlink_link_id,omitempty"`
	ExpectedLinkEpoch  uint64                   `json:"expected_link_epoch,omitempty"`
	UseV2WriteGate     bool                     `json:"use_v2_write_gate,omitempty"`
	WriteDiffMaxFacts  int                      `json:"write_diff_max_facts,omitempty"`
	Summary            string                   `json:"summary"`
	Mutation           domain.WriteMutation     `json:"mutation"`
}

type ApplyMutationResp struct {
	Accepted    bool                    `json:"accepted"`
	ErrorCode   string                  `json:"error_code,omitempty"`
	Result      domain.ApplyResult      `json:"result"`
	NeedsReeval bool                    `json:"needs_reeval,omitempty"`
	Events      []domain.CognitiveEvent `json:"events,omitempty"`
}

type ReviewPendingReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Reviewer           protocol.CallerPrincipal `json:"reviewer"`
	PendingID          string                   `json:"pending_id"`
	Approve            bool                     `json:"approve"`
	Comment            string                   `json:"comment"`
	NotifyViaSpace     string                   `json:"notify_via_space,omitempty"` //tla:set_of=ViaSpaces
	NotifyLinkID       string                   `json:"notify_link_id,omitempty"`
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
	SpacePath               string                 `json:"space_path"`
	Kind                    QueryKind              `json:"kind"`
	AncestorOntologies      []domain.OntologyLayer `json:"ancestor_ontologies,omitempty"`
	CaseID                  string                 `json:"case_id,omitempty"`
	EvalOpts                domain.EvalOptions     `json:"eval_opts,omitempty"`
	FromRevID               uint64                 `json:"from_rev_id,omitempty"`
	ToRevID                 uint64                 `json:"to_rev_id,omitempty"`
	CandidateRule           *domain.RuleDef        `json:"candidate_rule,omitempty"`
	MaskAfterSeq            uint64                 `json:"mask_after_seq,omitempty"`
	EntityIDs               []string               `json:"entity_ids,omitempty"`
	AllowedClaimIDs         []string               `json:"allowed_claim_ids"`
	IncludeSpaceFacts       bool                   `json:"include_space_facts,omitempty"`
	IncludeTombstonedClaims bool                   `json:"include_tombstoned_claims,omitempty"`
	MaxRows                 int                    `json:"max_rows,omitempty"`
	Offset                  int                    `json:"offset,omitempty"`
	Limit                   int                    `json:"limit,omitempty"`
}

type QuerySpaceResp struct {
	State            *domain.SpaceState    `json:"state,omitempty"`
	Snapshot         *domain.EvalSnapshot  `json:"snapshot,omitempty"`
	Diff             *domain.RevisionDiff  `json:"diff,omitempty"`
	ReplayReport     *domain.ReplayReport  `json:"replay_report,omitempty"`
	Claims           []domain.Claim        `json:"claims,omitempty"`
	TombstonedClaims []string              `json:"tombstoned_claims,omitempty"`
	SpaceFacts       []domain.BaselineFact `json:"space_facts,omitempty"`
	Revisions        []domain.Revision     `json:"revisions,omitempty"`
	RowsRead         int                   `json:"rows_read,omitempty"`
	HasMore          bool                  `json:"has_more,omitempty"`
	Total            int                   `json:"total,omitempty"`
	NextOffset       int                   `json:"next_offset,omitempty"`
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
	case ReviewApprovedWithProj:
		s.ctrl.RevisionEpoch = s.ctrl.RevisionEpoch + 1
		s.ctrl.ProjectionQueue = actorspec.SeqAppend(s.ctrl.ProjectionQueue, req.NotifyViaSpace)
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "rev_epoch", s.ctrl.RevisionEpoch)
		s.Emit("SPACE_TO_CATALOG", "SpaceCatalogActor", "global", "SyncFootprint", "rev_epoch", s.ctrl.RevisionEpoch)
	case ReviewRejected:
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "pending_rejected", "true")
		return actorspec.DomainResp[ReviewPendingResp]()
	case ReviewDenied:
		return actorspec.DomainResp[ReviewPendingResp]()
	}
	s.ScheduleReminder("space-proj-retry", 5*time.Second)
	s.WakeSelf("DispatchProjection", "host_mutated")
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
