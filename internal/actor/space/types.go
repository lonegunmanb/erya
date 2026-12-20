package space

import (
	"slices"

	"github.com/lonegunmanb/erya/internal/domain"
)

type PendingProjPayload struct {
	LinkID string                `json:"link_id"`
	Epoch  uint64                `json:"epoch"`
	Facts  []domain.BaselineFact `json:"facts,omitempty"`
}

type SpaceDomain struct {
	State              domain.SpaceState                        `json:"state"`
	LastEvents         []domain.CognitiveEvent                  `json:"last_events,omitempty"`
	PendingProjections map[string]map[string]PendingProjPayload `json:"pending_projections,omitempty"` // key = viaSpacePath -> linkID
	LinkEpochs         map[string]uint64                        `json:"link_epochs,omitempty"`         // key = linkID, last observed catalog generation
	// UnlinkedLinks tombstones links whose unlink projection has been applied
	// so late non-unlink projections for the same link fail closed as stale.
	UnlinkedLinks map[string]uint64 `json:"unlinked_links,omitempty"` // key = linkID, unlink epoch
	// DispatchedProjections records which dirty link snapshots have already
	// been staged for delivery per via space so every dirty link is dispatched
	// exactly once until a newer snapshot marks it dirty again.
	DispatchedProjections map[string]map[string]bool `json:"dispatched_projections,omitempty"`
}

func (d SpaceDomain) Clone() SpaceDomain {
	out := SpaceDomain{State: d.State.Clone()}
	if d.LinkEpochs != nil {
		out.LinkEpochs = make(map[string]uint64, len(d.LinkEpochs))
		for linkID, epoch := range d.LinkEpochs {
			out.LinkEpochs[linkID] = epoch
		}
	}
	if d.UnlinkedLinks != nil {
		out.UnlinkedLinks = make(map[string]uint64, len(d.UnlinkedLinks))
		for linkID, epoch := range d.UnlinkedLinks {
			out.UnlinkedLinks[linkID] = epoch
		}
	}
	if d.LastEvents != nil {
		out.LastEvents = make([]domain.CognitiveEvent, len(d.LastEvents))
		for i, event := range d.LastEvents {
			out.LastEvents[i] = cloneCognitiveEvent(event)
		}
	}
	if d.PendingProjections != nil {
		out.PendingProjections = make(map[string]map[string]PendingProjPayload, len(d.PendingProjections))
		for via, byLink := range d.PendingProjections {
			clonedLinks := make(map[string]PendingProjPayload, len(byLink))
			for linkID, payload := range byLink {
				clonedLinks[linkID] = PendingProjPayload{
					LinkID: payload.LinkID,
					Epoch:  payload.Epoch,
					Facts:  cloneBaselineFacts(payload.Facts),
				}
			}
			out.PendingProjections[via] = clonedLinks
		}
	}
	if d.DispatchedProjections != nil {
		out.DispatchedProjections = make(map[string]map[string]bool, len(d.DispatchedProjections))
		for via, byLink := range d.DispatchedProjections {
			cloned := make(map[string]bool, len(byLink))
			for linkID, dispatched := range byLink {
				cloned[linkID] = dispatched
			}
			out.DispatchedProjections[via] = cloned
		}
	}
	return out
}

func cloneCognitiveEvent(event domain.CognitiveEvent) domain.CognitiveEvent {
	event.RootObsIDs = slices.Clone(event.RootObsIDs)
	return event
}

func cloneBaselineFacts(in []domain.BaselineFact) []domain.BaselineFact {
	if in == nil {
		return nil
	}
	out := make([]domain.BaselineFact, len(in))
	for i, fact := range in {
		fact.Args = slices.Clone(fact.Args)
		fact.RootObsIDs = slices.Clone(fact.RootObsIDs)
		fact.EntityRoleIndexes = slices.Clone(fact.EntityRoleIndexes)
		fact.EntityRoleKinds = slices.Clone(fact.EntityRoleKinds)
		out[i] = fact
	}
	return out
}
