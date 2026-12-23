package actorhost

import (
	"encoding/json"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

var catalogDurableTransformer = catalogdomain.BuildCatalogOutboxTransformer()

// CatalogOutboxTransformer enriches catalog outbox envelopes from the
// authoritative post-save domain state, preferring the durable per-message
// outbox history so already-staged messages keep their original operation.
func CatalogOutboxTransformer(
	ctrl catalog.CatalogCtrl,
	dom catalog.CatalogDomain,
	env protocol.OutboxEnvelope,
) protocol.OutboxEnvelope {
	if hasCatalogHistory(dom, env) {
		return catalogDurableTransformer(ctrl, dom, env)
	}
	switch env.TargetMethod {
	case "AppendBatch":
		if dom.LastEvent == nil {
			return env
		}
		payload, err := json.Marshal(journal.AppendBatchReq{
			MessageID: env.MessageID,
			Events:    []domain.CognitiveEvent{*dom.LastEvent},
		})
		if err != nil {
			return env
		}
		env.Payload = payload
	}
	return env
}

func hasCatalogHistory(dom catalog.CatalogDomain, env protocol.OutboxEnvelope) bool {
	for i := range dom.OutboxHistory {
		entry := dom.OutboxHistory[i]
		if entry.MessageID == env.MessageID && entry.TargetMethod == env.TargetMethod {
			return true
		}
	}
	return false
}

// SpaceOutboxTransformer enriches space outbox envelopes from the
// authoritative post-save domain state and control revision.
func SpaceOutboxTransformer(
	_ space.SpaceCtrl,
	dom space.SpaceDomain,
	env protocol.OutboxEnvelope,
) protocol.OutboxEnvelope {
	switch env.TargetMethod {
	case "AppendBatch":
		payload, err := json.Marshal(journal.AppendBatchReq{
			MessageID: env.MessageID,
			Events:    dom.LastEvents,
		})
		if err != nil {
			return env
		}
		env.Payload = payload
	case "SyncFootprint":
		state := dom.State.Clone()
		payload, err := json.Marshal(catalog.SyncFootprintReq{
			SpacePath:  state.SpacePath,
			SpaceState: state,
		})
		if err != nil {
			return env
		}
		env.Payload = payload
	}
	return env
}
