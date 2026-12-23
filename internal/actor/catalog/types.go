package catalog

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

type CatalogOutboxPayload struct {
	MessageID       string          `json:"message_id,omitempty"`
	Boundary        string          `json:"boundary"`
	TargetActorType string          `json:"target_actor_type"`
	TargetActorID   string          `json:"target_actor_id"`
	TargetMethod    string          `json:"target_method"`
	Payload         json.RawMessage `json:"payload"`
}

func (p CatalogOutboxPayload) Clone() CatalogOutboxPayload {
	out := p
	out.Payload = slices.Clone(p.Payload)
	return out
}

type CatalogDomain struct {
	State         domain.CatalogState    `json:"state"`
	LastEvent     *domain.CognitiveEvent `json:"last_event,omitempty"`
	OutboxHistory []CatalogOutboxPayload `json:"outbox_history,omitempty"`

	cachedJSON []byte
	cachedFP   uint64
}

func (d CatalogDomain) Clone() CatalogDomain {
	out := CatalogDomain{State: d.State.Clone()}
	if d.LastEvent != nil {
		ev := *d.LastEvent
		ev.RootObsIDs = slices.Clone(d.LastEvent.RootObsIDs)
		out.LastEvent = &ev
	}
	if len(d.OutboxHistory) > 0 {
		out.OutboxHistory = make([]CatalogOutboxPayload, len(d.OutboxHistory))
		for i := range d.OutboxHistory {
			out.OutboxHistory[i] = d.OutboxHistory[i].Clone()
		}
	}
	return out
}

func (d *CatalogDomain) BindOutboxMessage(messageID string) {
	d.cachedJSON = nil
	for i := range d.OutboxHistory {
		if d.OutboxHistory[i].MessageID == "" {
			d.OutboxHistory[i].MessageID = messageID
			return
		}
	}
}

func (d *CatalogDomain) ReclaimOutbox(messageID string) {
	d.cachedJSON = nil
	d.OutboxHistory = slices.DeleteFunc(d.OutboxHistory, func(entry CatalogOutboxPayload) bool {
		return entry.MessageID == messageID
	})
}

type catalogDomainEnvelope struct {
	Encoding string `json:"encoding"`
	Payload  []byte `json:"payload"`
}

type catalogDomainWire struct {
	State         []byte
	LastEvent     *domain.CognitiveEvent
	OutboxHistory []CatalogOutboxPayload
}

func (d CatalogDomain) MarshalJSON() ([]byte, error) {
	if len(d.cachedJSON) > 0 {
		return d.cachedJSON, nil
	}
	statePayload, err := d.State.EncodePersist()
	if err != nil {
		return nil, err
	}
	wire := catalogDomainWire{
		State:         statePayload,
		LastEvent:     d.LastEvent,
		OutboxHistory: d.OutboxHistory,
	}
	payload, err := persistcodec.Marshal(wire)
	if err != nil {
		return nil, err
	}
	compressed, err := persistcodec.Compress(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(catalogDomainEnvelope{Encoding: "bin-v1-flate", Payload: compressed})
}

func catalogDomainFingerprint(state domain.CatalogState, lastEvent *domain.CognitiveEvent, history []CatalogOutboxPayload) uint64 {
	h := persistcodec.NewHash()
	h.U64(state.PersistFingerprint())
	if lastEvent == nil {
		h.U64(0)
	} else {
		h.U64(1)
		lastEvent.HashInto(h)
	}
	h.U64(0x9200 ^ uint64(len(history)))
	for _, entry := range history {
		h.Str(entry.MessageID)
		h.Str(entry.Boundary)
		h.Str(entry.TargetActorType)
		h.Str(entry.TargetActorID)
		h.Str(entry.TargetMethod)
		h.Add(entry.Payload)
	}
	return h.Sum()
}

type catalogDomainCacheEntry struct {
	raw       []byte
	state     domain.CatalogState
	lastEvent *domain.CognitiveEvent
	history   []CatalogOutboxPayload
	fp        uint64
}

var (
	catalogDomainCacheSeed = maphash.MakeSeed()
	catalogDomainCacheMu   sync.Mutex
	catalogDomainCache     = map[uint64]*catalogDomainCacheEntry{}
	catalogDomainCacheRing []uint64
)

const maxCatalogDomainCacheEntries = 16

func cloneCatalogHistory(in []CatalogOutboxPayload) []CatalogOutboxPayload {
	if len(in) == 0 {
		return nil
	}
	out := make([]CatalogOutboxPayload, len(in))
	for i := range in {
		out[i] = in[i].Clone()
	}
	return out
}

func cloneCatalogEvent(event *domain.CognitiveEvent) *domain.CognitiveEvent {
	if event == nil {
		return nil
	}
	copied := *event
	copied.RootObsIDs = slices.Clone(event.RootObsIDs)
	return &copied
}

func lookupCatalogDomainCache(data []byte) (domain.CatalogState, *domain.CognitiveEvent, []CatalogOutboxPayload, uint64, []byte, bool) {
	key := maphash.Bytes(catalogDomainCacheSeed, data)
	catalogDomainCacheMu.Lock()
	entry := catalogDomainCache[key]
	catalogDomainCacheMu.Unlock()
	if entry == nil || !bytes.Equal(entry.raw, data) {
		return domain.CatalogState{}, nil, nil, 0, nil, false
	}
	return entry.state, cloneCatalogEvent(entry.lastEvent), cloneCatalogHistory(entry.history), entry.fp, entry.raw, true
}

func storeCatalogDomainCache(data []byte, state domain.CatalogState, lastEvent *domain.CognitiveEvent, history []CatalogOutboxPayload, _ uint64) {
	key := maphash.Bytes(catalogDomainCacheSeed, data)
	clonedState := state.Clone()
	clonedEvent := cloneCatalogEvent(lastEvent)
	clonedHistory := cloneCatalogHistory(history)
	entry := &catalogDomainCacheEntry{
		raw:       bytes.Clone(data),
		state:     clonedState,
		lastEvent: clonedEvent,
		history:   clonedHistory,
		fp:        catalogDomainFingerprint(clonedState, clonedEvent, clonedHistory),
	}
	catalogDomainCacheMu.Lock()
	if _, exists := catalogDomainCache[key]; !exists {
		if len(catalogDomainCacheRing) >= maxCatalogDomainCacheEntries {
			old := catalogDomainCacheRing[0]
			catalogDomainCacheRing = catalogDomainCacheRing[1:]
			delete(catalogDomainCache, old)
		}
		catalogDomainCacheRing = append(catalogDomainCacheRing, key)
	}
	catalogDomainCache[key] = entry
	catalogDomainCacheMu.Unlock()
}

func (d *CatalogDomain) UnmarshalJSON(data []byte) error {
	if state, lastEvent, history, fp, raw, ok := lookupCatalogDomainCache(data); ok {
		d.State = state
		d.LastEvent = lastEvent
		d.OutboxHistory = history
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
			return errors.New("catalog domain: mixed binary and legacy payload")
		}
		payload := probe.Payload
		if probe.Encoding == "bin-v1-flate" {
			var err error
			payload, err = persistcodec.Decompress(payload)
			if err != nil {
				return err
			}
		}
		var wire catalogDomainWire
		if err := persistcodec.Unmarshal(payload, &wire); err != nil {
			return err
		}
		state, err := domain.DecodeCatalogStatePersist(wire.State)
		if err != nil {
			return err
		}
		d.State = state
		d.LastEvent = wire.LastEvent
		d.OutboxHistory = wire.OutboxHistory
		d.cachedJSON = bytes.Clone(data)
		d.cachedFP = catalogDomainFingerprint(state, wire.LastEvent, wire.OutboxHistory)
		storeCatalogDomainCache(data, state, wire.LastEvent, wire.OutboxHistory, d.cachedFP)
		return nil
	}
	if probe.Encoding != "" || len(probe.Payload) != 0 {
		return fmt.Errorf("catalog domain: unsupported encoding %q", probe.Encoding)
	}
	if err := json.Unmarshal(data, (*catalogDomainLegacy)(d)); err != nil {
		return err
	}
	d.cachedJSON = bytes.Clone(data)
	d.cachedFP = catalogDomainFingerprint(d.State, d.LastEvent, d.OutboxHistory)
	storeCatalogDomainCache(data, d.State, d.LastEvent, d.OutboxHistory, d.cachedFP)
	return nil
}

type catalogDomainLegacy CatalogDomain
