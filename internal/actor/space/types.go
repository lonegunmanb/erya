package space

import (
	"encoding/json"
	"slices"
	"time"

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

// IngestObservationReq is the Wave A observation ingestion DTO with explicit
// effective-time interval and known-at metadata.
type IngestObservationReq struct {
	SpacePath         string                    `json:"space_path,omitempty"`
	Observation       domain.Observation        `json:"observation"`
	EffectiveInterval *domain.EffectiveInterval `json:"effective_interval,omitempty"`
	KnownAt           *time.Time                `json:"known_at,omitempty"`
}

// IngestClaimReq is the Wave A claim ingestion DTO with explicit effective-time
// interval and known-at metadata.
type IngestClaimReq struct {
	SpacePath         string                    `json:"space_path,omitempty"`
	Claim             domain.Claim              `json:"claim"`
	EffectiveInterval *domain.EffectiveInterval `json:"effective_interval,omitempty"`
	KnownAt           *time.Time                `json:"known_at,omitempty"`
}

type ObservationIngestReq = IngestObservationReq
type ClaimIngestReq = IngestClaimReq

// QuerySchemaDepsReq requests bounded schema dependency rows for target entity
// ids (instance_of, subtype_of, and process_bind only).
//
// AsOfSeq optionally selects a historical sequence cut that the SpaceActor must
// apply before the bounded read. A nil pointer means the current state, while an
// explicit value (including 0) selects that exact cut. When Cursor is non-empty
// the request must repeat the same AsOfSeq that produced the cursor; the
// SpaceActor must reject a continuation whose cut differs from the cursor's
// bound cut once the behavior lands.
type QuerySchemaDepsReq struct {
	EntityIDs []string `json:"entity_ids"`
	Limit     int      `json:"limit,omitempty"`
	Cursor    string   `json:"cursor,omitempty"`
	AsOfSeq   *uint64  `json:"as_of_seq,omitempty"`
}

// AsOfSequence returns the selected historical cut and whether one was supplied.
// A nil AsOfSeq reports (0, false), meaning the current state.
func (r QuerySchemaDepsReq) AsOfSequence() (uint64, bool) {
	if r.AsOfSeq == nil {
		return 0, false
	}
	return *r.AsOfSeq, true
}

type QuerySchemaDepsResp struct {
	Facts      []domain.SignedFactRecord `json:"facts,omitempty"`
	NextCursor string                    `json:"next_cursor,omitempty"`
	Truncated  bool                      `json:"truncated,omitempty"`
	RowsRead   int                       `json:"rows_read"`
	// AsOfSeq echoes the bound historical cut served by this page; nil means
	// the response reflects the current state.
	AsOfSeq *uint64 `json:"as_of_seq,omitempty"`
}

// AsOfSequence returns the bound historical cut and whether one was served.
func (r QuerySchemaDepsResp) AsOfSequence() (uint64, bool) {
	if r.AsOfSeq == nil {
		return 0, false
	}
	return *r.AsOfSeq, true
}
