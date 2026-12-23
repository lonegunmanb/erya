package space

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"slices"
	"sync"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/persistcodec"
)

type SpaceDomain struct {
	State domain.SpaceState `json:"state"`
	// LastEvents carries the freshly decided events into the outgoing outbox
	// transformer during the same SaveAtomic turn. It is intentionally
	// transient: outbox payloads are transformed before persistence.
	LastEvents []domain.CognitiveEvent `json:"-"`

	cachedJSON []byte
	cachedFP   uint64
}

func (d SpaceDomain) Clone() SpaceDomain {
	out := SpaceDomain{State: d.State.Clone()}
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

type spaceDomainEnvelope struct {
	Encoding string `json:"encoding"`
	Payload  []byte `json:"payload"`
}

type spaceDomainWire struct {
	State      []byte
	LastEvents []domain.CognitiveEvent `json:",omitempty"`
}

// MarshalJSON persists the space state through a compact binary payload instead
// of reflection-heavy JSON maps. Derived adjacency is omitted and rebuilt lazily
// by readers that need it.
func (d SpaceDomain) MarshalJSON() ([]byte, error) {
	if len(d.cachedJSON) > 0 {
		return d.cachedJSON, nil
	}
	statePayload, err := d.State.EncodePersist()
	if err != nil {
		return nil, err
	}
	payload, err := persistcodec.Marshal(spaceDomainWire{State: statePayload, LastEvents: d.LastEvents})
	if err != nil {
		return nil, err
	}
	compressed, err := persistcodec.Compress(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(spaceDomainEnvelope{Encoding: "bin-v1-flate", Payload: compressed})
}

type spaceDomainCacheEntry struct {
	raw    []byte
	state  domain.SpaceState
	events []domain.CognitiveEvent
	fp     uint64
}

var (
	spaceDomainCacheSeed = maphash.MakeSeed()
	spaceDomainCacheMu   sync.Mutex
	spaceDomainCache     = map[uint64]*spaceDomainCacheEntry{}
	spaceDomainCacheRing []uint64
)

const maxSpaceDomainCacheEntries = 16

func cloneSpaceEvents(in []domain.CognitiveEvent) []domain.CognitiveEvent {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.CognitiveEvent, len(in))
	for i, event := range in {
		out[i] = cloneCognitiveEvent(event)
	}
	return out
}

func lookupSpaceDomainCache(data []byte) (domain.SpaceState, []domain.CognitiveEvent, uint64, []byte, bool) {
	key := maphash.Bytes(spaceDomainCacheSeed, data)
	spaceDomainCacheMu.Lock()
	entry := spaceDomainCache[key]
	spaceDomainCacheMu.Unlock()
	if entry == nil || !bytes.Equal(entry.raw, data) {
		return domain.SpaceState{}, nil, 0, nil, false
	}
	return entry.state, entry.events, entry.fp, entry.raw, true
}

func storeSpaceDomainCache(data []byte, state domain.SpaceState, events []domain.CognitiveEvent, _ uint64) {
	key := maphash.Bytes(spaceDomainCacheSeed, data)
	clonedState := state.Clone()
	clonedEvents := cloneSpaceEvents(events)
	entry := &spaceDomainCacheEntry{
		raw:    bytes.Clone(data),
		state:  clonedState,
		events: clonedEvents,
		fp:     clonedState.PersistFingerprint(),
	}
	spaceDomainCacheMu.Lock()
	if _, exists := spaceDomainCache[key]; !exists {
		if len(spaceDomainCacheRing) >= maxSpaceDomainCacheEntries {
			old := spaceDomainCacheRing[0]
			spaceDomainCacheRing = spaceDomainCacheRing[1:]
			delete(spaceDomainCache, old)
		}
		spaceDomainCacheRing = append(spaceDomainCacheRing, key)
	}
	spaceDomainCache[key] = entry
	spaceDomainCacheMu.Unlock()
}

func (d *SpaceDomain) UnmarshalJSON(data []byte) error {
	if state, events, fp, raw, ok := lookupSpaceDomainCache(data); ok {
		d.State = state
		d.LastEvents = events
		d.cachedJSON = raw
		d.cachedFP = fp
		return nil
	}
	var probe struct {
		Encoding string          `json:"encoding"`
		Payload  []byte          `json:"payload"`
		State    json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Encoding == "bin-v1" || probe.Encoding == "bin-v1-flate" {
		if len(probe.State) != 0 {
			return errors.New("space domain: mixed binary and legacy payload")
		}
		payload := probe.Payload
		if probe.Encoding == "bin-v1-flate" {
			var err error
			payload, err = persistcodec.Decompress(payload)
			if err != nil {
				return err
			}
		}
		var wire spaceDomainWire
		if err := persistcodec.Unmarshal(payload, &wire); err != nil {
			return err
		}
		state, err := domain.DecodeSpaceStatePersist(wire.State)
		if err != nil {
			return err
		}
		d.State = state
		d.LastEvents = wire.LastEvents
		d.cachedJSON = bytes.Clone(data)
		d.cachedFP = state.PersistFingerprint()
		storeSpaceDomainCache(data, state, wire.LastEvents, d.cachedFP)
		return nil
	}
	if probe.Encoding != "" || len(probe.Payload) != 0 {
		return fmt.Errorf("space domain: unsupported encoding %q", probe.Encoding)
	}
	if err := json.Unmarshal(data, (*spaceDomainLegacy)(d)); err != nil {
		return err
	}
	d.cachedJSON = bytes.Clone(data)
	d.cachedFP = d.State.PersistFingerprint()
	storeSpaceDomainCache(data, d.State, d.LastEvents, d.cachedFP)
	return nil
}

type spaceDomainLegacy SpaceDomain
