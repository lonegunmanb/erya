package actorhost

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorrt"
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
	case "ReceiveProjection":
		if dom.LastUnlinked == nil {
			return env
		}
		payload, err := json.Marshal(space.ReceiveProjReq{
			SpacePath: env.TargetActorID,
			Unlinked:  true,
			LinkID:    dom.LastUnlinked.LinkID,
			Epoch:     dom.LastUnlinked.Epoch,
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
	case "ReceiveProjection":
		via, linkID := projectionRouting(env.Payload, env.TargetActorID)
		proj, ok := selectPendingProjection(dom.PendingProjections[via], linkID)
		if !ok {
			return env
		}
		payload, err := json.Marshal(space.ReceiveProjReq{
			SpacePath: env.TargetActorID,
			LinkID:    proj.LinkID,
			Epoch:     proj.Epoch,
			Facts:     proj.Facts,
		})
		if err != nil {
			return env
		}
		env.Payload = payload
	}
	return env
}

type projectionRoutingPayload struct {
	ViaSpace string `json:"via_space"`
	LinkID   string `json:"link_id"`
}

func projectionRouting(raw json.RawMessage, fallbackVia string) (string, string) {
	var routing projectionRoutingPayload
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &routing)
	}
	if routing.ViaSpace == "" {
		routing.ViaSpace = fallbackVia
	}
	return routing.ViaSpace, routing.LinkID
}

func selectPendingProjection(byLink map[string]space.PendingProjPayload, linkHint string) (space.PendingProjPayload, bool) {
	if len(byLink) == 0 {
		return space.PendingProjPayload{}, false
	}
	if linkHint != "" {
		proj, ok := byLink[linkHint]
		if !ok {
			return space.PendingProjPayload{}, false
		}
		return normalizePendingProjection(proj, linkHint), true
	}
	keys := make([]string, 0, len(byLink))
	for key := range byLink {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	chosenKey := keys[0]
	chosen := byLink[chosenKey]
	for _, key := range keys[1:] {
		if byLink[key].Epoch > chosen.Epoch {
			chosenKey = key
			chosen = byLink[key]
		}
	}
	return normalizePendingProjection(chosen, chosenKey), true
}

func normalizePendingProjection(proj space.PendingProjPayload, key string) space.PendingProjPayload {
	if proj.LinkID == "" {
		proj.LinkID = key
	}
	return proj
}

// assignSpaceProjectionLink binds each newly staged DispatchProjection
// ReceiveProjection outbox entry to one dirty link snapshot before the
// outbox transformer runs. The generated actor envelope carries only the via
// space path, which cannot distinguish several dirty links mounted at the
// same destination; binding the link identity here keeps delivery exact.
func assignSpaceProjectionLink(
	_ context.Context,
	env *actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain],
) error {
	for i := range env.Outbox {
		entry := &env.Outbox[i]
		if entry.TargetMethod != "ReceiveProjection" || entry.SenderActorType != spaceActorType {
			continue
		}
		routing := projectionRoutingPayload{}
		if len(entry.Payload) > 0 {
			_ = json.Unmarshal(entry.Payload, &routing)
		}
		if routing.LinkID != "" {
			continue
		}
		via := routing.ViaSpace
		if via == "" {
			via = entry.TargetActorID
		}
		linkID, ok := nextUndispatchedProjectionLink(env.Domain, via)
		if !ok {
			continue
		}
		raw, err := json.Marshal(projectionRoutingPayload{ViaSpace: via, LinkID: linkID})
		if err != nil {
			return err
		}
		entry.Payload = raw
		markProjectionDispatched(&env.Domain, via, linkID)
	}
	return nil
}

func nextUndispatchedProjectionLink(dom space.SpaceDomain, via string) (string, bool) {
	byLink := dom.PendingProjections[via]
	if len(byLink) == 0 {
		return "", false
	}
	keys := make([]string, 0, len(byLink))
	for key := range byLink {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	dispatched := dom.DispatchedProjections[via]
	for _, key := range keys {
		if !dispatched[key] {
			return key, true
		}
	}
	return keys[0], true
}

func markProjectionDispatched(dom *space.SpaceDomain, via, linkID string) {
	if dom.DispatchedProjections == nil {
		dom.DispatchedProjections = make(map[string]map[string]bool)
	}
	if dom.DispatchedProjections[via] == nil {
		dom.DispatchedProjections[via] = make(map[string]bool)
	}
	dom.DispatchedProjections[via][linkID] = true
}
