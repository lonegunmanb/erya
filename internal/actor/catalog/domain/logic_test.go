package domain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	journaldomain "github.com/lonegunmanb/erya/internal/actor/journal/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
	"github.com/lonegunmanb/erya/tools/specgen"
)

func TestGeneratedGoMatchesSpec(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/catalog/space_catalog_spec.go")
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	files, err := specgen.GenerateGo(ir, specgen.GoGenOptions{})
	if err != nil {
		t.Fatalf("GenerateGo: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 generated files, got %d", len(files))
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatalf("read generated %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("generated file %s drifted from spec; re-run specgen", name)
		}
	}
}

func TestGeneratedSpaceCatalogTLAInvariants(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/catalog/space_catalog_spec.go")
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	wantFile, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "verification", "tla", "generated", "SpaceCatalog.tla"))
	if err != nil {
		t.Fatalf("read generated SpaceCatalog.tla: %v", err)
	}
	if !bytes.Equal(wantFile, tlaBytes) {
		t.Fatal("generated SpaceCatalog.tla drifted from spec; re-run specgen")
	}
	wantCfg, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "verification", "tla", "generated", "SpaceCatalog.cfg"))
	if err != nil {
		t.Fatalf("read generated SpaceCatalog.cfg: %v", err)
	}
	if !bytes.Equal(wantCfg, cfgBytes) {
		t.Fatal("generated SpaceCatalog.cfg drifted from spec; re-run specgen")
	}
	block := func(header string) string {
		t.Helper()
		start := strings.Index(string(tlaBytes), header)
		if start < 0 {
			t.Fatalf("generated model missing %s", header)
		}
		rest := string(tlaBytes)[start:]
		if end := strings.Index(rest, "\n\n"); end >= 0 {
			return rest[:end]
		}
		return rest
	}
	inv := block("EpochPositive ==")
	if !strings.Contains(inv, "(epoch >= 1)") {
		t.Fatalf("EpochPositive invariant missing monotonic epoch guard:\n%s", inv)
	}
	sync := block("SyncFootprint_RPC ==")
	if strings.Contains(sync, "Append(outbox") {
		t.Fatalf("SyncFootprint must never append a journal outbox message:\n%s", sync)
	}
	if !strings.Contains(string(cfgBytes), "INVARIANT EpochPositive") {
		t.Fatal("generated cfg missing EpochPositive invariant")
	}
	for _, retired := range []string{
		"BeginCoordination", "FinishCoordination",
		"DispatchProjection", "ReceiveProjection", "CATALOG_TO_SPACE",
	} {
		if strings.Contains(string(tlaBytes), retired) {
			t.Fatalf("generated model retained retired v1 token %q", retired)
		}
	}
}

func catalogAdmin() protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: "user:admin"}
}

func catalogUser(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: id}
}

func catalogAgent(id string) protocol.CallerPrincipal {
	return protocol.CallerPrincipal{
		Kind:           protocol.PrincipalAgent,
		IdentityID:     id,
		OnBehalfOfUser: "user:admin",
	}
}

type catalogAppendedBatch struct {
	MessageID string
	Events    []domain.CognitiveEvent
}

type memInvoker struct {
	catalog *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	journal *actorrt.MemHarness[*journal.EventJournalActor]
	empty   chan<- struct{}

	mu              sync.Mutex
	appended        []catalogAppendedBatch
	failJournal     bool
	journalAttempts chan struct{}
}

func (i *memInvoker) setFailJournal(fail bool) {
	i.mu.Lock()
	i.failJournal = fail
	i.mu.Unlock()
	if fail {
		for {
			select {
			case <-i.journalAttempts:
			default:
				return
			}
		}
	}
}

func (i *memInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	jsonPayload []byte,
) ([]byte, error) {
	switch actorType {
	case "SpaceCatalogActor":
		return i.invokeCatalog(ctx, actorID, method, jsonPayload)
	case "EventJournalActor":
		return i.invokeJournal(ctx, actorID, method, jsonPayload)
	default:
		return nil, fmt.Errorf("unexpected actor %q method %q", actorType, method)
	}
}

func (i *memInvoker) invokeCatalog(
	ctx context.Context,
	actorID, method string,
	payload []byte,
) ([]byte, error) {
	actor := i.catalog.GetOrActivate(actorID)
	switch method {
	case "ApplyCatalogCommand":
		var req catalog.CatalogCommandReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.ApplyCatalogCommand(ctx, req)
		return encodeResponse(resp, err)
	case "SyncFootprint":
		var req catalog.SyncFootprintReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.SyncFootprint(ctx, req)
		return encodeResponse(resp, err)
	case "GetCatalogSnapshot":
		var req catalog.GetCatalogReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.GetCatalogSnapshot(ctx, req)
		return encodeResponse(resp, err)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.AckOutbox(ctx, &req)
		if err == nil && resp != nil && resp.Empty {
			select {
			case i.empty <- struct{}{}:
			default:
			}
		}
		return encodeResponse(resp, err)
	default:
		return nil, fmt.Errorf("unexpected %s method %q", "SpaceCatalogActor", method)
	}
}

func (i *memInvoker) invokeJournal(
	ctx context.Context,
	actorID, method string,
	payload []byte,
) ([]byte, error) {
	actor := i.journal.GetOrActivate(actorID)
	switch method {
	case "AppendBatch":
		select {
		case i.journalAttempts <- struct{}{}:
		default:
		}
		i.mu.Lock()
		failing := i.failJournal
		i.mu.Unlock()
		if failing {
			return nil, errors.New("journal temporarily unavailable")
		}
		var req journal.AppendBatchReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		i.mu.Lock()
		i.appended = append(i.appended, catalogAppendedBatch{MessageID: req.MessageID, Events: req.Events})
		i.mu.Unlock()
		resp, err := actor.AppendBatch(ctx, req)
		return encodeResponse(resp, err)
	case "PollEvents":
		var req journal.PollEventsReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.PollEvents(ctx, req)
		return encodeResponse(resp, err)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.AckOutbox(ctx, &req)
		return encodeResponse(resp, err)
	default:
		return nil, fmt.Errorf("unexpected %s method %q", "EventJournalActor", method)
	}
}

func encodeResponse[T any](resp *T, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(resp)
}

func uniqueAppendedBatches(batches []catalogAppendedBatch) []catalogAppendedBatch {
	seen := make(map[string]struct{}, len(batches))
	out := make([]catalogAppendedBatch, 0, len(batches))
	for _, batch := range batches {
		if _, dup := seen[batch.MessageID]; dup {
			continue
		}
		seen[batch.MessageID] = struct{}{}
		out = append(out, batch)
	}
	return out
}

func (i *memInvoker) appendedSnapshot() []catalogAppendedBatch {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]catalogAppendedBatch, len(i.appended))
	for idx, batch := range i.appended {
		out[idx] = catalogAppendedBatch{
			MessageID: batch.MessageID,
			Events:    append([]domain.CognitiveEvent(nil), batch.Events...),
		}
	}
	return out
}

type passthroughReminderScheduler struct {
	inner actorrt.ReminderScheduler
}

func (s *passthroughReminderScheduler) RegisterReminder(
	ctx context.Context,
	actorType, actorID, name string,
	dueTime, period time.Duration,
) error {
	return s.inner.RegisterReminder(ctx, actorType, actorID, name, dueTime, period)
}

func (s *passthroughReminderScheduler) UnregisterReminder(
	ctx context.Context,
	actorType, actorID, name string,
) error {
	return s.inner.UnregisterReminder(ctx, actorType, actorID, name)
}

type catalogFixture struct {
	catalog   *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	journal   *actorrt.MemHarness[*journal.EventJournalActor]
	inv       *memInvoker
	bus       *relay.InMemoryBus
	reminders *passthroughReminderScheduler
	emptyAck  chan struct{}

	clockMu sync.Mutex
	nowTime time.Time
}

func (f *catalogFixture) clockNow() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.nowTime
}

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	fix := &catalogFixture{
		emptyAck: make(chan struct{}, 32),
		nowTime:  time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
	}
	fix.inv = &memInvoker{empty: fix.emptyAck, journalAttempts: make(chan struct{}, 128)}
	fix.reminders = &passthroughReminderScheduler{}
	fix.catalog = actorrt.NewMemHarness(func() *catalog.SpaceCatalogActor {
		return catalog.NewSpaceCatalogActor(
			actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
				ReminderScheduler: fix.reminders,
				RelayPublisher:    fix.bus,
				TransformOutgoing: catalogdomain.BuildCatalogOutboxTransformer(),
				Clock:             fix.clockNow,
			},
			&catalogdomain.Logic{},
		)
	})
	fix.reminders.inner = fix.catalog.Reminders()
	fix.journal = actorrt.NewMemHarness(func() *journal.EventJournalActor {
		return journal.NewEventJournalActor(
			actorrt.Config[journal.JournalCtrl, journal.JournalDomain]{},
			&journaldomain.Logic{MaxCapacity: 128},
		)
	})
	fix.inv.catalog = fix.catalog
	fix.inv.journal = fix.journal
	fix.bus = relay.NewInMemoryBus(fix.inv, relay.BusOptions{WakeDelay: relay.NoWakeDelay})
	t.Cleanup(func() { _ = fix.bus.Close() })
	return fix
}

func (f *catalogFixture) catalogActor() *catalog.SpaceCatalogActor {
	return f.catalog.GetOrActivate("global")
}

func (f *catalogFixture) waitOutboxDrain(t *testing.T) {
	t.Helper()
	select {
	case <-f.emptyAck:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for catalog outbox drain")
	}
}

func (f *catalogFixture) waitJournalAttempt(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-f.inv.journalAttempts:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for journal delivery attempt")
		}
	}
}

func (f *catalogFixture) persistedEnvelope(
	t *testing.T,
) actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain] {
	t.Helper()
	var env actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain]
	if err := f.catalog.StateManager("global").Get(
		context.Background(),
		actorrt.KeyActorEnvelope,
		&env,
	); err != nil {
		t.Fatalf("load persisted catalog envelope: %v", err)
	}
	return env
}

func (f *catalogFixture) journalEnvelope(
	t *testing.T,
) actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain] {
	t.Helper()
	var env actorrt.PersistedEnvelope[journal.JournalCtrl, journal.JournalDomain]
	if err := f.journal.StateManager("global").Get(
		context.Background(),
		actorrt.KeyActorEnvelope,
		&env,
	); err != nil {
		t.Fatalf("load persisted journal envelope: %v", err)
	}
	return env
}

func (f *catalogFixture) runCommand(
	t *testing.T,
	req catalog.CatalogCommandReq,
) *catalog.CatalogCommandResp {
	t.Helper()
	ctx := context.Background()
	resp, err := f.catalogActor().ApplyCatalogCommand(ctx, req)
	if err != nil {
		t.Fatalf("ApplyCatalogCommand(%s): %v", req.Kind, err)
	}
	return resp
}

func (f *catalogFixture) commitCommand(t *testing.T, req catalog.CatalogCommandReq) {
	t.Helper()
	resp := f.runCommand(t, req)
	if !resp.Accepted {
		t.Fatalf("ApplyCatalogCommand(%s) rejected: code=%q", req.Kind, resp.ErrorCode)
	}
	f.waitOutboxDrain(t)
}

func TestSpaceCatalogActor_GovernanceOutboxToJournal(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()

	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/sales",
	})
	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:         catalog.CmdSetAgentMode,
		Actor:        admin,
		SpacePath:    "/sales",
		ExplicitMode: ptrAgentMode(domain.AgentModeAutopilot),
	})
	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:       catalog.CmdSetVaultFence,
		Actor:      admin,
		SpacePath:  "/sales",
		VaultFence: true,
	})

	batches := fix.inv.appendedSnapshot()
	if len(batches) != 3 {
		t.Fatalf("journal AppendBatch calls = %d, want 3", len(batches))
	}
	for idx, batch := range batches {
		if batch.MessageID == "" || len(batch.Events) != 1 {
			t.Fatalf("batch %d malformed: message_id=%q events=%d", idx, batch.MessageID, len(batch.Events))
		}
		if batch.Events[0].Type != domain.EventSpaceConfigChanged {
			t.Fatalf("batch %d event type = %q, want %q",
				idx, batch.Events[0].Type, domain.EventSpaceConfigChanged)
		}
	}
	env := fix.persistedEnvelope(t)
	if len(env.Outbox) != 0 {
		t.Fatalf("catalog persisted outbox not drained: %d", len(env.Outbox))
	}
	if env.Control.Epoch != 4 {
		t.Fatalf("catalog epoch = %d, want 4", env.Control.Epoch)
	}
	if !env.Domain.State.Spaces["/sales"].VaultFence {
		t.Fatal("vault fence not persisted on /sales")
	}

	jenv := fix.journalEnvelope(t)
	if len(jenv.Domain.Records) != 3 {
		t.Fatalf("journal records = %d, want 3", len(jenv.Domain.Records))
	}
	if jenv.Domain.Records[2].Event.Type != domain.EventSpaceConfigChanged {
		t.Fatalf("last journal event = %q", jenv.Domain.Records[2].Event.Type)
	}

	snapshot, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	if err != nil {
		t.Fatalf("GetCatalogSnapshot: %v", err)
	}
	if snapshot.Catalog.Spaces["/sales"].ExplicitAgentMode == nil ||
		*snapshot.Catalog.Spaces["/sales"].ExplicitAgentMode != domain.AgentModeAutopilot {
		t.Fatalf("agent mode not persisted on /sales")
	}
}

func TestSpaceCatalogActor_Adversarial(t *testing.T) {
	t.Run("agent_create_space_denied_zero_pollution", func(t *testing.T) {
		fix := newCatalogFixture(t)
		resp := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     catalogAgent("agent:evil"),
			SpacePath: "/evil",
		})
		if resp.Accepted || resp.ErrorCode != "PERMISSION_DENIED" || resp.Event != nil {
			t.Fatalf("agent CreateSpace = %+v, want rejected PERMISSION_DENIED without event", resp)
		}
		if resp.Epoch != 1 {
			t.Fatalf("rejected epoch = %d, want 1", resp.Epoch)
		}
		env := fix.persistedEnvelope(t)
		if env.Control.Epoch != 1 {
			t.Fatalf("persisted epoch after rejection = %d, want 1", env.Control.Epoch)
		}
		if len(env.Outbox) != 0 {
			t.Fatalf("rejected command staged outbox: %d", len(env.Outbox))
		}
		if _, ok := env.Domain.State.Spaces["/evil"]; ok {
			t.Fatal("rejected agent CreateSpace polluted catalog state")
		}
		if len(env.Domain.State.Spaces) != 2 {
			t.Fatalf("bootstrap spaces = %d, want 2", len(env.Domain.State.Spaces))
		}
		if env.Domain.LastEvent != nil {
			t.Fatalf("rejected command polluted LastEvent: %+v", env.Domain.LastEvent)
		}
	})

	t.Run("bootstrap_snapshot_seeds_root_and_general", func(t *testing.T) {
		fix := newCatalogFixture(t)
		snapshot, err := fix.catalogActor().GetCatalogSnapshot(context.Background(), catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("GetCatalogSnapshot: %v", err)
		}
		root, ok := snapshot.Catalog.Spaces["/"]
		if !ok {
			t.Fatal("bootstrap catalog missing root space")
		}
		if root.UserGrants["user:admin"] != domain.PermAll {
			t.Fatalf("bootstrap root admin grant = %v, want PermAll", root.UserGrants["user:admin"])
		}
		if _, ok := snapshot.Catalog.Spaces["/general"]; !ok {
			t.Fatal("bootstrap catalog missing /general")
		}
	})

	t.Run("sync_footprint_reflected_and_replaced", func(t *testing.T) {
		fix := newCatalogFixture(t)
		ctx := context.Background()
		state, err := domain.NewSpaceState("/general")
		if err != nil {
			t.Fatalf("NewSpaceState: %v", err)
		}
		state.Ledger.Observations["obs:general:1"] = domain.Observation{
			ID:         "obs:general:1",
			SpacePath:  "/general",
			SourceID:   "src:general:1",
			SourceKind: domain.SourceDirectRecord,
			Excerpt:    "Acme Corp opened an office",
			Seq:        1,
			Author:     catalogAdmin(),
		}
		state.Ledger.Mentions["mention:general:acme"] = domain.ScopedMention{
			ID:          "mention:general:acme",
			ObsID:       "obs:general:1",
			EntityKind:  "ORG",
			SurfaceText: "Acme Corp",
			Seq:         1,
		}
		syncResp, err := fix.catalogActor().SyncFootprint(ctx, catalog.SyncFootprintReq{
			SpacePath:  "/general",
			SpaceState: state,
		})
		if err != nil {
			t.Fatalf("SyncFootprint: %v", err)
		}
		if !syncResp.Accepted {
			t.Fatalf("SyncFootprint rejected: %+v", syncResp)
		}
		snapshot, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("GetCatalogSnapshot: %v", err)
		}
		entries := snapshot.Catalog.EntityFootprints["mention:general:acme"]
		if len(entries) != 1 || entries[0].SpacePath != "/general" ||
			entries[0].LinkKind != domain.FootprintNative {
			t.Fatalf("footprint entries = %+v, want one native /general entry", entries)
		}

		emptyState, err := domain.NewSpaceState("/general")
		if err != nil {
			t.Fatalf("NewSpaceState(empty): %v", err)
		}
		if _, err := fix.catalogActor().SyncFootprint(ctx, catalog.SyncFootprintReq{
			SpacePath:  "/general",
			SpaceState: emptyState,
		}); err != nil {
			t.Fatalf("SyncFootprint(empty): %v", err)
		}
		snapshot, err = fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("GetCatalogSnapshot after empty sync: %v", err)
		}
		if len(snapshot.Catalog.EntityFootprints["mention:general:acme"]) != 0 {
			t.Fatalf("stale footprint not removed: %+v", snapshot.Catalog.EntityFootprints)
		}
	})

	t.Run("cold_recovery_lossless_after_deactivate", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdSetAgentMode,
			Actor:        admin,
			SpacePath:    "/sales",
			ExplicitMode: ptrAgentMode(domain.AgentModeAutopilot),
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:       catalog.CmdCreateSpace,
			Actor:      admin,
			SpacePath:  "/fenced",
			VaultFence: true,
		})
		before, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("snapshot before deactivate: %v", err)
		}
		beforeEnv := fix.persistedEnvelope(t)
		if beforeEnv.Control.Epoch == 0 {
			t.Fatal("persisted epoch not advanced before deactivate")
		}

		fix.catalog.SimulateDeactivate("global")

		after, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("snapshot after deactivate: %v", err)
		}
		if !reflect.DeepEqual(before.Catalog, after.Catalog) {
			t.Fatalf("catalog changed across deactivate:\nbefore=%+v\nafter=%+v", before.Catalog, after.Catalog)
		}
		if after.Catalog.Spaces["/sales"].ExplicitAgentMode == nil ||
			*after.Catalog.Spaces["/sales"].ExplicitAgentMode != domain.AgentModeAutopilot {
			t.Fatal("agent mode lost across deactivate")
		}
		if !after.Catalog.Spaces["/fenced"].VaultFence {
			t.Fatal("vault fence lost across deactivate")
		}
		afterEnv := fix.persistedEnvelope(t)
		if afterEnv.Control.Epoch != beforeEnv.Control.Epoch {
			t.Fatalf("epoch lost across deactivate: before=%d after=%d",
				beforeEnv.Control.Epoch, afterEnv.Control.Epoch)
		}
		if len(afterEnv.Outbox) != 0 {
			t.Fatalf("outbox not drained across deactivate: %d", len(afterEnv.Outbox))
		}
		if !reflect.DeepEqual(afterEnv.Domain.State, beforeEnv.Domain.State) {
			t.Fatal("persisted catalog state changed across deactivate")
		}

		recoveredResp := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdSetAgentMode,
			Actor:        admin,
			SpacePath:    "/sales",
			ExplicitMode: ptrAgentMode(domain.AgentModeReviewRequired),
		})
		if !recoveredResp.Accepted || recoveredResp.Epoch != beforeEnv.Control.Epoch+1 {
			t.Fatalf("post-recovery command = %+v, want accepted epoch %d",
				recoveredResp, beforeEnv.Control.Epoch+1)
		}
		fix.waitOutboxDrain(t)
		finalEnv := fix.persistedEnvelope(t)
		if finalEnv.Control.Epoch != beforeEnv.Control.Epoch+1 {
			t.Fatalf("post-recovery persisted epoch = %d, want %d",
				finalEnv.Control.Epoch, beforeEnv.Control.Epoch+1)
		}
	})

	t.Run("governance_denials_and_invalid_mode", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		beforeReject := fix.persistedEnvelope(t)

		agentMode := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdSetAgentMode,
			Actor:        catalogAgent("agent:evil"),
			SpacePath:    "/sales",
			ExplicitMode: ptrAgentMode(domain.AgentModeAutopilot),
		})
		if agentMode.Accepted || agentMode.ErrorCode != "PERMISSION_DENIED" {
			t.Fatalf("agent SetAgentMode = %+v, want PERMISSION_DENIED", agentMode)
		}
		afterReject := fix.persistedEnvelope(t)
		if afterReject.Control.Epoch != beforeReject.Control.Epoch ||
			len(afterReject.Outbox) != 0 {
			t.Fatalf("rejected governance command mutated control/outbox: %+v", afterReject.Control)
		}
		if node := afterReject.Domain.State.Spaces["/sales"]; node.ExplicitAgentMode != nil {
			t.Fatalf("rejected SetAgentMode mutated /sales: %+v", node)
		}
		if !reflect.DeepEqual(afterReject.Domain.LastEvent, beforeReject.Domain.LastEvent) {
			t.Fatalf("rejected governance command replaced LastEvent: %+v", afterReject.Domain.LastEvent)
		}

		badModeResp := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdSetAgentMode,
			Actor:        admin,
			SpacePath:    "/sales",
			ExplicitMode: ptrAgentMode(domain.AgentMode("BOGUS")),
		})
		if badModeResp.Accepted || badModeResp.ErrorCode != "INVALID_INPUT" {
			t.Fatalf("invalid agent mode = %+v, want INVALID_INPUT", badModeResp)
		}
		afterBad := fix.persistedEnvelope(t)
		if afterBad.Control.Epoch != beforeReject.Control.Epoch ||
			len(afterBad.Outbox) != 0 {
			t.Fatalf("invalid mode mutated control/outbox: %+v", afterBad.Control)
		}
	})

	t.Run("vault_fence_scope_and_invalid_caller", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:       catalog.CmdCreateSpace,
			Actor:      admin,
			SpacePath:  "/fenced",
			VaultFence: true,
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdGrantPermission,
			Actor:     admin,
			SpacePath: "/",
			SubjectID: "user:analyst",
			PermMask:  domain.PermRead,
		})
		analyst := catalogUser("user:analyst")
		snap, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
			Caller: &analyst,
		})
		if err != nil {
			t.Fatalf("GetCatalogSnapshot(analyst): %v", err)
		}
		if !containsString(snap.AllowedPrefixes, "/") {
			t.Fatalf("allowed prefixes = %v, want /", snap.AllowedPrefixes)
		}
		if !containsString(snap.DeniedVaultFences, "/fenced") {
			t.Fatalf("denied vault fences = %v, want /fenced", snap.DeniedVaultFences)
		}
		if domain.MatchSearchScope("/fenced", snap.AllowedPrefixes, snap.DeniedVaultFences) {
			t.Fatal("vault-fenced space matched analyst search scope")
		}
		if !domain.MatchSearchScope("/sales", snap.AllowedPrefixes, snap.DeniedVaultFences) {
			t.Fatal("unfenced space did not match analyst search scope")
		}
		invalid := protocol.CallerPrincipal{}
		if _, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
			Caller: &invalid,
		}); err == nil {
			t.Fatal("GetCatalogSnapshot with invalid caller succeeded")
		}
	})

}

func TestSpaceCatalogActor_OutboxRetryPreservesOperationPayloads(t *testing.T) {
	t.Run("queued_creates_survive_journal_outage_and_cold_activation", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		fix.inv.setFailJournal(true)

		for _, path := range []string{"/sales", "/support"} {
			resp := fix.runCommand(t, catalog.CatalogCommandReq{
				Kind:      catalog.CmdCreateSpace,
				Actor:     admin,
				SpacePath: path,
			})
			if !resp.Accepted {
				t.Fatalf("create %s rejected: code=%q", path, resp.ErrorCode)
			}
			fix.waitJournalAttempt(t, 1)
		}
		if got := fix.inv.appendedSnapshot(); len(got) != 0 {
			t.Fatalf("journal accepted %d batches during outage", len(got))
		}

		fix.catalog.SimulateDeactivate("global")
		fix.inv.setFailJournal(false)
		if err := fix.catalog.FireReminder("global", "catalog-outbox-ack"); err != nil {
			t.Fatalf("FireReminder(catalog-outbox-ack): %v", err)
		}
		fix.waitOutboxDrain(t)

		batches := uniqueAppendedBatches(fix.inv.appendedSnapshot())
		if len(batches) != 2 {
			t.Fatalf("unique journal batches after recovery = %d, want 2", len(batches))
		}
		if batches[0].MessageID == batches[1].MessageID {
			t.Fatalf("queued messages share idempotency key %q", batches[0].MessageID)
		}
		if !strings.Contains(batches[0].Events[0].Summary, "/sales") {
			t.Fatalf("first recovered batch event = %q, want /sales", batches[0].Events[0].Summary)
		}
		if !strings.Contains(batches[1].Events[0].Summary, "/support") {
			t.Fatalf("second recovered batch event = %q, want /support", batches[1].Events[0].Summary)
		}
		if env := fix.persistedEnvelope(t); len(env.Outbox) != 0 {
			t.Fatalf("catalog outbox not drained after recovery: %d", len(env.Outbox))
		}
	})

}

func TestSpaceCatalogActor_AcknowledgedOutboxHistoryReclaimed(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()

	encodeEnvelope := func() (actorrt.PersistedEnvelope[catalog.CatalogCtrl, catalog.CatalogDomain], []byte) {
		t.Helper()
		env := fix.persistedEnvelope(t)
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal persisted envelope: %v", err)
		}
		return env, raw
	}

	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:         catalog.CmdSetAgentMode,
		Actor:        admin,
		SpacePath:    "/general",
		ExplicitMode: ptrAgentMode(domain.AgentModeAutopilot),
	})
	env, raw := encodeEnvelope()
	if len(env.Outbox) != 0 || len(env.Domain.OutboxHistory) != 0 {
		t.Fatalf("acknowledged update retained pending payloads: outbox=%d history=%d",
			len(env.Outbox), len(env.Domain.OutboxHistory))
	}
	firstSize := len(raw)

	for i := 0; i < 50; i++ {
		mode := domain.AgentModeAutopilot
		if i%2 == 0 {
			mode = domain.AgentModeReviewRequired
		}
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdSetAgentMode,
			Actor:        admin,
			SpacePath:    "/general",
			ExplicitMode: ptrAgentMode(mode),
		})
	}
	env, raw = encodeEnvelope()
	if len(env.Outbox) != 0 || len(env.Domain.OutboxHistory) != 0 {
		t.Fatalf("acknowledged history not reclaimed after updates: outbox=%d history=%d",
			len(env.Outbox), len(env.Domain.OutboxHistory))
	}
	if len(raw) > firstSize+64 {
		t.Fatalf("persisted envelope grew with acknowledged history: first=%d final=%d", firstSize, len(raw))
	}

	baselineBatches := len(fix.inv.appendedSnapshot())
	fix.inv.setFailJournal(true)
	for _, path := range []string{"/sales", "/support"} {
		resp := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: path,
		})
		if !resp.Accepted {
			t.Fatalf("pending create %s rejected: code=%q", path, resp.ErrorCode)
		}
		fix.waitJournalAttempt(t, 1)
	}
	env, _ = encodeEnvelope()
	if len(env.Outbox) != 2 || len(env.Domain.OutboxHistory) != 2 {
		t.Fatalf("pending outage retained wrong counts: outbox=%d history=%d",
			len(env.Outbox), len(env.Domain.OutboxHistory))
	}

	fix.catalog.SimulateDeactivate("global")
	fix.inv.setFailJournal(false)
	if err := fix.catalog.FireReminder("global", "catalog-outbox-ack"); err != nil {
		t.Fatalf("FireReminder(catalog-outbox-ack): %v", err)
	}
	fix.waitOutboxDrain(t)
	batches := uniqueAppendedBatches(fix.inv.appendedSnapshot()[baselineBatches:])
	if len(batches) != 2 {
		t.Fatalf("replayed unique pending batches = %d, want 2", len(batches))
	}
	if !strings.Contains(batches[0].Events[0].Summary, "/sales") ||
		!strings.Contains(batches[1].Events[0].Summary, "/support") {
		t.Fatalf("replayed payloads drifted: %q, %q",
			batches[0].Events[0].Summary, batches[1].Events[0].Summary)
	}
	env, _ = encodeEnvelope()
	if len(env.Outbox) != 0 || len(env.Domain.OutboxHistory) != 0 {
		t.Fatalf("replayed outbox history not reclaimed: outbox=%d history=%d",
			len(env.Outbox), len(env.Domain.OutboxHistory))
	}
}

func ptrAgentMode(mode domain.AgentMode) *domain.AgentMode {
	return &mode
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
