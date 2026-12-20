package domain

import (
	"github.com/lonegunmanb/erya/internal/actor/journal"
	domaincore "github.com/lonegunmanb/erya/internal/domain"
)

type Logic struct {
	MaxCapacity int
}

var _ journal.JournalDomainLogic = (*Logic)(nil)

func (l *Logic) DecideAppendBatch(
	ctrl journal.JournalCtrl,
	dom domaincore.JournalState,
	req journal.AppendBatchReq,
) (domaincore.JournalState, journal.AppendOutcome, *journal.AppendBatchResp, error) {
	if l.MaxCapacity > 0 && (dom.MaxCapacity <= 0 || len(dom.Records) == 0) {
		epoch := max(dom.JournalEpoch, ctrl.Epoch, uint64(1))
		initialized, err := domaincore.NewJournalState(epoch, l.MaxCapacity)
		if err != nil {
			return dom, journal.AppendOutcome(""), nil, err
		}
		dom = initialized
	}
	if len(req.Events) == 0 {
		nextDom, _, _, err := domaincore.AppendJournalBatch(dom, req.MessageID, req.Events)
		if err != nil {
			return dom, journal.AppendOutcome(""), nil, err
		}
		return nextDom, journal.AppendNoOp, &journal.AppendBatchResp{
			Accepted:     true,
			FirstCursor:  0,
			JournalEpoch: nextDom.JournalEpoch,
		}, nil
	}
	if journalSeenMessage(ctrl.SeenMsgIDs, req.MessageID) {
		return dom, journal.AppendDuplicate, &journal.AppendBatchResp{
			Accepted:     true,
			Duplicate:    true,
			FirstCursor:  dom.SeenMessageFirst[req.MessageID],
			JournalEpoch: max(dom.JournalEpoch, ctrl.Epoch, uint64(1)),
		}, nil
	}
	nextDom, firstCursor, duplicate, err := domaincore.AppendJournalBatch(dom, req.MessageID, req.Events)
	if err != nil {
		return dom, journal.AppendOutcome(""), nil, err
	}
	if duplicate {
		return nextDom, journal.AppendDuplicate, &journal.AppendBatchResp{
			Accepted:     true,
			Duplicate:    true,
			FirstCursor:  firstCursor,
			JournalEpoch: nextDom.JournalEpoch,
		}, nil
	}
	return nextDom, journal.AppendCommitted, &journal.AppendBatchResp{
		Accepted:     true,
		FirstCursor:  firstCursor,
		JournalEpoch: nextDom.JournalEpoch,
	}, nil
}

func journalSeenMessage(seen []string, messageID string) bool {
	for _, id := range seen {
		if id == messageID {
			return true
		}
	}
	return false
}

func (l *Logic) DecideRotateEpoch(
	ctrl journal.JournalCtrl,
	dom domaincore.JournalState,
	req journal.RotateEpochReq,
) (domaincore.JournalState, journal.RotateOutcome, *journal.RotateEpochResp, error) {
	next := dom.Clone()
	next.JournalEpoch = max(next.JournalEpoch, ctrl.Epoch) + 1
	return next, journal.RotateDone, &journal.RotateEpochResp{
		Accepted:     true,
		JournalEpoch: next.JournalEpoch,
	}, nil
}

func (l *Logic) QueryPollEvents(
	ctrl journal.JournalCtrl,
	dom domaincore.JournalState,
	req journal.PollEventsReq,
) (*journal.PollEventsResp, error) {
	res, err := domaincore.PollJournal(req.CatalogSnapshot, dom, req.Subscriber, req.Poll)
	if err != nil {
		return nil, err
	}
	return &journal.PollEventsResp{Result: res}, nil
}
