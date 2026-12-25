package actorhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	catalogdomain "github.com/lonegunmanb/erya/internal/actor/catalog/domain"
	"github.com/lonegunmanb/erya/internal/actor/journal"
	journaldomain "github.com/lonegunmanb/erya/internal/actor/journal/domain"
	"github.com/lonegunmanb/erya/internal/actor/space"
	spacedomain "github.com/lonegunmanb/erya/internal/actor/space/domain"
	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
	"github.com/lonegunmanb/erya/internal/relay"
)

const (
	globalActorID       = "global"
	catalogActorType    = "SpaceCatalogActor"
	journalActorType    = "EventJournalActor"
	spaceActorType      = "SpaceActor"
	drainStableTicks    = 3
	drainPollInterval   = 2 * time.Millisecond
	defaultDrainTimeout = 5 * time.Second
)

// MemCluster wires all three erya actors onto in-memory harnesses behind a
// turn-locked, in-memory relay bus.
type MemCluster struct {
	catalogHarness *actorrt.MemHarness[*catalog.SpaceCatalogActor]
	journalHarness *actorrt.MemHarness[*journal.EventJournalActor]
	spaceHarness   *actorrt.MemHarness[*space.SpaceActor]

	pub     *lazyMemPublisher
	bus     *relay.InMemoryBus
	invoker relay.ActorInvoker

	mu       sync.Mutex
	catalog  map[string]struct{}
	journals map[string]struct{}
	spaces   map[string]struct{}

	catalogSnapshots catalogSnapshotCache
	spaceSnapshots   spaceSnapshotCache

	migratedMu      sync.Mutex
	catalogMigrated map[string]*catalog.SpaceCatalogActor
	spaceMigrated   map[string]*space.SpaceActor

	closeOnce sync.Once
	closeErr  error
}

// NewMemCluster constructs a fully wired in-memory cluster.
func NewMemCluster(bootstrapAdminUserID string) (*MemCluster, error) {
	adminID := strings.TrimSpace(bootstrapAdminUserID)
	if adminID == "" {
		adminID = defaultAdminID
	}
	c := &MemCluster{
		pub:             &lazyMemPublisher{},
		catalog:         make(map[string]struct{}),
		journals:        make(map[string]struct{}),
		spaces:          make(map[string]struct{}),
		catalogMigrated: make(map[string]*catalog.SpaceCatalogActor),
		spaceMigrated:   make(map[string]*space.SpaceActor),
	}
	c.catalogHarness = actorrt.NewMemHarness(func() *catalog.SpaceCatalogActor {
		return catalog.NewSpaceCatalogActor(actorrt.Config[catalog.CatalogCtrl, catalog.CatalogDomain]{
			ReminderScheduler: c.catalogHarness.Reminders(),
			RelayPublisher:    c.pub,
			TransformOutgoing: CatalogOutboxTransformer,
		}, &catalogdomain.Logic{BootstrapAdminUserID: adminID})
	})
	c.journalHarness = actorrt.NewMemHarness(func() *journal.EventJournalActor {
		return journal.NewEventJournalActor(actorrt.Config[journal.JournalCtrl, journal.JournalDomain]{
			ReminderScheduler: c.journalHarness.Reminders(),
			RelayPublisher:    c.pub,
		}, &journaldomain.Logic{MaxCapacity: domain.DefaultJournalMaxCapacity})
	})
	c.spaceHarness = actorrt.NewMemHarness(func() *space.SpaceActor {
		return space.NewSpaceActor(actorrt.Config[space.SpaceCtrl, space.SpaceDomain]{
			ReminderScheduler: c.spaceHarness.Reminders(),
			RelayPublisher:    c.pub,
			TransformOutgoing: SpaceOutboxTransformer,
		}, &spacedomain.Logic{})
	})
	router := &memRouter{cluster: c}
	turnLocked, _ := relay.NewTurnLockedInvoker(router)
	c.invoker = turnLocked
	c.bus = relay.NewInMemoryBus(turnLocked, relay.BusOptions{DisableWakeWait: true})
	c.pub.setBus(c.bus)
	return c, nil
}

// Invoker returns the turn-locked actor invoker shared by all hosted actors.
func (c *MemCluster) Invoker() relay.ActorInvoker {
	return c.invoker
}

func (c *MemCluster) wrapCatalogStateManager(id string, inst *catalog.SpaceCatalogActor) {
	if _, ok := inst.GetStateManager().(*publishingStateManager[catalog.CatalogCtrl, catalog.CatalogDomain]); ok {
		return
	}
	inst.SetStateManager(newPublishingStateManager[catalog.CatalogCtrl, catalog.CatalogDomain](
		inst.GetStateManager(),
		func(dom catalog.CatalogDomain) {
			c.catalogSnapshots.publish(id, dom.State)
		},
	))
}

func (c *MemCluster) wrapSpaceStateManager(id string, inst *space.SpaceActor) {
	if _, ok := inst.GetStateManager().(*publishingStateManager[space.SpaceCtrl, space.SpaceDomain]); ok {
		return
	}
	inst.SetStateManager(newPublishingStateManager[space.SpaceCtrl, space.SpaceDomain](
		inst.GetStateManager(),
		func(dom space.SpaceDomain) {
			c.spaceSnapshots.publish(id, dom)
		},
	))
}

// Catalog returns the singleton SpaceCatalogActor instance.
func (c *MemCluster) Catalog() *catalog.SpaceCatalogActor {
	c.track(catalogActorType, globalActorID)
	inst := c.catalogHarness.GetOrActivate(globalActorID)
	c.wrapCatalogStateManager(globalActorID, inst)
	_ = c.ensureCatalogOutboxMigrated(context.Background(), globalActorID, inst)
	// Direct actor access bypasses the routed invoker wrappers, so drop cached
	// snapshots before handing out the raw actor pointer.
	c.catalogSnapshots.invalidate(globalActorID)
	return inst
}

func (c *MemCluster) ensureCatalogOutboxMigrated(ctx context.Context, id string, inst *catalog.SpaceCatalogActor) error {
	c.migratedMu.Lock()
	defer c.migratedMu.Unlock()
	if c.catalogMigrated[id] == inst {
		return nil
	}
	if err := migrateRetiredOutbox(ctx, c.catalogHarness.StateManager(id)); err != nil {
		return err
	}
	c.catalogMigrated[id] = inst
	return nil
}

func (c *MemCluster) ensureSpaceOutboxMigrated(ctx context.Context, id string, inst *space.SpaceActor) error {
	c.migratedMu.Lock()
	defer c.migratedMu.Unlock()
	if c.spaceMigrated[id] == inst {
		return nil
	}
	if err := migrateRetiredOutbox(ctx, c.spaceHarness.StateManager(id)); err != nil {
		return err
	}
	c.spaceMigrated[id] = inst
	return nil
}

// Journal returns the singleton EventJournalActor instance.
func (c *MemCluster) Journal() *journal.EventJournalActor {
	c.track(journalActorType, globalActorID)
	return c.journalHarness.GetOrActivate(globalActorID)
}

// Space returns the SpaceActor instance for the normalized space path.
func (c *MemCluster) Space(spacePath string) *space.SpaceActor {
	id := normalizeSpaceActorID(spacePath)
	c.track(spaceActorType, id)
	inst := c.spaceHarness.GetOrActivate(id)
	c.wrapSpaceStateManager(id, inst)
	_ = c.ensureSpaceOutboxMigrated(context.Background(), id, inst)
	// Direct actor access bypasses the routed invoker wrappers, so drop cached
	// snapshots before handing out the raw actor pointer.
	c.spaceSnapshots.invalidate(id)
	return inst
}

// WaitOutboxDrained polls active actor envelopes until every outbox and
// projection queue is empty for several consecutive ticks.
func (c *MemCluster) WaitOutboxDrained(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = defaultDrainTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ticker := time.NewTicker(drainPollInterval)
	defer ticker.Stop()
	stable := 0
	for {
		if !c.hasPending(ctx) {
			stable++
			if stable >= drainStableTicks {
				return nil
			}
		} else {
			stable = 0
		}
		select {
		case <-ctx.Done():
			return c.drainTimeoutError(ctx.Err())
		case <-ticker.C:
		}
	}
}

// Close stops the in-memory relay bus. It is safe to call multiple times.
func (c *MemCluster) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		if c.bus != nil {
			if err := c.bus.Close(); err != nil {
				c.closeErr = fmt.Errorf("actorhost: close mem cluster: %w", err)
			}
		}
	})
	return c.closeErr
}

func (c *MemCluster) track(actorType, actorID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch actorType {
	case catalogActorType:
		c.catalog[actorID] = struct{}{}
	case journalActorType:
		c.journals[actorID] = struct{}{}
	case spaceActorType:
		c.spaces[actorID] = struct{}{}
	}
}

func (c *MemCluster) trackedSnapshot() (catalogIDs, journalIDs, spaceIDs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	catalogIDs = sortedSetKeys(c.catalog)
	journalIDs = sortedSetKeys(c.journals)
	spaceIDs = sortedSetKeys(c.spaces)
	return catalogIDs, journalIDs, spaceIDs
}

func sortedSetKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func (c *MemCluster) hasPending(ctx context.Context) bool {
	catalogIDs, journalIDs, spaceIDs := c.trackedSnapshot()
	for _, id := range catalogIDs {
		if c.stateHasPending(ctx, c.catalogHarness.StateManager(id)) {
			return true
		}
	}
	for _, id := range journalIDs {
		if c.stateHasPending(ctx, c.journalHarness.StateManager(id)) {
			return true
		}
	}
	for _, id := range spaceIDs {
		if c.stateHasPending(ctx, c.spaceHarness.StateManager(id)) {
			return true
		}
	}
	return false
}

func (c *MemCluster) stateHasPending(ctx context.Context, sm *actorrt.MemStateManager) bool {
	exists, err := sm.Contains(ctx, actorrt.KeyActorEnvelope)
	if err != nil || !exists {
		return false
	}
	var raw struct {
		Outbox []json.RawMessage `json:"outbox"`
	}
	if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &raw); err != nil {
		return false
	}
	return len(raw.Outbox) > 0
}

func (c *MemCluster) drainTimeoutError(cause error) error {
	catalogIDs, journalIDs, spaceIDs := c.trackedSnapshot()
	return fmt.Errorf(
		"actorhost: outbox drain timeout after polling (catalog=%v journal=%v spaces=%v): %w",
		catalogIDs, journalIDs, spaceIDs, cause,
	)
}

func normalizeSpaceActorID(spacePath string) string {
	if norm, err := domain.NormalizeSpacePath(spacePath); err == nil {
		return norm
	}
	return spacePath
}

type lazyMemPublisher struct {
	mu  sync.RWMutex
	bus *relay.InMemoryBus
}

func (p *lazyMemPublisher) setBus(bus *relay.InMemoryBus) {
	p.mu.Lock()
	p.bus = bus
	p.mu.Unlock()
}

func (p *lazyMemPublisher) current() *relay.InMemoryBus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.bus
}

func (p *lazyMemPublisher) PublishOutbox(ctx context.Context, env protocol.OutboxEnvelope) error {
	bus := p.current()
	if bus == nil {
		return errors.New("actorhost: mem publisher not initialized")
	}
	return bus.PublishOutbox(ctx, env)
}

func (p *lazyMemPublisher) PublishWake(ctx context.Context, wake protocol.WakeEnvelope) error {
	bus := p.current()
	if bus == nil {
		return errors.New("actorhost: mem publisher not initialized")
	}
	return bus.PublishWake(ctx, wake)
}

type memRouter struct {
	cluster *MemCluster
}

func (r *memRouter) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	payload []byte,
) ([]byte, error) {
	switch actorType {
	case catalogActorType:
		return r.invokeCatalog(ctx, actorID, method, payload)
	case journalActorType:
		return r.invokeJournal(ctx, actorID, method, payload)
	case spaceActorType:
		return r.invokeSpace(ctx, actorID, method, payload)
	default:
		return nil, fmt.Errorf("actorhost: unknown actor type %q", actorType)
	}
}

func decodeRequest(payload []byte, target any) error {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	return nil
}

func encodeResponse(resp any) ([]byte, error) {
	raw, err := json.Marshal(resp)
	if err != nil {
		return nil, fmt.Errorf("encode response: %w", err)
	}
	return raw, nil
}

func (r *memRouter) invokeCatalog(ctx context.Context, actorID, method string, payload []byte) ([]byte, error) {
	c := r.cluster
	id := actorID
	if id == "" {
		id = globalActorID
	}
	c.track(catalogActorType, id)
	inst := c.catalogHarness.GetOrActivate(id)
	c.wrapCatalogStateManager(id, inst)
	if err := c.ensureCatalogOutboxMigrated(ctx, id, inst); err != nil {
		return nil, err
	}
	switch method {
	case "GetCatalogSnapshot":
		var req catalog.GetCatalogReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := c.catalogSnapshots.query(id, func() (*catalog.GetCatalogResp, error) {
			return inst.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		}, req)
		return marshalIfNoErr(resp, err)
	case "ApplyCatalogCommand", "SyncFootprint":
		raw, err := invokeCatalogMethod(ctx, inst, method, payload)
		if err != nil {
			c.catalogSnapshots.invalidate(id)
		}
		return raw, err
	default:
		return invokeCatalogMethod(ctx, inst, method, payload)
	}
}

func invokeCatalogMethod(
	ctx context.Context,
	inst *catalog.SpaceCatalogActor,
	method string,
	payload []byte,
) ([]byte, error) {
	switch method {
	case "RegisterEntity":
		var req catalog.RegisterEntityReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.RegisterEntity(ctx, req)
		return marshalIfNoErr(resp, err)
	case "RegisterManifest":
		var req catalog.RegisterManifestReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.RegisterManifest(ctx, req)
		return marshalIfNoErr(resp, err)
	case "GetManifest":
		var req catalog.GetManifestReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.GetManifest(ctx, req)
		return marshalIfNoErr(resp, err)
	case "RegisterVerifiedSnapshot":
		var req catalog.RegisterVerifiedSnapshotReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.RegisterVerifiedSnapshot(ctx, req)
		return marshalIfNoErr(resp, err)
	case "GetVerifiedSnapshot":
		var req catalog.GetVerifiedSnapshotReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.GetVerifiedSnapshot(ctx, req)
		return marshalIfNoErr(resp, err)
	case "ApplyCatalogCommand":
		var req catalog.CatalogCommandReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.ApplyCatalogCommand(ctx, req)
		return marshalIfNoErr(resp, err)
	case "SyncFootprint":
		var req catalog.SyncFootprintReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.SyncFootprint(ctx, req)
		return marshalIfNoErr(resp, err)
	case "GetCatalogSnapshot":
		var req catalog.GetCatalogReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.GetCatalogSnapshot(ctx, req)
		return marshalIfNoErr(resp, err)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.AckOutbox(ctx, &req)
		return marshalIfNoErr(resp, err)
	case "DispatchReminder":
		name, err := decodeReminderName(payload)
		if err != nil {
			return nil, err
		}
		dispatchErr := inst.DispatchReminder(ctx, name)
		return marshalIfNoErr(struct{}{}, dispatchErr)
	default:
		return nil, fmt.Errorf("actorhost: unknown method %q on %s", method, catalogActorType)
	}
}

func (r *memRouter) invokeJournal(ctx context.Context, actorID, method string, payload []byte) ([]byte, error) {
	c := r.cluster
	id := actorID
	if id == "" {
		id = globalActorID
	}
	c.track(journalActorType, id)
	inst := c.journalHarness.GetOrActivate(id)
	return invokeJournalMethod(ctx, inst, method, payload)
}

func invokeJournalMethod(
	ctx context.Context,
	inst *journal.EventJournalActor,
	method string,
	payload []byte,
) ([]byte, error) {
	switch method {
	case "AppendBatch":
		var req journal.AppendBatchReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.AppendBatch(ctx, req)
		return marshalIfNoErr(resp, err)
	case "RotateEpoch":
		var req journal.RotateEpochReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.RotateEpoch(ctx, req)
		return marshalIfNoErr(resp, err)
	case "PollEvents":
		var req journal.PollEventsReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.PollEvents(ctx, req)
		return marshalIfNoErr(resp, err)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.AckOutbox(ctx, &req)
		return marshalIfNoErr(resp, err)
	case "DispatchReminder":
		name, err := decodeReminderName(payload)
		if err != nil {
			return nil, err
		}
		dispatchErr := inst.DispatchReminder(ctx, name)
		return marshalIfNoErr(struct{}{}, dispatchErr)
	default:
		return nil, fmt.Errorf("actorhost: unknown method %q on %s", method, journalActorType)
	}
}

func (r *memRouter) invokeSpace(ctx context.Context, actorID, method string, payload []byte) ([]byte, error) {
	c := r.cluster
	id := normalizeSpaceActorID(actorID)
	c.track(spaceActorType, id)
	inst := c.spaceHarness.GetOrActivate(id)
	c.wrapSpaceStateManager(id, inst)
	if err := c.ensureSpaceOutboxMigrated(ctx, id, inst); err != nil {
		return nil, err
	}
	switch method {
	case "QuerySpace":
		var req space.QuerySpaceReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := c.spaceSnapshots.query(id, func() (*space.QuerySpaceResp, error) {
			return inst.QuerySpace(ctx, space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: req.SpacePath})
		}, req)
		return marshalIfNoErr(resp, err)
	case "ApplyMutation", "ReviewPending", "RollbackBotBatch":
		raw, err := invokeSpaceMethod(ctx, inst, method, payload)
		if err != nil {
			c.spaceSnapshots.invalidate(id)
		}
		return raw, err
	default:
		return invokeSpaceMethod(ctx, inst, method, payload)
	}
}

func invokeSpaceMethod(
	ctx context.Context,
	inst *space.SpaceActor,
	method string,
	payload []byte,
) ([]byte, error) {
	switch method {
	case "QuerySchemaDependencies":
		var req space.QuerySchemaDepsReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.QuerySchemaDependencies(ctx, req)
		return marshalIfNoErr(resp, err)
	case "IngestObservation":
		var req space.IngestObservationReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.IngestObservation(ctx, req)
		return marshalIfNoErr(resp, err)
	case "IngestClaim":
		var req space.IngestClaimReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.IngestClaim(ctx, req)
		return marshalIfNoErr(resp, err)
	case "ApplyMutation":
		var req space.ApplyMutationReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.ApplyMutation(ctx, req)
		return marshalIfNoErr(resp, err)
	case "ReviewPending":
		var req space.ReviewPendingReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.ReviewPending(ctx, req)
		return marshalIfNoErr(resp, err)
	case "RollbackBotBatch":
		var req space.RollbackBotReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.RollbackBotBatch(ctx, req)
		return marshalIfNoErr(resp, err)
	case "QuerySpace":
		var req space.QuerySpaceReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.QuerySpace(ctx, req)
		return marshalIfNoErr(resp, err)
	case "AckOutbox":
		var req protocol.AckOutboxReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		resp, err := inst.AckOutbox(ctx, &req)
		return marshalIfNoErr(resp, err)
	case "DispatchReminder":
		name, err := decodeReminderName(payload)
		if err != nil {
			return nil, err
		}
		dispatchErr := inst.DispatchReminder(ctx, name)
		return marshalIfNoErr(struct{}{}, dispatchErr)
	default:
		return nil, fmt.Errorf("actorhost: unknown method %q on %s", method, spaceActorType)
	}
}

func decodeReminderName(payload []byte) (string, error) {
	var name string
	if err := decodeRequest(payload, &name); err != nil {
		return "", err
	}
	return name, nil
}

func marshalIfNoErr(resp any, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return encodeResponse(resp)
}
