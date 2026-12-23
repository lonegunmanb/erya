package actorhost

import (
	"context"
	"encoding/json"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const retiredProjectionMethod = "ReceiveProjection"

// isRetiredProjectionOutboxEntry matches exactly the pre-039 v1 projection
// delivery messages that no longer have a receiving actor method.
func isRetiredProjectionOutboxEntry(env protocol.OutboxEnvelope) bool {
	if env.TargetMethod != retiredProjectionMethod {
		return false
	}
	switch env.Boundary {
	case protocol.BoundaryCatalogToSpace, protocol.BoundarySymlinkProjection:
		return true
	default:
		return false
	}
}

// migrateRetiredOutbox terminally settles persisted pre-039 projection outbox
// entries in place while preserving live entries, ordering and sequencing.
func migrateRetiredOutbox(ctx context.Context, sm actor.StateManagerContext) error {
	if sm == nil {
		return nil
	}
	exists, err := sm.Contains(ctx, actorrt.KeyActorEnvelope)
	if err != nil || !exists {
		return err
	}
	var env actorrt.PersistedEnvelope[json.RawMessage, json.RawMessage]
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		return err
	}
	live := make([]protocol.OutboxEnvelope, 0, len(env.Outbox))
	removed := false
	for i := range env.Outbox {
		if isRetiredProjectionOutboxEntry(env.Outbox[i]) {
			removed = true
			continue
		}
		live = append(live, env.Outbox[i])
	}
	if !removed {
		return nil
	}
	if len(live) == 0 {
		live = nil
	}
	env.Outbox = live
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, env); err != nil {
		return err
	}
	return sm.Save(ctx)
}
