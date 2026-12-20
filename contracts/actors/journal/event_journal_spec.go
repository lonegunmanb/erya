package journal

import (
	"github.com/lonegunmanb/erya/internal/actorspec"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

//tla:bound name=MsgIDs set={"m1","m2"}
//tla:bound name=MaxSeen int=2
//tla:bound name=MaxEpoch int=3
//tla:bound name=MaxCursor int=4

type AppendOutcome string

const (
	AppendCommitted AppendOutcome = "COMMITTED"
	AppendDuplicate AppendOutcome = "DUPLICATE"
	AppendNoOp      AppendOutcome = "NOOP"
)

type RotateOutcome string

const (
	RotateDone RotateOutcome = "ROTATED"
)

type AppendBatchReq struct {
	MessageID string                  `json:"message_id"` //tla:set_of=MsgIDs
	Events    []domain.CognitiveEvent `json:"events"`
}

// AppendBatchResp fields Accepted / Duplicate match protocol.ClassifyAckVerdict 1-for-1.
type AppendBatchResp struct {
	Accepted     bool   `json:"accepted"`
	Duplicate    bool   `json:"duplicate,omitempty"`
	FirstCursor  uint64 `json:"first_cursor"`
	JournalEpoch uint64 `json:"journal_epoch"`
}

type RotateEpochReq struct {
	Reason string `json:"reason,omitempty"`
}

type RotateEpochResp struct {
	Accepted     bool   `json:"accepted"`
	JournalEpoch uint64 `json:"journal_epoch"`
}

type PollEventsReq struct {
	CatalogSnapshot domain.CatalogState      `json:"catalog_snapshot"`
	Subscriber      protocol.CallerPrincipal `json:"subscriber"`
	Poll            domain.JournalPollReq    `json:"poll"`
}

type PollEventsResp struct {
	Result domain.JournalPollResp `json:"result"`
}

type JournalCtrl struct {
	Epoch      uint64   //erya:default=1 //tla:bound=MaxEpoch
	Cursor     uint64   //erya:default=0 //tla:bound=MaxCursor
	SeenMsgIDs []string //tla:seq //tla:bound=MaxSeen
}

type JournalDomainLogic interface {
	actorspec.Domain
	DecideAppendBatch(req AppendBatchReq) AppendOutcome
	DecideRotateEpoch(req RotateEpochReq) RotateOutcome
	QueryPollEvents(req PollEventsReq) PollEventsResp
}

//erya:actor_spec name=EventJournal actor_type=EventJournalActor ctrl=JournalCtrl domain_state=JournalDomain boundary=SPACE_TO_JOURNAL
type EventJournalSpec struct {
	actorspec.Ctx
	ctrl JournalCtrl
	dom  JournalDomainLogic
}

//erya:rpc trigger=rpc
func (s *EventJournalSpec) AppendBatch(req AppendBatchReq) AppendBatchResp {
	switch actorspec.Eval(s.dom.DecideAppendBatch(req)) {
	case AppendCommitted:
		s.BranchRequire(!actorspec.SeqHas(s.ctrl.SeenMsgIDs, req.MessageID))
		s.ctrl.SeenMsgIDs = actorspec.SeqAppend(s.ctrl.SeenMsgIDs, req.MessageID)
		s.ctrl.Cursor = s.ctrl.Cursor + 1
		return actorspec.DomainResp[AppendBatchResp]()
	case AppendDuplicate:
		s.BranchRequire(actorspec.SeqHas(s.ctrl.SeenMsgIDs, req.MessageID))
		return actorspec.DomainResp[AppendBatchResp]()
	case AppendNoOp:
		return actorspec.DomainResp[AppendBatchResp]()
	}
	return actorspec.DomainResp[AppendBatchResp]()
}

//erya:rpc trigger=rpc
func (s *EventJournalSpec) RotateEpoch(req RotateEpochReq) RotateEpochResp {
	//nolint:gocritic // specgen requires an exhaustive outcome switch over the domain enum.
	switch actorspec.Eval(s.dom.DecideRotateEpoch(req)) {
	case RotateDone:
		s.ctrl.Epoch = s.ctrl.Epoch + 1
		return actorspec.DomainResp[RotateEpochResp]()
	}
	return actorspec.DomainResp[RotateEpochResp]()
}

//erya:rpc query=true
func (s *EventJournalSpec) PollEvents(req PollEventsReq) PollEventsResp {
	return s.dom.QueryPollEvents(req)
}

//tla:invariant name=EpochAlwaysPositive
func (s *EventJournalSpec) InvEpochAlwaysPositive() bool {
	return s.ctrl.Epoch >= 1
}

//tla:invariant name=SeenRequiresPositiveCursor
func (s *EventJournalSpec) InvSeenRequiresPositiveCursor() bool {
	return actorspec.Implies(actorspec.SeqLen(s.ctrl.SeenMsgIDs) > 0, s.ctrl.Cursor >= 1)
}
