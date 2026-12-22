package domain

import (
	"fmt"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type EventType string

const (
	EventBeliefChanged      EventType = "erya.belief.changed"
	EventInquirySuperseded  EventType = "erya.inquiry.superseded"
	EventInquiryReopened    EventType = "erya.inquiry.reopened"
	EventReceiptFlagged     EventType = "erya.receipt.flagged"
	EventRevisionCommitted  EventType = "erya.revision.committed"
	EventPendingQueued      EventType = "erya.revision.pending_queued"
	EventPendingReviewed    EventType = "erya.revision.pending_reviewed"
	EventBotBatchRolledBack EventType = "erya.governance.bot_rolled_back"
	EventEntityHoisted      EventType = "erya.space.entity_hoisted"
	EventSymlinkChanged     EventType = "erya.space.symlink_changed"
	EventSpaceConfigChanged EventType = "erya.space.config_changed"

	EventFactCommittedReevalPending EventType = "erya.space.fact_committed_reeval_pending"
	EventPeerLinkChanged            EventType = "erya.space.peer_link_changed"
	EventEntityMoved                EventType = "erya.space.entity_moved"
	EventEvalDelegationCompleted    EventType = "erya.eval.delegation_completed"
)

type CognitiveEvent struct {
	Type          EventType                `json:"type"`
	SpacePath     string                   `json:"space_path"`
	RevID         uint64                   `json:"rev_id,omitempty"`
	PendingID     string                   `json:"pending_id,omitempty"`
	FactKey       string                   `json:"fact_key,omitempty"`
	BeforeStatus  EpistemicStatus          `json:"before_status,omitempty"`
	AfterStatus   EpistemicStatus          `json:"after_status,omitempty"`
	RootObsIDs    []string                 `json:"root_obs_ids,omitempty"`
	TargetID      string                   `json:"target_id,omitempty"`
	HasTombstones bool                     `json:"has_tombstones,omitempty"`
	Actor         protocol.CallerPrincipal `json:"actor"`
	Summary       string                   `json:"summary,omitempty"`
}

func DiffCognitiveEvents(
	spacePath string,
	actor protocol.CallerPrincipal,
	prevSnap EvalSnapshot,
	nextSnap EvalSnapshot,
	applyRes ApplyResult,
) []CognitiveEvent {
	switch applyRes.Outcome {
	case OutcomeQueuedForReview:
		return []CognitiveEvent{pendingQueuedEvent(spacePath, actor, applyRes.Pending)}
	case OutcomeRejected:
		return []CognitiveEvent{pendingReviewedEvent(spacePath, actor, applyRes.Pending, nil)}
	}
	if applyRes.Revision == nil {
		return nil
	}
	rev := applyRes.Revision
	events := make([]CognitiveEvent, 0, len(prevSnap.Facts)+len(nextSnap.Facts))
	if rev.ApprovedBy != nil {
		events = append(events, pendingReviewedEvent(spacePath, actor, applyRes.Pending, rev))
	}
	events = append(events, CognitiveEvent{
		Type:      EventRevisionCommitted,
		SpacePath: spacePath,
		RevID:     rev.RevID,
		Actor:     actor,
		Summary:   rev.Summary,
	})
	events = append(events, diffBeliefEvents(spacePath, actor, prevSnap, nextSnap)...)
	events = append(events, diffInquiryEvents(spacePath, actor, applyRes)...)
	events = append(events, diffReceiptEvents(spacePath, actor, applyRes)...)
	return events
}

func pendingQueuedEvent(spacePath string, actor protocol.CallerPrincipal, pending *PendingRevision) CognitiveEvent {
	ev := CognitiveEvent{Type: EventPendingQueued, SpacePath: spacePath, Actor: actor}
	if pending != nil {
		ev.PendingID = pending.ID
		ev.Summary = pending.Summary
	}
	return ev
}

func pendingReviewedEvent(
	spacePath string,
	actor protocol.CallerPrincipal,
	pending *PendingRevision,
	rev *Revision,
) CognitiveEvent {
	ev := CognitiveEvent{Type: EventPendingReviewed, SpacePath: spacePath, Actor: actor}
	if pending != nil {
		ev.PendingID = pending.ID
		ev.Summary = pending.Summary
	}
	if rev != nil {
		ev.RevID = rev.RevID
	}
	if rev != nil && rev.ApprovedBy != nil {
		if rev.ApprovedBy.Comment != "" {
			ev.Summary = rev.ApprovedBy.Comment
		}
		return ev
	}
	if pending != nil && pending.Annotation != nil && pending.Annotation.Comment != "" {
		ev.Summary = pending.Annotation.Comment
	}
	return ev
}

func diffBeliefEvents(
	spacePath string,
	actor protocol.CallerPrincipal,
	prevSnap EvalSnapshot,
	nextSnap EvalSnapshot,
) []CognitiveEvent {
	keys := unionFactKeys(prevSnap.Facts, nextSnap.Facts)
	events := make([]CognitiveEvent, 0)
	for _, key := range keys {
		before, hasBefore := prevSnap.Facts[key]
		after, hasAfter := nextSnap.Facts[key]
		beforeStatus := StatusUnknown
		if hasBefore {
			beforeStatus = before.Status
		}
		afterStatus := StatusUnknown
		if hasAfter {
			afterStatus = after.Status
		}
		if beforeStatus == afterStatus {
			continue
		}
		events = append(events, CognitiveEvent{
			Type:         EventBeliefChanged,
			SpacePath:    spacePath,
			FactKey:      key,
			BeforeStatus: beforeStatus,
			AfterStatus:  afterStatus,
			RootObsIDs:   beliefChangeRoots(before, hasBefore, after, hasAfter),
			Actor:        actor,
			Summary:      fmt.Sprintf("%s: %s -> %s", key, beforeStatus, afterStatus),
		})
	}
	return events
}

func unionFactKeys(a, b map[string]GroundedFact) []string {
	keys := make(map[string]bool, len(a)+len(b))
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	out := make([]string, 0, len(keys))
	for key := range keys {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func beliefChangeRoots(before GroundedFact, hasBefore bool, after GroundedFact, hasAfter bool) []string {
	roots := factRootSet(after, hasAfter)
	if len(roots) == 0 {
		roots = factRootSet(before, hasBefore)
	}
	return roots
}

func factRootSet(fact GroundedFact, present bool) []string {
	if !present {
		return nil
	}
	set := make(map[string]bool)
	for _, id := range fact.SupportingRootObsIDs {
		set[id] = true
	}
	for _, id := range fact.RefutingRootObsIDs {
		set[id] = true
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func diffInquiryEvents(spacePath string, actor protocol.CallerPrincipal, applyRes ApplyResult) []CognitiveEvent {
	out := make([]CognitiveEvent, 0, len(applyRes.SupersededInquiries)+len(applyRes.ReopenedInquiries))
	for _, id := range sortedEventIDs(applyRes.SupersededInquiries) {
		out = append(out, CognitiveEvent{
			Type: EventInquirySuperseded, SpacePath: spacePath, TargetID: id, Actor: actor,
		})
	}
	for _, id := range sortedEventIDs(applyRes.ReopenedInquiries) {
		out = append(out, CognitiveEvent{
			Type: EventInquiryReopened, SpacePath: spacePath, TargetID: id, Actor: actor,
		})
	}
	return out
}

func diffReceiptEvents(spacePath string, actor protocol.CallerPrincipal, applyRes ApplyResult) []CognitiveEvent {
	out := make([]CognitiveEvent, 0, len(applyRes.FlaggedReceiptIDs))
	for _, id := range sortedEventIDs(applyRes.FlaggedReceiptIDs) {
		out = append(out, CognitiveEvent{
			Type: EventReceiptFlagged, SpacePath: spacePath, TargetID: id, Actor: actor,
		})
	}
	return out
}

func sortedEventIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
