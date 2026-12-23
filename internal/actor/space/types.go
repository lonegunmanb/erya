package space

import (
	"slices"

	"github.com/lonegunmanb/erya/internal/domain"
)

type SpaceDomain struct {
	State      domain.SpaceState       `json:"state"`
	LastEvents []domain.CognitiveEvent `json:"last_events,omitempty"`
}

func (d SpaceDomain) Clone() SpaceDomain {
	out := SpaceDomain{State: d.State.Clone()}
	if d.LastEvents != nil {
		out.LastEvents = make([]domain.CognitiveEvent, len(d.LastEvents))
		for i, event := range d.LastEvents {
			out.LastEvents[i] = cloneCognitiveEvent(event)
		}
	}
	return out
}

func cloneCognitiveEvent(event domain.CognitiveEvent) domain.CognitiveEvent {
	event.RootObsIDs = slices.Clone(event.RootObsIDs)
	return event
}
