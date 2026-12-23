package space

import (
	"encoding/json"
	"slices"

	"github.com/lonegunmanb/erya/internal/domain"
)

type SpaceDomain struct {
	State domain.SpaceState `json:"state"`
	// LastEvents carries the freshly decided events into the outgoing outbox
	// transformer during the same SaveAtomic turn and is persisted on the
	// same top-level field as Slice 038 so rollback readers stay compatible.
	LastEvents []domain.CognitiveEvent `json:"last_events,omitempty"`
	// QueryIndex caches the derived entity lookup index for readers that hold
	// an immutable decoded domain between mutations. It is never persisted.
	QueryIndex *domain.QueryIndex `json:"-"`
}

func (d SpaceDomain) Clone() SpaceDomain {
	out := SpaceDomain{State: d.State.Clone(), QueryIndex: d.QueryIndex}
	if len(d.LastEvents) > 0 {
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

// UnmarshalJSON keeps the persisted domain on the same JSON state envelope as
// Slice 038 so a rollback binary can still read surviving v2 state. Legacy
// derived adjacency may contain retired v1 projection edges, so it is dropped
// and rebuilt lazily from the surviving ledger.
func (d *SpaceDomain) UnmarshalJSON(data []byte) error {
	type alias SpaceDomain
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	decoded.State.Adjacency = domain.AdjacencyIndex{}
	*d = SpaceDomain(decoded)
	return nil
}
