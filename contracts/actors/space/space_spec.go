package space

import (
	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=MaxRev int=2
//tla:bound name=MaxOutbox int=3

type MutOutcome string

const (
	MutCommitted       MutOutcome = "COMMITTED"
	MutQueuedForReview MutOutcome = "QUEUED_FOR_REVIEW"
	MutRejected        MutOutcome = "REJECTED"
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

type QueryKind string

const (
	QueryEvalSnapshot QueryKind = "EVAL_SNAPSHOT"
	QueryOntology     QueryKind = "ONTOLOGY"
	QueryEpoch        QueryKind = "EPOCH"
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
	IncludeGroundedFacts    bool                   `json:"include_grounded_facts,omitempty"`
	IncludeTombstonedClaims bool                   `json:"include_tombstoned_claims,omitempty"`
	MaxRows                 int                    `json:"max_rows,omitempty"`
	Offset                  int                    `json:"offset,omitempty"`
	Limit                   int                    `json:"limit,omitempty"`
}

type QuerySpaceResp struct {
	State            *domain.SpaceState        `json:"state,omitempty"`
	Snapshot         *domain.EvalSnapshot      `json:"snapshot,omitempty"`
	Diff             *domain.RevisionDiff      `json:"diff,omitempty"`
	ReplayReport     *domain.ReplayReport      `json:"replay_report,omitempty"`
	Claims           []domain.Claim            `json:"claims,omitempty"`
	TombstonedClaims []string                  `json:"tombstoned_claims,omitempty"`
	SpaceFacts       []domain.BaselineFact     `json:"space_facts,omitempty"`
	Revisions        []domain.Revision         `json:"revisions,omitempty"`
	Epoch            uint64                    `json:"epoch,omitempty"`
	Ontology         *domain.OntologyLayer     `json:"ontology,omitempty"`
	GroundedFacts    []domain.SignedFactRecord `json:"grounded_facts,omitempty"`
	RowsRead         int                       `json:"rows_read,omitempty"`
	HasMore          bool                      `json:"has_more,omitempty"`
	Total            int                       `json:"total,omitempty"`
	NextOffset       int                       `json:"next_offset,omitempty"`
}

type SpaceCtrl struct {
	RevisionEpoch uint64 //erya:default=0 //tla:bound=MaxRev
}

type SpaceDomainLogic interface {
	actorspec.Domain
	DecideApplyMutation(req ApplyMutationReq) MutOutcome
	DecideReviewPending(req ReviewPendingReq) ReviewOutcome
	DecideRollbackBot(req RollbackBotReq) RollbackOutcome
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
	case MutQueuedForReview:
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendBatch", "pending", "true")
		return actorspec.DomainResp[ApplyMutationResp]()
	case MutRejected:
		return actorspec.DomainResp[ApplyMutationResp]()
	}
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

//erya:rpc query=true
func (s *SpaceSpec) QuerySpace(req QuerySpaceReq) QuerySpaceResp {
	return s.dom.QuerySpace(req)
}

//tla:invariant name=RevisionNonNegative
func (s *SpaceSpec) InvRevisionNonNegative() bool {
	//nolint:staticcheck // RevisionEpoch is uint64 in Go; the invariant is retained in TLA+ per slice 039.
	return s.ctrl.RevisionEpoch >= 0
}
