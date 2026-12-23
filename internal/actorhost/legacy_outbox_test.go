package actorhost

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

func TestRetiredProjectionOutboxEntry_Classification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  protocol.OutboxEnvelope
		want bool
	}{
		{"symlink_projection_retired", protocol.OutboxEnvelope{TargetMethod: "ReceiveProjection", Boundary: protocol.BoundarySymlinkProjection}, true},
		{"catalog_to_space_retired", protocol.OutboxEnvelope{TargetMethod: "ReceiveProjection", Boundary: protocol.BoundaryCatalogToSpace}, true},
		{"live_journal_append", protocol.OutboxEnvelope{TargetMethod: "AppendBatch", Boundary: protocol.BoundarySpaceToJournal}, false},
		{"live_catalog_sync", protocol.OutboxEnvelope{TargetMethod: "SyncFootprint", Boundary: protocol.BoundarySpaceToCatalog}, false},
		{"projection_method_other_boundary", protocol.OutboxEnvelope{TargetMethod: "ReceiveProjection", Boundary: protocol.BoundarySpaceToJournal}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetiredProjectionOutboxEntry(tc.env); got != tc.want {
				t.Fatalf("isRetiredProjectionOutboxEntry(%+v) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

func TestLegacyProjectionOutboxHeadMigratesAndLiveEntriesDrainInOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	seedSpaces(t, ctx, cluster, admin)
	mustDrain(t, cluster)

	beforeSpace := journalRecordCount(t, ctx, cluster, admin)
	spacePath := "/china/pudong"
	liveIDs, nextSeq := queueLiveSpaceMutations(t, ctx, cluster, admin, spacePath,
		"legacy-live-one", "legacy-live-two")
	cluster.pub.setBus(newWorkingBus(t, cluster))

	sm := cluster.spaceHarness.StateManager(spacePath)
	injectLegacyHead(t, ctx, sm, protocol.OutboxEnvelope{
		MessageID:       "legacy-symlink-projection",
		Boundary:        protocol.BoundarySymlinkProjection,
		SenderActorType: spaceActorType,
		SenderActorID:   spacePath,
		TargetActorType: spaceActorType,
		TargetActorID:   "/legacy-mount",
		TargetMethod:    "ReceiveProjection",
		Payload:         json.RawMessage(`{"link_id":"old-link","via_space_path":"/legacy-mount","via_epoch":1}`),
	})
	// Simulate a process restart/upgrade so the actor re-activates from the
	// persisted pre-039 envelope and runs the cutover migration.
	cluster.spaceHarness.SimulateDeactivate(spacePath)

	triggerSpaceReminder(t, ctx, cluster, spacePath, "space-outbox-ack")
	mustDrain(t, cluster)

	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read migrated space envelope: %v", err)
	}
	if len(env.Outbox) != 0 {
		t.Fatalf("live entries did not drain after retired head migration: %+v (expected live %v)", env.Outbox, liveIDs)
	}
	if env.NextOutboxSeq != nextSeq {
		t.Fatalf("migration changed durable sequencing: got %d want %d", env.NextOutboxSeq, nextSeq)
	}
	afterSpace := journalRecordCount(t, ctx, cluster, admin)
	if afterSpace != beforeSpace+2 {
		t.Fatalf("journal record count did not advance by live entries: before=%d after=%d", beforeSpace, afterSpace)
	}
	assertSummaryOrder(t, pollRecords(t, ctx, cluster, admin), "legacy-live-one", "legacy-live-two")
}

func TestLegacyCatalogToSpaceProjectionOutboxHeadMigratesAndLiveEntriesDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cluster := mustNewCluster(t)
	admin := adminPrincipal()
	seedSpaces(t, ctx, cluster, admin)
	mustDrain(t, cluster)

	before := journalRecordCount(t, ctx, cluster, admin)
	holdingBus := newRejectingBus(t)
	cluster.pub.setBus(holdingBus)
	resp := applyCatalog(t, ctx, cluster, catalog.CatalogCommandReq{
		Kind: catalog.CmdCreateSpace, Actor: admin, SpacePath: "/legacy-catalog-live", ExplicitMode: autoMode(),
	})
	if !resp.Accepted {
		t.Fatalf("catalog live command rejected: %+v", resp)
	}
	sm := cluster.catalogHarness.StateManager(globalActorID)
	var queued actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &queued); err != nil {
		t.Fatalf("read queued catalog envelope: %v", err)
	}
	if len(queued.Outbox) == 0 {
		t.Fatal("expected live catalog outbox entry before injection")
	}
	liveIDs := make([]string, len(queued.Outbox))
	for i, entry := range queued.Outbox {
		liveIDs[i] = entry.MessageID
	}
	nextSeq := queued.NextOutboxSeq
	cluster.pub.setBus(newWorkingBus(t, cluster))

	injectLegacyHead(t, ctx, sm, protocol.OutboxEnvelope{
		MessageID:       "legacy-catalog-to-space-projection",
		Boundary:        protocol.BoundaryCatalogToSpace,
		SenderActorType: catalogActorType,
		SenderActorID:   globalActorID,
		TargetActorType: spaceActorType,
		TargetActorID:   "/legacy-mount",
		TargetMethod:    "ReceiveProjection",
		Payload:         json.RawMessage(`{"via_space_path":"/legacy-mount","via_epoch":1}`),
	})
	// Simulate a process restart/upgrade so the catalog actor re-activates from
	// the persisted pre-039 envelope and runs the cutover migration.
	cluster.catalogHarness.SimulateDeactivate(globalActorID)

	triggerCatalogReminder(t, ctx, cluster, "catalog-outbox-ack")
	mustDrain(t, cluster)

	var env actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read migrated catalog envelope: %v", err)
	}
	if len(env.Outbox) != 0 {
		t.Fatalf("live catalog entries did not drain after retired head migration: %+v (expected live %v)", env.Outbox, liveIDs)
	}
	if env.NextOutboxSeq != nextSeq {
		t.Fatalf("catalog migration changed durable sequencing: got %d want %d", env.NextOutboxSeq, nextSeq)
	}
	after := journalRecordCount(t, ctx, cluster, admin)
	if after != before+1 {
		t.Fatalf("journal count did not advance by live catalog entry: before=%d after=%d", before, after)
	}
	sawCreated := false
	for _, record := range pollRecords(t, ctx, cluster, admin) {
		if record.Event.SpacePath == "/legacy-catalog-live" {
			sawCreated = true
			break
		}
	}
	if !sawCreated {
		t.Fatal("journal missing live catalog space creation event")
	}
}

func queueLiveSpaceMutations(
	t *testing.T,
	ctx context.Context,
	cluster *MemCluster,
	admin protocol.CallerPrincipal,
	spacePath string,
	summaries ...string,
) ([]string, uint64) {
	t.Helper()
	cluster.pub.setBus(newRejectingBus(t))
	cat := mustCatalogSnapshot(t, ctx, cluster).Catalog
	for _, summary := range summaries {
		obsID := "obs-" + summary
		resp, err := cluster.Space(spacePath).ApplyMutation(ctx, space.ApplyMutationReq{
			SpacePath: spacePath, Catalog: cat, Principal: admin, Summary: summary,
			Mutation: domain.WriteMutation{Observations: []domain.Observation{{
				ID: obsID, SpacePath: spacePath, SourceID: "src-" + obsID,
				SourceKind: domain.SourceDirectRecord, Excerpt: summary, Author: admin,
			}}},
		})
		if err != nil || resp == nil || !resp.Accepted || resp.Result.Outcome != domain.OutcomeCommitted {
			t.Fatalf("queue live mutation %q failed: resp=%+v err=%v", summary, resp, err)
		}
	}
	var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
	if err := cluster.spaceHarness.StateManager(spacePath).Get(ctx, actorrt.KeyActorEnvelope, &env); err != nil {
		t.Fatalf("read queued space envelope: %v", err)
	}
	if len(env.Outbox) < len(summaries) {
		t.Fatalf("expected queued live space entries, got %d: %+v", len(env.Outbox), env.Outbox)
	}
	ids := make([]string, len(env.Outbox))
	for i, entry := range env.Outbox {
		ids[i] = entry.MessageID
	}
	return ids, env.NextOutboxSeq
}

func injectLegacyHead(t *testing.T, ctx context.Context, sm actor.StateManagerContext, legacy protocol.OutboxEnvelope) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &raw); err != nil {
		t.Fatalf("read envelope map: %v", err)
	}
	var outbox []protocol.OutboxEnvelope
	if rawOutbox, ok := raw["outbox"]; ok && len(rawOutbox) > 0 && string(rawOutbox) != "null" {
		if err := json.Unmarshal(rawOutbox, &outbox); err != nil {
			t.Fatalf("decode outbox: %v", err)
		}
	}
	outbox = append([]protocol.OutboxEnvelope{legacy}, outbox...)
	encoded, err := json.Marshal(outbox)
	if err != nil {
		t.Fatalf("encode outbox: %v", err)
	}
	raw["outbox"] = encoded
	buffer, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode legacy envelope: %v", err)
	}
	if err := sm.Set(ctx, actorrt.KeyActorEnvelope, json.RawMessage(buffer)); err != nil {
		t.Fatalf("stage legacy envelope: %v", err)
	}
	if err := sm.Save(ctx); err != nil {
		t.Fatalf("save legacy envelope: %v", err)
	}
}

func newWorkingBus(t *testing.T, cluster *MemCluster) *relay.InMemoryBus {
	t.Helper()
	bus := relay.NewInMemoryBus(cluster.invoker, relay.BusOptions{DisableWakeWait: true})
	old := cluster.bus
	cluster.bus = bus
	if old != nil {
		if err := old.Close(); err != nil {
			t.Fatalf("close old bus: %v", err)
		}
	}
	t.Cleanup(func() {
		if err := bus.Close(); err != nil {
			t.Errorf("bus.Close: %v", err)
		}
	})
	return bus
}

func triggerSpaceReminder(t *testing.T, ctx context.Context, cluster *MemCluster, actorID, name string) {
	t.Helper()
	payload, err := json.Marshal(name)
	if err != nil {
		t.Fatalf("marshal reminder name: %v", err)
	}
	if _, err := cluster.Invoker().InvokeActor(ctx, spaceActorType, actorID, "DispatchReminder", payload); err != nil {
		t.Fatalf("space DispatchReminder: %v", err)
	}
}

func triggerCatalogReminder(t *testing.T, ctx context.Context, cluster *MemCluster, name string) {
	t.Helper()
	payload, err := json.Marshal(name)
	if err != nil {
		t.Fatalf("marshal reminder name: %v", err)
	}
	if _, err := cluster.Invoker().InvokeActor(ctx, catalogActorType, globalActorID, "DispatchReminder", payload); err != nil {
		t.Fatalf("catalog DispatchReminder: %v", err)
	}
}

func assertSummaryOrder(t *testing.T, records []domain.JournalRecord, want ...string) {
	t.Helper()
	got := make([]string, 0, len(want))
	for _, record := range records {
		for _, summary := range want {
			if record.Event.Summary == summary {
				got = append(got, summary)
				break
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("journal summary occurrences = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("journal summary order = %v, want %v", got, want)
		}
	}
}
