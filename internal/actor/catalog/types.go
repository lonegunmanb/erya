package catalog

import (
	"encoding/json"
	"slices"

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
	LastUnlinked  *domain.SymlinkDef     `json:"last_unlinked,omitempty"`
	OutboxHistory []CatalogOutboxPayload `json:"outbox_history,omitempty"`
}

func (d CatalogDomain) Clone() CatalogDomain {
	out := CatalogDomain{State: d.State.Clone()}
	if d.LastEvent != nil {
		ev := *d.LastEvent
		ev.RootObsIDs = slices.Clone(d.LastEvent.RootObsIDs)
		out.LastEvent = &ev
	}
	if d.LastUnlinked != nil {
		link := *d.LastUnlinked
		link.AllowedPredicates = slices.Clone(d.LastUnlinked.AllowedPredicates)
		out.LastUnlinked = &link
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
	for i := range d.OutboxHistory {
		if d.OutboxHistory[i].MessageID == "" {
			d.OutboxHistory[i].MessageID = messageID
			return
		}
	}
}

func (d *CatalogDomain) ReclaimOutbox(messageID string) {
	d.OutboxHistory = slices.DeleteFunc(d.OutboxHistory, func(entry CatalogOutboxPayload) bool {
		return entry.MessageID == messageID
	})
}
