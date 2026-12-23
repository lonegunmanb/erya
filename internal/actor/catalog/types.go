package catalog

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"slices"
	"sync"

	"github.com/lonegunmanb/erya/internal/domain"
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

	jsonCacheRaw []byte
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

type catalogDomainCodecAlias CatalogDomain

type catalogDomainJSONCacheEntry struct {
	raw    []byte
	domain CatalogDomain
}

var (
	catalogDomainJSONCacheSeed = maphash.MakeSeed()
	catalogDomainJSONCacheMu   sync.Mutex
	catalogDomainJSONCache     = map[uint64]*catalogDomainJSONCacheEntry{}
	catalogDomainJSONCacheRing []uint64
)

const maxCatalogDomainJSONCacheEntries = 8

// UnmarshalJSON decodes the rollback-readable state envelope and reuses a
// read-only decoded snapshot when the exact persisted bytes repeat. Callers
// that mutate pass through Clone, which clears the raw cache.
func (d *CatalogDomain) UnmarshalJSON(data []byte) error {
	key := maphash.Bytes(catalogDomainJSONCacheSeed, data)
	catalogDomainJSONCacheMu.Lock()
	entry := catalogDomainJSONCache[key]
	if entry != nil && bytes.Equal(entry.raw, data) {
		snapshot := CatalogDomain{State: entry.domain.State}
		if entry.domain.LastEvent != nil {
			ev := *entry.domain.LastEvent
			ev.RootObsIDs = slices.Clone(entry.domain.LastEvent.RootObsIDs)
			snapshot.LastEvent = &ev
		}
		if len(entry.domain.OutboxHistory) > 0 {
			snapshot.OutboxHistory = make([]CatalogOutboxPayload, len(entry.domain.OutboxHistory))
			for i := range entry.domain.OutboxHistory {
				snapshot.OutboxHistory[i] = entry.domain.OutboxHistory[i].Clone()
			}
		}
		raw := entry.raw
		catalogDomainJSONCacheMu.Unlock()
		*d = snapshot
		d.jsonCacheRaw = raw
		return nil
	}
	catalogDomainJSONCacheMu.Unlock()
	var alias catalogDomainCodecAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	out := CatalogDomain(alias)
	raw := bytes.Clone(data)
	catalogDomainJSONCacheMu.Lock()
	if _, exists := catalogDomainJSONCache[key]; !exists {
		if len(catalogDomainJSONCacheRing) >= maxCatalogDomainJSONCacheEntries {
			old := catalogDomainJSONCacheRing[0]
			catalogDomainJSONCacheRing = catalogDomainJSONCacheRing[1:]
			delete(catalogDomainJSONCache, old)
		}
		catalogDomainJSONCacheRing = append(catalogDomainJSONCacheRing, key)
	}
	catalogDomainJSONCache[key] = &catalogDomainJSONCacheEntry{raw: raw, domain: out}
	catalogDomainJSONCacheMu.Unlock()
	out.jsonCacheRaw = raw
	*d = out
	return nil
}

func (d CatalogDomain) MarshalJSON() ([]byte, error) {
	if len(d.jsonCacheRaw) > 0 {
		return d.jsonCacheRaw, nil
	}
	return json.Marshal(catalogDomainCodecAlias(d))
}

func (d *CatalogDomain) BindOutboxMessage(messageID string) {
	for i := range d.OutboxHistory {
		if d.OutboxHistory[i].MessageID == "" {
			d.OutboxHistory[i].MessageID = messageID
			d.jsonCacheRaw = nil
			return
		}
	}
}

func (d *CatalogDomain) ReclaimOutbox(messageID string) {
	d.OutboxHistory = slices.DeleteFunc(d.OutboxHistory, func(entry CatalogOutboxPayload) bool {
		return entry.MessageID == messageID
	})
	d.jsonCacheRaw = nil
}
