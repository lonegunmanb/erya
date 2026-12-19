package workerticket

import (
	"time"

	"github.com/lonegunmanb/erya/internal/actorspec"
)

//tla:bound name=Tickets set={"t1","t2"}
//tla:bound name=MaxQueue int=2
//tla:bound name=MaxOutbox int=2

type Phase string

const (
	PhaseIdle    Phase = "IDLE"
	PhaseRunning Phase = "RUNNING"
)

type SubmitOutcome string

const (
	SubmitQueued    SubmitOutcome = "QUEUED"
	SubmitDuplicate SubmitOutcome = "DUPLICATE"
)

type SubmitReq struct {
	TicketID string //tla:set_of=Tickets
}
type SubmitResp struct {
	Accepted bool
}
type DispatchReq struct{}
type DispatchResp struct {
	Dispatched bool
}
type StateReq struct{}
type StateResp struct {
	Phase string
}

type TicketCtrl struct {
	Phase    Phase    //erya:default="IDLE"
	InFlight string   //erya:default="none"
	Queue    []string //tla:seq //tla:bound=MaxQueue
}

type TicketDomainLogic interface {
	actorspec.Domain
	DecideSubmit(req SubmitReq) SubmitOutcome
	QueryState(req StateReq) StateResp
}

type TicketEffects interface {
	actorspec.Effects
	ExecuteTicket(ticketID string) (bool, error)
}

//erya:actor_spec name=WorkerTicket actor_type=WorkerTicketActor ctrl=TicketCtrl domain_state=TicketDomain boundary=SPACE_TO_JOURNAL ack_reminder=ticket-outbox-ack
type WorkerTicketSpec struct {
	actorspec.Ctx
	ctrl TicketCtrl
	dom  TicketDomainLogic
	fx   TicketEffects
}

//erya:rpc trigger=rpc
func (s *WorkerTicketSpec) Submit(req SubmitReq) SubmitResp {
	s.Require(!actorspec.SeqHas(s.ctrl.Queue, req.TicketID) && s.ctrl.InFlight != req.TicketID)
	switch actorspec.Eval(s.dom.DecideSubmit(req)) {
	case SubmitQueued:
		s.BranchRequire(req.TicketID != "none")
		s.ctrl.Queue = actorspec.SeqAppend(s.ctrl.Queue, req.TicketID)
	case SubmitDuplicate:
		return SubmitResp{Accepted: false}
	}
	s.WakeSelf("Dispatch", "ticket_queued")
	return SubmitResp{Accepted: true}
}

//erya:rpc trigger=wake reminder=ticket-poll
func (s *WorkerTicketSpec) Dispatch(req DispatchReq) DispatchResp {
	s.SingleFlight()
	s.Require(s.ctrl.Phase == PhaseIdle && s.ctrl.InFlight == "none" && actorspec.SeqLen(s.ctrl.Queue) > 0)
	head := actorspec.PinID(actorspec.SeqHead(s.ctrl.Queue))
	s.ctrl.Queue = actorspec.SeqTail(s.ctrl.Queue)
	s.ctrl.Phase = PhaseRunning
	s.ctrl.InFlight = head
	s.ScheduleReminder("ticket-poll", 5*time.Second)

	ok, err := s.fx.ExecuteTicket(head)

	s.Require(s.ctrl.Phase == PhaseRunning && s.ctrl.InFlight == head)
	if err == nil && ok {
		s.Emit("SPACE_TO_JOURNAL", "EventJournalActor", "global", "AppendEvent", "ticket_id", head)
	}
	s.ctrl.Phase = PhaseIdle
	s.ctrl.InFlight = "none"
	s.CancelReminder("ticket-poll")
	if actorspec.SeqLen(s.ctrl.Queue) > 0 {
		s.WakeSelf("Dispatch", "drain_next")
	}
	return DispatchResp{Dispatched: true}
}

//erya:rpc query=true
func (s *WorkerTicketSpec) GetState(req StateReq) StateResp {
	return s.dom.QueryState(req)
}

//tla:invariant name=NoIdleWithInFlight
func (s *WorkerTicketSpec) InvNoIdleWithInFlight() bool {
	return actorspec.Implies(s.ctrl.Phase == PhaseIdle, s.ctrl.InFlight == "none")
}

//tla:liveness name=QueuedTicketEventuallyDrains
func (s *WorkerTicketSpec) LiveQueuedTicketEventuallyDrains() bool {
	return actorspec.Implies(actorspec.SeqHas(s.ctrl.Queue, "t1"), !actorspec.SeqHas(s.ctrl.Queue, "t1") && s.ctrl.InFlight != "t1")
}
