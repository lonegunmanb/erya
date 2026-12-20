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

func TestGeneratedSpaceCatalogTLATimeoutNeverCommits(t *testing.T) {
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/catalog/space_catalog_spec.go")
	if err != nil {
		t.Fatalf("LoadAndValidate: %v", err)
	}
	tlaBytes, _, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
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
	wakeDrain := block("FinishCoordination_WakeDrain ==")
	if strings.Contains(wakeDrain, "Append(outbox") {
		t.Fatalf("timeout wake-drain must never append a journal commit:\n%s", wakeDrain)
	}
	if strings.Contains(wakeDrain, "Len(outbox)") {
		t.Fatalf("timeout wake-drain must not reserve outbox capacity:\n%s", wakeDrain)
	}
	if !strings.Contains(wakeDrain, "(UNCHANGED outbox)") {
		t.Fatalf("timeout wake-drain must leave outbox unchanged:\n%s", wakeDrain)
	}
	rpc := block("FinishCoordination_RPC ==")
	if !strings.Contains(rpc, "Append(outbox") {
		t.Fatalf("explicit RPC finish must still model commit append:\n%s", rpc)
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

type catalogProjectionCall struct {
	ActorID string
	Method  string
	Payload []byte
}

type memInvoker struct {
	catalog *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	journal *actorrt.MemHarness[*journal.EventJournalActor]
	empty   chan<- struct{}

	mu              sync.Mutex
	appended        []catalogAppendedBatch
	projections     [][]byte
	projectionCalls []catalogProjectionCall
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
	case "SpaceActor":
		i.mu.Lock()
		if method == "ReceiveProjection" {
			i.projections = append(i.projections, bytes.Clone(jsonPayload))
		}
		i.projectionCalls = append(i.projectionCalls, catalogProjectionCall{
			ActorID: actorID,
			Method:  method,
			Payload: bytes.Clone(jsonPayload),
		})
		i.mu.Unlock()
		return []byte(`{"accepted":true}`), nil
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
	case "BeginCoordination":
		var req catalog.BeginCoordReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.BeginCoordination(ctx, req)
		return encodeResponse(resp, err)
	case "FinishCoordination":
		var req catalog.FinishCoordReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		resp, err := actor.FinishCoordination(ctx, req)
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

func (i *memInvoker) projectionSnapshot() [][]byte {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([][]byte, len(i.projections))
	for idx := range i.projections {
		out[idx] = bytes.Clone(i.projections[idx])
	}
	return out
}

func (i *memInvoker) projectionCallSnapshot() []catalogProjectionCall {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]catalogProjectionCall, 0, len(i.projectionCalls))
	for _, call := range i.projectionCalls {
		if call.Method != "ReceiveProjection" {
			continue
		}
		out = append(out, catalogProjectionCall{
			ActorID: call.ActorID,
			Method:  call.Method,
			Payload: bytes.Clone(call.Payload),
		})
	}
	return out
}

type reminderRegistration struct {
	name   string
	due    time.Duration
	period time.Duration
	at     time.Time
}

type registerGate struct {
	entered  chan struct{}
	release  chan struct{}
	honorCtx bool
}

type faultyReminderScheduler struct {
	inner actorrt.ReminderScheduler
	clock func() time.Time

	mu            sync.Mutex
	failRegister  map[string]bool
	registrations []reminderRegistration
	gates         map[string]*registerGate
	attempts      map[string]int
}

func (s *faultyReminderScheduler) setFailRegister(name string, fail bool) {
	s.mu.Lock()
	if s.failRegister == nil {
		s.failRegister = map[string]bool{}
	}
	s.failRegister[name] = fail
	s.mu.Unlock()
}

func (s *faultyReminderScheduler) blockNextRegister(name string) *registerGate {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gates == nil {
		s.gates = map[string]*registerGate{}
	}
	gate := &registerGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	s.gates[name] = gate
	return gate
}

func (s *faultyReminderScheduler) attemptsFor(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts[name]
}

func (s *faultyReminderScheduler) RegisterReminder(
	ctx context.Context,
	actorType, actorID, name string,
	dueTime, period time.Duration,
) error {
	s.mu.Lock()
	if s.attempts == nil {
		s.attempts = map[string]int{}
	}
	s.attempts[name]++
	gate := s.gates[name]
	if gate != nil {
		delete(s.gates, name)
	}
	fail := s.failRegister[name]
	if !fail && gate == nil {
		at := time.Time{}
		if s.clock != nil {
			at = s.clock()
		}
		s.registrations = append(s.registrations, reminderRegistration{
			name: name, due: dueTime, period: period, at: at,
		})
	}
	s.mu.Unlock()
	if gate != nil {
		close(gate.entered)
		if gate.honorCtx {
			<-ctx.Done()
			return ctx.Err()
		}
		<-gate.release
		return errors.New("scheduler temporarily unavailable")
	}
	if fail {
		return errors.New("scheduler temporarily unavailable")
	}
	return s.inner.RegisterReminder(ctx, actorType, actorID, name, dueTime, period)
}

func (s *faultyReminderScheduler) registrationsFor(name string) []reminderRegistration {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []reminderRegistration
	for _, reg := range s.registrations {
		if reg.name == name {
			out = append(out, reg)
		}
	}
	return out
}

func (s *faultyReminderScheduler) UnregisterReminder(
	ctx context.Context,
	actorType, actorID, name string,
) error {
	return s.inner.UnregisterReminder(ctx, actorType, actorID, name)
}

type cancelHonoringStateManager struct {
	*actorrt.MemStateManager
}

func (m *cancelHonoringStateManager) Add(ctx context.Context, stateName string, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.MemStateManager.Add(ctx, stateName, value)
}

func (m *cancelHonoringStateManager) Get(ctx context.Context, stateName string, reply any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.MemStateManager.Get(ctx, stateName, reply)
}

func (m *cancelHonoringStateManager) Set(ctx context.Context, stateName string, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.MemStateManager.Set(ctx, stateName, value)
}

func (m *cancelHonoringStateManager) Save(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.MemStateManager.Save(ctx)
}

type catalogFixture struct {
	catalog   *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	journal   *actorrt.MemHarness[*journal.EventJournalActor]
	inv       *memInvoker
	bus       *relay.InMemoryBus
	reminders *faultyReminderScheduler
	emptyAck  chan struct{}

	clockMu sync.Mutex
	nowTime time.Time
}

func (f *catalogFixture) clockNow() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.nowTime
}

func (f *catalogFixture) advance(d time.Duration) {
	f.clockMu.Lock()
	f.nowTime = f.nowTime.Add(d)
	f.clockMu.Unlock()
}

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	fix := &catalogFixture{
		emptyAck: make(chan struct{}, 32),
		nowTime:  time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
	}
	fix.inv = &memInvoker{empty: fix.emptyAck, journalAttempts: make(chan struct{}, 128)}
	fix.reminders = &faultyReminderScheduler{clock: fix.clockNow}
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

func TestSpaceCatalogActor_GovernanceAndSymlinkOutboxToJournal(t *testing.T) {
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
		Kind:  catalog.CmdRegisterSymlink,
		Actor: admin,
		Symlink: &domain.SymlinkDef{
			LinkID:            "link:sales",
			ViaSpacePath:      "/general",
			HostSpacePath:     "/sales",
			EntityID:          "entity:sales",
			Mode:              domain.SymlinkRW,
			AllowedPredicates: []string{"works_at"},
		},
	})
	unlinkResp := fix.runCommand(t, catalog.CatalogCommandReq{
		Kind:         catalog.CmdUnlinkSymlink,
		Actor:        admin,
		SpacePath:    "/sales",
		ViaSpacePath: "/general",
		LinkID:       "link:sales",
	})
	if !unlinkResp.Accepted || unlinkResp.Event == nil {
		t.Fatalf("unlink rejected or missing event: %+v", unlinkResp)
	}
	if unlinkResp.Event.Type != domain.EventSymlinkChanged {
		t.Fatalf("unlink event type = %q, want %q", unlinkResp.Event.Type, domain.EventSymlinkChanged)
	}
	fix.waitOutboxDrain(t)

	batches := fix.inv.appendedSnapshot()
	if len(batches) != 4 {
		t.Fatalf("journal AppendBatch calls = %d, want 4", len(batches))
	}
	for idx, batch := range batches {
		if batch.MessageID == "" || len(batch.Events) != 1 {
			t.Fatalf("batch %d malformed: message_id=%q events=%d", idx, batch.MessageID, len(batch.Events))
		}
	}
	env := fix.persistedEnvelope(t)
	if len(env.Outbox) != 0 {
		t.Fatalf("catalog persisted outbox not drained: %d", len(env.Outbox))
	}
	if env.Control.Epoch != 5 {
		t.Fatalf("catalog epoch = %d, want 5", env.Control.Epoch)
	}
	if len(env.Domain.State.Symlinks) != 1 {
		t.Fatalf("symlinks = %d, want 1", len(env.Domain.State.Symlinks))
	}
	link := env.Domain.State.Symlinks["link:sales"]
	if link.Active || link.Epoch != 2 {
		t.Fatalf("unlinked symlink state = active:%v epoch:%d, want inactive epoch 2", link.Active, link.Epoch)
	}
	if env.Domain.LastUnlinked == nil || env.Domain.LastUnlinked.LinkID != "link:sales" {
		t.Fatalf("LastUnlinked = %+v, want link:sales", env.Domain.LastUnlinked)
	}

	jenv := fix.journalEnvelope(t)
	if len(jenv.Domain.Records) != 4 {
		t.Fatalf("journal records = %d, want 4", len(jenv.Domain.Records))
	}
	if jenv.Domain.Records[3].Event.Type != domain.EventSymlinkChanged {
		t.Fatalf("last journal event = %q", jenv.Domain.Records[3].Event.Type)
	}

	projections := fix.inv.projectionSnapshot()
	if len(projections) != 1 {
		t.Fatalf("space projections = %d, want 1", len(projections))
	}
	var payload struct {
		SpacePath string `json:"space_path"`
		LinkID    string `json:"link_id"`
		Epoch     uint64 `json:"epoch"`
		Unlinked  bool   `json:"unlinked"`
	}
	if err := json.Unmarshal(projections[0], &payload); err != nil {
		t.Fatalf("decode projection payload: %v", err)
	}
	if payload.SpacePath != "/general" || payload.LinkID != "link:sales" ||
		payload.Epoch != 2 || !payload.Unlinked {
		t.Fatalf("projection payload = %+v", payload)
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

func TestSpaceCatalogActor_CoordinationMutexAndTimeoutReminder(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	actor := fix.catalogActor()

	started, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op1",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("BeginCoordination(op1): %v", err)
	}
	if !started.Started || started.OpID != "op1" {
		t.Fatalf("BeginCoordination(op1) = %+v, want started op1", started)
	}
	if !fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("catalog-op-timeout reminder not registered after BeginCoordination")
	}

	busy, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op2",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("BeginCoordination(op2): %v", err)
	}
	if busy.Started || busy.OpID != "op1" {
		t.Fatalf("BeginCoordination(op2) = %+v, want busy with op1", busy)
	}
	if busy.Epoch != started.Epoch {
		t.Fatalf("busy epoch = %d, want %d", busy.Epoch, started.Epoch)
	}

	fix.advance(30 * time.Second)
	if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
		t.Fatalf("FireReminder(catalog-op-timeout): %v", err)
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordIdle || env.Control.InFlightOp != "none" {
		t.Fatalf("control after timeout = %+v, want idle/none", env.Control)
	}
	if fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("catalog-op-timeout reminder still registered after timeout")
	}

	restarted, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op1",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("BeginCoordination after timeout: %v", err)
	}
	if !restarted.Started || restarted.OpID != "op1" {
		t.Fatalf("BeginCoordination after timeout = %+v, want started op1", restarted)
	}
	aborted, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{OpID: "op1", Abort: true})
	if err != nil {
		t.Fatalf("FinishCoordination(abort): %v", err)
	}
	if !aborted.Finished || !aborted.Aborted {
		t.Fatalf("FinishCoordination(abort) = %+v, want finished/aborted", aborted)
	}
	if fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("catalog-op-timeout reminder still registered after abort")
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
			Kind:  catalog.CmdRegisterSymlink,
			Actor: admin,
			Symlink: &domain.SymlinkDef{
				LinkID:            "link:sales",
				ViaSpacePath:      "/general",
				HostSpacePath:     "/sales",
				EntityID:          "entity:sales",
				Mode:              domain.SymlinkRW,
				AllowedPredicates: []string{"works_at"},
			},
		})
		if _, err := fix.catalogActor().BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/sales",
		}); err != nil {
			t.Fatalf("BeginCoordination: %v", err)
		}
		before, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("snapshot before deactivate: %v", err)
		}
		beforeEnv := fix.persistedEnvelope(t)

		fix.catalog.SimulateDeactivate("global")

		after, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("snapshot after deactivate: %v", err)
		}
		if !reflect.DeepEqual(before.Catalog, after.Catalog) {
			t.Fatalf("catalog changed across deactivate:\nbefore=%+v\nafter=%+v", before.Catalog, after.Catalog)
		}
		afterEnv := fix.persistedEnvelope(t)
		if afterEnv.Control != beforeEnv.Control || afterEnv.Control.Phase != catalog.CoordCoordinating ||
			afterEnv.Control.InFlightOp != "op1" {
			t.Fatalf("control lost across deactivate: before=%+v after=%+v", beforeEnv.Control, afterEnv.Control)
		}
		fix.advance(30 * time.Second)
		if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
			t.Fatalf("FireReminder after recovery: %v", err)
		}
		recovered := fix.persistedEnvelope(t)
		if recovered.Control.Phase != catalog.CoordIdle || recovered.Control.InFlightOp != "none" {
			t.Fatalf("control after timeout post-recovery = %+v", recovered.Control)
		}
	})

	t.Run("symlink_governance_stale_epoch_and_coordination_errors", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:  catalog.CmdRegisterSymlink,
			Actor: admin,
			Symlink: &domain.SymlinkDef{
				LinkID:            "link:sales",
				ViaSpacePath:      "/general",
				HostSpacePath:     "/sales",
				EntityID:          "entity:sales",
				Mode:              domain.SymlinkRW,
				AllowedPredicates: []string{"works_at"},
			},
		})
		beforeReject := fix.persistedEnvelope(t)

		agentUnlink := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdUnlinkSymlink,
			Actor:        catalogAgent("agent:evil"),
			SpacePath:    "/sales",
			ViaSpacePath: "/general",
			LinkID:       "link:sales",
		})
		if agentUnlink.Accepted || agentUnlink.ErrorCode != "PERMISSION_DENIED" {
			t.Fatalf("agent unlink = %+v, want PERMISSION_DENIED", agentUnlink)
		}
		afterReject := fix.persistedEnvelope(t)
		if afterReject.Control.Epoch != beforeReject.Control.Epoch ||
			len(afterReject.Outbox) != 0 {
			t.Fatalf("rejected unlink mutated control/outbox: %+v", afterReject.Control)
		}
		if link := afterReject.Domain.State.Symlinks["link:sales"]; !link.Active || link.Epoch != 1 {
			t.Fatalf("rejected unlink mutated symlink: %+v", link)
		}

		missingUnlink := fix.runCommand(t, catalog.CatalogCommandReq{
			Kind:         catalog.CmdUnlinkSymlink,
			Actor:        admin,
			SpacePath:    "/sales",
			ViaSpacePath: "/general",
			LinkID:       "link:missing",
		})
		if missingUnlink.Accepted || missingUnlink.ErrorCode != "INVALID_INPUT" {
			t.Fatalf("missing symlink unlink = %+v, want INVALID_INPUT", missingUnlink)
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

		if _, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
			Caller:         ptrCaller(admin),
			CheckViaSpace:  "/general",
			CheckLinkID:    "link:sales",
			CheckLinkEpoch: 99,
		}); !errors.Is(err, domain.ErrStaleSymlinkEpoch) {
			t.Fatalf("stale epoch precheck err = %v, want ErrStaleSymlinkEpoch", err)
		}
		okSnap, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{
			Caller:         ptrCaller(admin),
			CheckViaSpace:  "/general",
			CheckLinkID:    "link:sales",
			CheckLinkEpoch: 1,
		})
		if err != nil {
			t.Fatalf("valid write-through precheck: %v", err)
		}
		if okSnap.WriteThroughTarget == nil || okSnap.WriteThroughTarget.LinkID != "link:sales" {
			t.Fatalf("WriteThroughTarget = %+v", okSnap.WriteThroughTarget)
		}

		started, err := fix.catalogActor().BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/sales",
		})
		if err != nil || !started.Started {
			t.Fatalf("BeginCoordination(op1) = %+v, %v", started, err)
		}
		if _, err := fix.catalogActor().FinishCoordination(ctx, catalog.FinishCoordReq{
			OpID: "op2",
		}); err == nil {
			t.Fatal("FinishCoordination with mismatched op id succeeded")
		}
		stillCoord := fix.persistedEnvelope(t)
		if stillCoord.Control.Phase != catalog.CoordCoordinating || stillCoord.Control.InFlightOp != "op1" {
			t.Fatalf("mismatched finish mutated control: %+v", stillCoord.Control)
		}
		if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
			t.Fatalf("FireReminder: %v", err)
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

	t.Run("hoist_redirects_symlink_and_emits_journal_event", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:  catalog.CmdRegisterSymlink,
			Actor: admin,
			Symlink: &domain.SymlinkDef{
				LinkID:            "link:sales",
				ViaSpacePath:      "/general",
				HostSpacePath:     "/sales",
				EntityID:          "entity:sales",
				Mode:              domain.SymlinkRW,
				AllowedPredicates: []string{"works_at"},
			},
		})
		if _, err := fix.catalogActor().BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/sales",
		}); err != nil {
			t.Fatalf("BeginCoordination: %v", err)
		}
		finish, err := fix.catalogActor().FinishCoordination(ctx, catalog.FinishCoordReq{
			OpID:        "op1",
			OldHostPath: "/sales",
			NewHostPath: "/archive",
			OldEntityID: "entity:sales",
			NewAnchorID: "anchor:archive",
		})
		if err != nil {
			t.Fatalf("FinishCoordination: %v", err)
		}
		if !finish.Finished || finish.Aborted {
			t.Fatalf("FinishCoordination = %+v, want committed", finish)
		}
		fix.waitOutboxDrain(t)

		snap, err := fix.catalogActor().GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		if err != nil {
			t.Fatalf("GetCatalogSnapshot: %v", err)
		}
		link := snap.Catalog.Symlinks["link:sales"]
		if !link.Active || link.HostSpacePath != "/archive" ||
			link.EntityID != "anchor:archive" || link.Epoch != 2 {
			t.Fatalf("hoisted symlink = %+v", link)
		}
		batches := fix.inv.appendedSnapshot()
		if len(batches) != 3 {
			t.Fatalf("journal batches = %d, want 3", len(batches))
		}
		if batches[2].Events[0].Type != domain.EventEntityHoisted {
			t.Fatalf("hoist event type = %q", batches[2].Events[0].Type)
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

		batches := fix.inv.appendedSnapshot()
		if len(batches) != 2 {
			t.Fatalf("journal batches after recovery = %d, want 2", len(batches))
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

	t.Run("queued_unlinks_preserve_per_message_events_and_subscribers", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		for _, path := range []string{"/sales", "/support", "/other"} {
			fix.commitCommand(t, catalog.CatalogCommandReq{
				Kind:      catalog.CmdCreateSpace,
				Actor:     admin,
				SpacePath: path,
			})
		}
		for _, link := range []struct {
			id, via, host string
		}{
			{id: "link:a", via: "/general", host: "/sales"},
			{id: "link:b", via: "/other", host: "/support"},
		} {
			fix.commitCommand(t, catalog.CatalogCommandReq{
				Kind:  catalog.CmdRegisterSymlink,
				Actor: admin,
				Symlink: &domain.SymlinkDef{
					LinkID:            link.id,
					ViaSpacePath:      link.via,
					HostSpacePath:     link.host,
					EntityID:          "entity:" + link.id,
					Mode:              domain.SymlinkRW,
					AllowedPredicates: []string{"works_at"},
				},
			})
		}

		baselineBatches := len(fix.inv.appendedSnapshot())
		fix.inv.setFailJournal(true)
		for _, unlink := range []struct {
			linkID, host, via string
		}{
			{linkID: "link:a", host: "/sales", via: "/general"},
			{linkID: "link:b", host: "/support", via: "/other"},
		} {
			resp := fix.runCommand(t, catalog.CatalogCommandReq{
				Kind:         catalog.CmdUnlinkSymlink,
				Actor:        admin,
				SpacePath:    unlink.host,
				ViaSpacePath: unlink.via,
				LinkID:       unlink.linkID,
			})
			if !resp.Accepted {
				t.Fatalf("unlink %s rejected: code=%q", unlink.linkID, resp.ErrorCode)
			}
			fix.waitJournalAttempt(t, 1)
		}

		fix.catalog.SimulateDeactivate("global")
		fix.inv.setFailJournal(false)
		if err := fix.catalog.FireReminder("global", "catalog-outbox-ack"); err != nil {
			t.Fatalf("FireReminder(catalog-outbox-ack): %v", err)
		}
		fix.waitOutboxDrain(t)

		batches := fix.inv.appendedSnapshot()[baselineBatches:]
		if len(batches) != 2 {
			t.Fatalf("journal batches after recovery = %d, want 2", len(batches))
		}
		if batches[0].Events[0].TargetID != "link:a" || batches[1].Events[0].TargetID != "link:b" {
			t.Fatalf("recovered unlink events misordered: %q, %q",
				batches[0].Events[0].TargetID, batches[1].Events[0].TargetID)
		}

		calls := fix.inv.projectionCallSnapshot()
		if len(calls) != 2 {
			t.Fatalf("space projections = %d, want 2", len(calls))
		}
		wantTargets := []struct {
			actorID, spacePath, linkID string
		}{
			{actorID: "/general", spacePath: "/general", linkID: "link:a"},
			{actorID: "/other", spacePath: "/other", linkID: "link:b"},
		}
		for idx, want := range wantTargets {
			if calls[idx].ActorID != want.actorID {
				t.Fatalf("projection %d target actor = %q, want %q", idx, calls[idx].ActorID, want.actorID)
			}
			var payload struct {
				SpacePath string `json:"space_path"`
				LinkID    string `json:"link_id"`
				Unlinked  bool   `json:"unlinked"`
			}
			if err := json.Unmarshal(calls[idx].Payload, &payload); err != nil {
				t.Fatalf("decode projection %d: %v", idx, err)
			}
			if payload.SpacePath != want.spacePath || payload.LinkID != want.linkID || !payload.Unlinked {
				t.Fatalf("projection %d payload = %+v, want space=%s link=%s unlinked", idx, payload, want.spacePath, want.linkID)
			}
		}
	})
}

func TestSpaceCatalogActor_UnlinkRoutesAuthoritativeSubscriber(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/sales",
	})
	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:  catalog.CmdRegisterSymlink,
		Actor: admin,
		Symlink: &domain.SymlinkDef{
			LinkID:            "link:sales",
			ViaSpacePath:      "/general",
			HostSpacePath:     "/sales",
			EntityID:          "entity:sales",
			Mode:              domain.SymlinkRW,
			AllowedPredicates: []string{"works_at"},
		},
	})

	unlink := fix.runCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdUnlinkSymlink,
		Actor:     admin,
		SpacePath: "/sales",
		LinkID:    "link:sales",
	})
	if !unlink.Accepted {
		t.Fatalf("unlink without via_space_path rejected: code=%q", unlink.ErrorCode)
	}
	fix.waitOutboxDrain(t)

	calls := fix.inv.projectionCallSnapshot()
	if len(calls) != 1 {
		t.Fatalf("space projections = %d, want 1", len(calls))
	}
	if calls[0].ActorID != "/general" {
		t.Fatalf("omitted via_space_path routed revocation to actor %q, want /general", calls[0].ActorID)
	}
	var payload struct {
		SpacePath string `json:"space_path"`
		LinkID    string `json:"link_id"`
		Unlinked  bool   `json:"unlinked"`
	}
	if err := json.Unmarshal(calls[0].Payload, &payload); err != nil {
		t.Fatalf("decode projection payload: %v", err)
	}
	if payload.SpacePath != "/general" || payload.LinkID != "link:sales" || !payload.Unlinked {
		t.Fatalf("projection payload = %+v, want /general link:sales unlinked", payload)
	}

	fix.commitCommand(t, catalog.CatalogCommandReq{
		Kind:  catalog.CmdRegisterSymlink,
		Actor: admin,
		Symlink: &domain.SymlinkDef{
			LinkID:            "link:other",
			ViaSpacePath:      "/general",
			HostSpacePath:     "/sales",
			EntityID:          "entity:other",
			Mode:              domain.SymlinkRW,
			AllowedPredicates: []string{"works_at"},
		},
	})
	before := fix.persistedEnvelope(t)
	mismatch := fix.runCommand(t, catalog.CatalogCommandReq{
		Kind:         catalog.CmdUnlinkSymlink,
		Actor:        admin,
		SpacePath:    "/sales",
		ViaSpacePath: "/support",
		LinkID:       "link:other",
	})
	if mismatch.Accepted || mismatch.ErrorCode != "INVALID_SPACE_PATH" {
		t.Fatalf("mismatched via unlink = %+v, want INVALID_SPACE_PATH", mismatch)
	}
	after := fix.persistedEnvelope(t)
	if after.Control.Epoch != before.Control.Epoch || len(after.Outbox) != 0 {
		t.Fatalf("rejected mismatched unlink mutated control/outbox: %+v", after.Control)
	}
	if link := after.Domain.State.Symlinks["link:other"]; !link.Active || link.Epoch != 1 {
		t.Fatalf("rejected mismatched unlink mutated link: %+v", link)
	}
	if got := len(fix.inv.projectionCallSnapshot()); got != 1 {
		t.Fatalf("rejected mismatched unlink emitted projection: count=%d", got)
	}
}

func TestSpaceCatalogActor_TimeoutReminderRegistrationRecovery(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	t0 := fix.clockNow()
	actor := fix.catalogActor()

	fix.reminders.setFailRegister("catalog-op-timeout", true)
	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-a",
		Actor:     admin,
		SpacePath: "/general",
	}); err == nil || resp != nil && resp.Started {
		t.Fatalf("BeginCoordination with failing scheduler = %+v, %v; want error", resp, err)
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordIdle || env.Control.InFlightOp != "none" {
		t.Fatalf("control after failed reminder registration = %+v, want idle/none", env.Control)
	}
	if len(env.ReminderDeadlines) != 0 {
		t.Fatalf("failed registration retained reminder deadline: %+v", env.ReminderDeadlines)
	}
	if fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("catalog-op-timeout reminder registered despite scheduler failure")
	}

	fix.reminders.setFailRegister("catalog-op-timeout", false)
	started, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-a",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("BeginCoordination after scheduler recovery: %v", err)
	}
	if !started.Started || started.OpID != "op-a" {
		t.Fatalf("BeginCoordination after scheduler recovery = %+v, want started op-a", started)
	}
	if !fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("catalog-op-timeout reminder not registered after recovery")
	}
	env = fix.persistedEnvelope(t)
	if got := env.ReminderDeadlines["catalog-op-timeout"]; got != t0.Add(30*time.Second).UnixNano() {
		t.Fatalf("persisted deadline = %d, want %d", got, t0.Add(30*time.Second).UnixNano())
	}

	fix.advance(10 * time.Second)
	if err := fix.catalog.Reminders().UnregisterReminder(
		ctx, "SpaceCatalogActor", "global", "catalog-op-timeout",
	); err != nil {
		t.Fatalf("UnregisterReminder: %v", err)
	}
	fix.catalog.SimulateDeactivate("global")
	actor = fix.catalogActor()
	busy, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-b",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("busy BeginCoordination: %v", err)
	}
	if busy.Started || busy.OpID != "op-a" {
		t.Fatalf("busy BeginCoordination = %+v, want busy op-a", busy)
	}
	if !fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("busy BeginCoordination did not re-arm missing timeout reminder")
	}
	regs := fix.reminders.registrationsFor("catalog-op-timeout")
	if len(regs) != 2 {
		t.Fatalf("timeout registrations = %d, want 2: %+v", len(regs), regs)
	}
	if regs[1].due != 20*time.Second || !regs[1].at.Add(regs[1].due).Equal(t0.Add(30*time.Second)) {
		t.Fatalf("cold re-arm registration = %+v, want 20s due at %v", regs[1], t0.Add(30*time.Second))
	}
	env = fix.persistedEnvelope(t)
	if got := env.ReminderDeadlines["catalog-op-timeout"]; got != t0.Add(30*time.Second).UnixNano() {
		t.Fatalf("cold re-arm moved deadline to %d, want %d", got, t0.Add(30*time.Second).UnixNano())
	}
	fix.advance(20 * time.Second)
	if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
		t.Fatalf("FireReminder timeout: %v", err)
	}

	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-c",
		Actor:     admin,
		SpacePath: "/general",
	}); err != nil || !resp.Started || resp.OpID != "op-c" {
		t.Fatalf("BeginCoordination(op-c) = %+v, %v", resp, err)
	}
	fix.advance(31 * time.Second)
	if err := fix.catalog.Reminders().UnregisterReminder(
		ctx, "SpaceCatalogActor", "global", "catalog-op-timeout",
	); err != nil {
		t.Fatalf("UnregisterReminder(op-c): %v", err)
	}
	fix.catalog.SimulateDeactivate("global")
	actor = fix.catalogActor()
	expiredRecovery, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-d",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("cold BeginCoordination after missing expired reminder: %v", err)
	}
	if !expiredRecovery.Started || expiredRecovery.OpID != "op-d" {
		t.Fatalf("cold BeginCoordination after expired missing reminder = %+v, want started op-d", expiredRecovery)
	}
	env = fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordCoordinating || env.Control.InFlightOp != "op-d" {
		t.Fatalf("control after expired cold recovery = %+v, want coordinating op-d", env.Control)
	}
	if got := env.ReminderDeadlines["catalog-op-timeout"]; got != fix.clockNow().Add(30*time.Second).UnixNano() {
		t.Fatalf("expired recovery deadline = %d, want %d", got, fix.clockNow().Add(30*time.Second).UnixNano())
	}
}

func TestSpaceCatalogActor_BusyBeginPreservesTimeoutDeadline(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	t0 := fix.clockNow()
	actor := fix.catalogActor()

	begin := func(opID string) *catalog.BeginCoordResp {
		t.Helper()
		resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      opID,
			Actor:     admin,
			SpacePath: "/general",
		})
		if err != nil {
			t.Fatalf("BeginCoordination(%s): %v", opID, err)
		}
		return resp
	}

	if resp := begin("op-a"); !resp.Started || resp.OpID != "op-a" {
		t.Fatalf("BeginCoordination(op-a) = %+v, want started op-a", resp)
	}
	assertDeadline := func(want time.Time) {
		t.Helper()
		env := fix.persistedEnvelope(t)
		if got := env.ReminderDeadlines["catalog-op-timeout"]; got != want.UnixNano() {
			t.Fatalf("persisted deadline = %d, want %d (%v)", got, want.UnixNano(), want)
		}
	}
	assertDeadline(t0.Add(30 * time.Second))

	fix.advance(10 * time.Second)
	if resp := begin("op-b"); resp.Started || resp.OpID != "op-a" {
		t.Fatalf("busy BeginCoordination(op-b) = %+v, want busy op-a", resp)
	}
	assertDeadline(t0.Add(30 * time.Second))
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 1 {
		t.Fatalf("busy BeginCoordination re-registered live reminder: attempts = %d, want 1", got)
	}
	if got := len(fix.reminders.registrationsFor("catalog-op-timeout")); got != 1 {
		t.Fatalf("timeout registrations = %d, want 1: %+v", got, fix.reminders.registrationsFor("catalog-op-timeout"))
	}

	fix.advance(10 * time.Second)
	if resp := begin("op-c"); resp.Started || resp.OpID != "op-a" {
		t.Fatalf("busy BeginCoordination(op-c) = %+v, want busy op-a", resp)
	}
	assertDeadline(t0.Add(30 * time.Second))
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 1 {
		t.Fatalf("busy BeginCoordination at +20s re-registered live reminder: attempts = %d, want 1", got)
	}

	fix.advance(11 * time.Second)
	if resp := begin("op-d"); !resp.Started || resp.OpID != "op-d" {
		t.Fatalf("BeginCoordination(op-d) at +31s = %+v, want started op-d", resp)
	}
	regs := fix.reminders.registrationsFor("catalog-op-timeout")
	if len(regs) != 2 {
		t.Fatalf("timeout registrations after expiry recovery = %d, want 2: %+v", len(regs), regs)
	}
	if regs[1].due != 30*time.Second || !regs[1].at.Add(regs[1].due).Equal(t0.Add(31*time.Second+30*time.Second)) {
		t.Fatalf("expiry recovery registration = %+v, want due 30s at %v", regs[1], t0.Add(31*time.Second+30*time.Second))
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordCoordinating || env.Control.InFlightOp != "op-d" {
		t.Fatalf("control after expiration contention = %+v, want coordinating op-d", env.Control)
	}
	assertDeadline(t0.Add(31*time.Second + 30*time.Second))
	if resp, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID:  "op-a",
		Abort: true,
	}); err == nil {
		t.Fatalf("stale FinishCoordination(op-a) = %+v, want error", resp)
	}
	env = fix.persistedEnvelope(t)
	if env.Control.InFlightOp != "op-d" {
		t.Fatalf("stale abort changed owner: %+v", env.Control)
	}
}

func TestSpaceCatalogActor_RegistrationFailurePreservesConcurrentCommit(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	actor := fix.catalogActor()
	fix.inv.setFailJournal(true)
	fix.reminders.setFailRegister("catalog-op-timeout", true)
	gate := fix.reminders.blockNextRegister("catalog-op-timeout")

	type beginResult struct {
		resp *catalog.BeginCoordResp
		err  error
	}
	done := make(chan beginResult, 1)
	go func() {
		resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/general",
		})
		done <- beginResult{resp: resp, err: err}
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scheduler registration latency")
	}

	createResp := fix.runCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/sales",
	})
	if !createResp.Accepted {
		t.Fatalf("CREATE_SPACE /sales rejected during registration latency: %+v", createResp)
	}
	fix.waitJournalAttempt(t, 1)
	close(gate.release)

	var result beginResult
	select {
	case result = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for BeginCoordination rollback")
	}
	if result.err == nil {
		t.Fatalf("BeginCoordination = %+v, want scheduler registration error", result.resp)
	}

	env := fix.persistedEnvelope(t)
	if _, ok := env.Domain.State.Spaces["/sales"]; !ok {
		t.Fatal("failed reminder registration erased committed /sales space")
	}
	if env.Control.Phase != catalog.CoordIdle || env.Control.InFlightOp != "none" {
		t.Fatalf("control after rollback = %+v, want idle/none", env.Control)
	}
	if _, ok := env.ReminderDeadlines["catalog-op-timeout"]; ok {
		t.Fatalf("rollback retained reminder deadline: %+v", env.ReminderDeadlines)
	}
	if len(env.Outbox) != 1 || env.NextOutboxSeq != 1 {
		t.Fatalf("rollback rewound outbox: len=%d seq=%d, want len=1 seq=1", len(env.Outbox), env.NextOutboxSeq)
	}
	if fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("scheduler unexpectedly has timeout after failed registration")
	}
}

func TestSpaceCatalogActor_CanceledRegistrationRollsBackPersistedBegin(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	actor := fix.catalogActor()
	actor.SetStateManager(&cancelHonoringStateManager{
		MemStateManager: fix.catalog.StateManager("global"),
	})
	gate := fix.reminders.blockNextRegister("catalog-op-timeout")
	gate.honorCtx = true

	ctx, cancel := context.WithCancel(context.Background())
	type beginResult struct {
		resp *catalog.BeginCoordResp
		err  error
	}
	done := make(chan beginResult, 1)
	go func() {
		resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/general",
		})
		done <- beginResult{resp: resp, err: err}
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scheduler registration")
	}
	cancel()

	var result beginResult
	select {
	case result = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for canceled BeginCoordination rollback")
	}
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("BeginCoordination error = %v, want context.Canceled", result.err)
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordIdle || env.Control.InFlightOp != "none" {
		t.Fatalf("canceled registration stranded control = %+v, want idle/none", env.Control)
	}
	if len(env.ReminderDeadlines) != 0 {
		t.Fatalf("canceled registration stranded deadline: %+v", env.ReminderDeadlines)
	}
	if fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("canceled registration left a timeout reminder registered")
	}
}

func TestSpaceCatalogActor_StaleCompensationPreservesSuccessorReminderAck(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	actor := fix.catalogActor()

	gate := fix.reminders.blockNextRegister("catalog-op-timeout")
	type beginResult struct {
		resp *catalog.BeginCoordResp
		err  error
	}
	staleDone := make(chan beginResult, 1)
	go func() {
		resp, err := actor.BeginCoordination(context.Background(), catalog.BeginCoordReq{
			OpID:      "op1",
			Actor:     admin,
			SpacePath: "/general",
		})
		staleDone <- beginResult{resp: resp, err: err}
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first registration")
	}
	fix.advance(31 * time.Second)

	successor, err := actor.BeginCoordination(context.Background(), catalog.BeginCoordReq{
		OpID:      "op2",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil || !successor.Started || successor.OpID != "op2" {
		t.Fatalf("successor BeginCoordination(op2) = %+v, %v", successor, err)
	}
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 2 {
		t.Fatalf("scheduler attempts after successor registration = %d, want 2", got)
	}
	if got := len(fix.reminders.registrationsFor("catalog-op-timeout")); got != 1 {
		t.Fatalf("successor registrations = %d, want 1", got)
	}

	close(gate.release)
	select {
	case stale := <-staleDone:
		if stale.err == nil {
			t.Fatalf("stale BeginCoordination = %+v, want registration error", stale.resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stale registration failure")
	}

	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordCoordinating || env.Control.InFlightOp != "op2" {
		t.Fatalf("stale compensation changed successor control: %+v", env.Control)
	}
	wantDeadline := fix.clockNow().Add(30 * time.Second).UnixNano()
	if got := env.ReminderDeadlines["catalog-op-timeout"]; got != wantDeadline {
		t.Fatalf("successor deadline = %d, want %d", got, wantDeadline)
	}

	slow := fix.reminders.blockNextRegister("catalog-op-timeout")
	slow.honorCtx = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	busy, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op3",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("busy BeginCoordination after stale compensation = %+v, %v", busy, err)
	}
	if busy.Started || busy.OpID != "op2" {
		t.Fatalf("busy BeginCoordination = %+v, want busy op2", busy)
	}
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 2 {
		t.Fatalf("stale compensation forced successor re-registration: attempts = %d, want 2", got)
	}
	if got := len(fix.reminders.registrationsFor("catalog-op-timeout")); got != 1 {
		t.Fatalf("successor registrations after busy reply = %d, want 1", got)
	}
}

func TestSpaceCatalogActor_RegistrationOutageDoesNotBlockLiveTraffic(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	t0 := fix.clockNow()
	actor := fix.catalogActor()

	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op1",
		Actor:     admin,
		SpacePath: "/general",
	}); err != nil || !resp.Started || resp.OpID != "op1" {
		t.Fatalf("BeginCoordination(op1) = %+v, %v", resp, err)
	}
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 1 {
		t.Fatalf("initial registrations = %d, want 1", got)
	}
	fix.reminders.setFailRegister("catalog-op-timeout", true)

	busy, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op2",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("busy BeginCoordination during outage: %v", err)
	}
	if busy.Started || busy.OpID != "op1" {
		t.Fatalf("busy BeginCoordination = %+v, want busy op1", busy)
	}

	createResp := fix.runCommand(t, catalog.CatalogCommandReq{
		Kind:      catalog.CmdCreateSpace,
		Actor:     admin,
		SpacePath: "/sales",
	})
	if !createResp.Accepted {
		t.Fatalf("CREATE_SPACE /sales rejected during registration outage: %+v", createResp)
	}
	state, err := domain.NewSpaceState("/general")
	if err != nil {
		t.Fatalf("NewSpaceState: %v", err)
	}
	syncResp, err := actor.SyncFootprint(ctx, catalog.SyncFootprintReq{
		SpacePath:  "/general",
		SpaceState: state,
	})
	if err != nil {
		t.Fatalf("SyncFootprint during registration outage: %v", err)
	}
	if !syncResp.Accepted {
		t.Fatalf("SyncFootprint rejected during registration outage: %+v", syncResp)
	}
	if got := fix.reminders.attemptsFor("catalog-op-timeout"); got != 1 {
		t.Fatalf("live reminder traffic attempted scheduler writes: attempts = %d, want 1", got)
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordCoordinating || env.Control.InFlightOp != "op1" {
		t.Fatalf("control after live outage traffic = %+v, want coordinating op1", env.Control)
	}
	if got := env.ReminderDeadlines["catalog-op-timeout"]; got != t0.Add(30*time.Second).UnixNano() {
		t.Fatalf("persisted deadline = %d, want %d", got, t0.Add(30*time.Second).UnixNano())
	}
	if !fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("live timeout reminder disappeared during outage")
	}
}

func TestSpaceCatalogActor_StaleAbortDoesNotReleaseCurrentOwner(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	actor := fix.catalogActor()

	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-a",
		Actor:     admin,
		SpacePath: "/general",
	}); err != nil || !resp.Started {
		t.Fatalf("BeginCoordination(op-a) = %+v, %v", resp, err)
	}
	fix.advance(30 * time.Second)
	if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
		t.Fatalf("FireReminder timeout for op-a: %v", err)
	}
	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-b",
		Actor:     admin,
		SpacePath: "/general",
	}); err != nil || !resp.Started || resp.OpID != "op-b" {
		t.Fatalf("BeginCoordination(op-b) = %+v, %v", resp, err)
	}

	if resp, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID:  "op-a",
		Abort: true,
	}); err == nil {
		t.Fatalf("stale FinishCoordination(op-a, abort) = %+v, want error", resp)
	}
	env := fix.persistedEnvelope(t)
	if env.Control.Phase != catalog.CoordCoordinating || env.Control.InFlightOp != "op-b" {
		t.Fatalf("stale abort released current owner: control=%+v", env.Control)
	}
	busy, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID:      "op-c",
		Actor:     admin,
		SpacePath: "/general",
	})
	if err != nil {
		t.Fatalf("BeginCoordination(op-c): %v", err)
	}
	if busy.Started || busy.OpID != "op-b" {
		t.Fatalf("BeginCoordination(op-c) = %+v, want busy op-b", busy)
	}
	finished, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID:  "op-b",
		Abort: true,
	})
	if err != nil || !finished.Finished || !finished.Aborted {
		t.Fatalf("FinishCoordination(op-b, abort) = %+v, %v", finished, err)
	}
}

func TestSpaceCatalogActor_NonHoistCoordinationEmitsValidJournalEvent(t *testing.T) {
	t.Run("fresh_catalog_split_event_accepted_by_journal", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		actor := fix.catalogActor()

		if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "split-general",
			Actor:     admin,
			SpacePath: "/general",
		}); err != nil || !resp.Started {
			t.Fatalf("BeginCoordination = %+v, %v", resp, err)
		}
		if resp, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
			OpID:        "split-general",
			OldHostPath: "/general",
		}); err != nil || !resp.Finished || resp.Aborted {
			t.Fatalf("FinishCoordination = %+v, %v", resp, err)
		}
		fix.waitOutboxDrain(t)

		batches := fix.inv.appendedSnapshot()
		if len(batches) != 1 {
			t.Fatalf("journal batches = %d, want 1", len(batches))
		}
		if batches[0].MessageID == "" {
			t.Fatal("split AppendBatch missing idempotency key")
		}
		if len(batches[0].Events) != 1 {
			t.Fatalf("split AppendBatch events = %d, want 1", len(batches[0].Events))
		}
		ev := batches[0].Events[0]
		if ev.Type != domain.EventSpaceConfigChanged || ev.TargetID != "split-general" ||
			!strings.Contains(ev.Summary, "split-general") {
			t.Fatalf("split event = %+v, want operation-specific config event", ev)
		}
		jenv := fix.journalEnvelope(t)
		if len(jenv.Domain.Records) != 1 || jenv.Domain.Records[0].Event.TargetID != "split-general" {
			t.Fatalf("journal records = %+v, want split-general event", jenv.Domain.Records)
		}
	})

	t.Run("warm_catalog_split_does_not_reuse_previous_event", func(t *testing.T) {
		fix := newCatalogFixture(t)
		admin := catalogAdmin()
		ctx := context.Background()
		fix.commitCommand(t, catalog.CatalogCommandReq{
			Kind:      catalog.CmdCreateSpace,
			Actor:     admin,
			SpacePath: "/sales",
		})
		actor := fix.catalogActor()
		if _, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID:      "split-general",
			Actor:     admin,
			SpacePath: "/general",
		}); err != nil {
			t.Fatalf("BeginCoordination: %v", err)
		}
		if _, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
			OpID:        "split-general",
			OldHostPath: "/general",
		}); err != nil {
			t.Fatalf("FinishCoordination: %v", err)
		}
		fix.waitOutboxDrain(t)

		batches := fix.inv.appendedSnapshot()
		if len(batches) != 2 {
			t.Fatalf("journal batches = %d, want 2", len(batches))
		}
		if batches[0].MessageID == batches[1].MessageID {
			t.Fatalf("split event reused previous message id %q", batches[1].MessageID)
		}
		if batches[1].Events[0].TargetID != "split-general" ||
			!strings.Contains(batches[1].Events[0].Summary, "split-general") {
			t.Fatalf("warm split event = %+v, want split-general event", batches[1].Events[0])
		}
		jenv := fix.journalEnvelope(t)
		if len(jenv.Domain.Records) != 2 {
			t.Fatalf("journal records = %d, want 2", len(jenv.Domain.Records))
		}
		if jenv.Domain.Records[1].Event.TargetID != "split-general" ||
			jenv.Domain.Records[1].Event.TargetID == jenv.Domain.Records[0].Event.TargetID {
			t.Fatalf("warm journal event reused previous event: %+v", jenv.Domain.Records)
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

	for i := 0; i < 500; i++ {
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
	batches := fix.inv.appendedSnapshot()[baselineBatches:]
	if len(batches) != 2 {
		t.Fatalf("replayed pending batches = %d, want 2", len(batches))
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

func ptrCaller(p protocol.CallerPrincipal) *protocol.CallerPrincipal {
	return &p
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestSpaceCatalogActor_StaleTimeoutCallbackDoesNotReleaseSuccessor(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	actor := fix.catalogActor()

	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: "op-a", Actor: admin, SpacePath: "/general",
	}); err != nil || !resp.Started || resp.OpID != "op-a" {
		t.Fatalf("BeginCoordination(op-a) = %+v, %v", resp, err)
	}
	fix.advance(31 * time.Second)
	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: "op-b", Actor: admin, SpacePath: "/general",
	}); err != nil || !resp.Started || resp.OpID != "op-b" {
		t.Fatalf("BeginCoordination(op-b) = %+v, %v", resp, err)
	}
	acquired := fix.persistedEnvelope(t)
	deadline := acquired.ReminderDeadlines["catalog-op-timeout"]
	if acquired.Control.Phase != catalog.CoordCoordinating || acquired.Control.InFlightOp != "op-b" {
		t.Fatalf("control after op-b acquisition = %+v", acquired.Control)
	}

	// A delayed timeout callback from op-a arrives after op-b owns a fresh lease.
	if err := fix.catalog.FireReminder("global", "catalog-op-timeout"); err != nil {
		t.Fatalf("stale FireReminder: %v", err)
	}
	afterCallback := fix.persistedEnvelope(t)
	if afterCallback.Control != acquired.Control {
		t.Fatalf("stale callback changed control: got %+v want %+v", afterCallback.Control, acquired.Control)
	}
	if got := afterCallback.ReminderDeadlines["catalog-op-timeout"]; got != deadline {
		t.Fatalf("stale callback changed deadline: got %d want %d", got, deadline)
	}
	if !fix.catalog.Reminders().HasReminder("SpaceCatalogActor", "global", "catalog-op-timeout") {
		t.Fatal("stale callback canceled successor reminder")
	}

	baseline := len(fix.inv.appendedSnapshot())
	finished, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID: "op-b", OldHostPath: "/general",
	})
	if err != nil || !finished.Finished || finished.Aborted {
		t.Fatalf("FinishCoordination(op-b) = %+v, %v", finished, err)
	}
	fix.waitOutboxDrain(t)
	if len(fix.inv.appendedSnapshot()) <= baseline {
		t.Fatal("successor commit did not append to journal")
	}
	final := fix.persistedEnvelope(t)
	if final.Control.Phase != catalog.CoordIdle || final.Control.InFlightOp != "none" {
		t.Fatalf("control after successor commit = %+v", final.Control)
	}
}

func TestSpaceCatalogActor_ExpiredExplicitFinishRejected(t *testing.T) {
	fix := newCatalogFixture(t)
	admin := catalogAdmin()
	ctx := context.Background()
	actor := fix.catalogActor()

	if resp, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: "op-a", Actor: admin, SpacePath: "/general",
	}); err != nil || !resp.Started {
		t.Fatalf("BeginCoordination(op-a) = %+v, %v", resp, err)
	}
	fix.advance(31 * time.Second)
	before := fix.persistedEnvelope(t)
	baseline := len(fix.inv.appendedSnapshot())

	resp, err := actor.FinishCoordination(ctx, catalog.FinishCoordReq{
		OpID: "op-a", OldHostPath: "/general",
	})
	if !errors.Is(err, actorrt.ErrReminderExpired) {
		t.Fatalf("FinishCoordination after expiry = %+v, %v; want ErrReminderExpired", resp, err)
	}
	after := fix.persistedEnvelope(t)
	if after.Control != before.Control {
		t.Fatalf("expired finish changed control: got %+v want %+v", after.Control, before.Control)
	}
	if got := after.ReminderDeadlines["catalog-op-timeout"]; got != before.ReminderDeadlines["catalog-op-timeout"] {
		t.Fatalf("expired finish changed deadline: got %d want %d", got, before.ReminderDeadlines["catalog-op-timeout"])
	}
	if len(after.Outbox) != 0 || len(fix.inv.appendedSnapshot()) != baseline {
		t.Fatalf("expired finish staged outbox=%d or appended journal=%d", len(after.Outbox), len(fix.inv.appendedSnapshot())-baseline)
	}

	recovered, err := actor.BeginCoordination(ctx, catalog.BeginCoordReq{
		OpID: "op-b", Actor: admin, SpacePath: "/general",
	})
	if err != nil || !recovered.Started || recovered.OpID != "op-b" {
		t.Fatalf("BeginCoordination(op-b after expiry) = %+v, %v", recovered, err)
	}
}
