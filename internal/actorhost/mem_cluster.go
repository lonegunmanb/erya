package actorhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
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
	case "GetEvaluationCatalogSnapshot":
		var req catalog.GetCatalogReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		state, err := c.catalogSnapshots.load(id, func() (*catalog.GetCatalogResp, error) {
			return inst.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
		})
		if err != nil {
			return nil, err
		}
		return marshalIfNoErr(phaseAwareCatalogResponse(state, req), nil)
	case "GetCatalogSnapshot":
		var req catalog.GetCatalogReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		if req.Scoped && req.Caller != nil && req.EvidenceClaimID == "" {
			state, err := c.catalogSnapshots.load(id, func() (*catalog.GetCatalogResp, error) {
				return inst.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
			})
			if err != nil {
				return nil, err
			}
			return marshalIfNoErr(phaseAwareCatalogResponse(state, req), nil)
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
		if req.Kind == space.QueryActiveClaims && req.IncludeGroundedFacts {
			dom, err := c.loadSpaceDomain(ctx, id, inst)
			if err != nil {
				return nil, err
			}
			resp, err := queryBusinessClaims(dom, req)
			return marshalIfNoErr(resp, err)
		}
		resp, err := c.spaceSnapshots.query(id, func() (*space.QuerySpaceResp, error) {
			return inst.QuerySpace(ctx, space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: req.SpacePath})
		}, req)
		return marshalIfNoErr(resp, err)
	case "QuerySchemaDependencies":
		var req space.QuerySchemaDepsReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		dom, err := c.loadSpaceDomain(ctx, id, inst)
		if err != nil {
			return nil, err
		}
		resp, err := queryBoundedSchemaDependencies(dom, req)
		return marshalIfNoErr(resp, err)
	case "QueryBusinessClaims":
		var req space.QuerySpaceReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		dom, err := c.loadSpaceDomain(ctx, id, inst)
		if err != nil {
			return nil, err
		}
		req.Kind = space.QueryActiveClaims
		resp, err := queryBusinessClaims(dom, req)
		return marshalIfNoErr(resp, err)
	case "QueryReplayLedger":
		var req ReplayLedgerReq
		if err := decodeRequest(payload, &req); err != nil {
			return nil, err
		}
		dom, err := c.loadSpaceDomain(ctx, id, inst)
		if err != nil {
			return nil, err
		}
		resp, err := buildReplayLedgerWireBounded(ctx, dom, req)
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

type ReplayMetadataRecord struct {
	ID        string                    `json:"id"`
	Effective *domain.EffectiveInterval `json:"effective,omitempty"`
	KnownAt   time.Time                 `json:"known_at,omitempty"`
}

type ReplayLedgerReq struct {
	SpacePath       string   `json:"space_path"`
	ClaimIDs        []string `json:"claim_ids,omitempty"`
	EntityIDs       []string `json:"entity_ids,omitempty"`
	MaxRows         int      `json:"max_rows,omitempty"`
	MaxRecords      int      `json:"max_records,omitempty"`
	MaxPayloadBytes int      `json:"max_payload_bytes,omitempty"`
}

type ReplayLedgerResp struct {
	Ledger       domain.SpaceLedger     `json:"ledger"`
	Observations []ReplayMetadataRecord `json:"observations,omitempty"`
	Claims       []ReplayMetadataRecord `json:"claims,omitempty"`
	RowsRead     int                    `json:"rows_read"`
	PayloadBytes int                    `json:"payload_bytes,omitempty"`
	Truncated    bool                   `json:"truncated,omitempty"`
}

const maxQueryScanRows = 4096

func queryBoundedSchemaDependencies(
	dom space.SpaceDomain,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, error) {
	if req.Limit <= 0 {
		return nil, fmt.Errorf("%w: limit must be positive", domain.ErrInvalidInput)
	}
	dom.EnsureSchemaIndexes()
	keys := boundedSchemaKeys(dom, req.EntityIDs)
	trimmed := make(map[string][]string)
	remaining := req.Limit
	truncated := false
	for _, key := range keys {
		postings := dom.SchemaSubjectIndex[key]
		kept := make([]string, 0, min(len(postings), max(remaining, 0)))
		for _, claimID := range postings {
			claim, ok := dom.State.Ledger.Claims[claimID]
			if !ok {
				continue
			}
			if req.AsOfSeq != nil && claim.Seq > *req.AsOfSeq {
				continue
			}
			if remaining <= 0 {
				truncated = true
				break
			}
			kept = append(kept, claimID)
			remaining--
		}
		if len(kept) > 0 {
			trimmed[key] = kept
		}
	}
	view := dom
	view.SchemaSubjectIndex = trimmed
	resp, err := (&spacedomain.Logic{}).QuerySchemaDependencies(space.SpaceCtrl{}, view, req)
	if err != nil {
		return nil, err
	}
	if resp != nil && truncated && !resp.Truncated {
		resp.Truncated = true
	}
	return resp, nil
}

func boundedSchemaKeys(dom space.SpaceDomain, entityIDs []string) []string {
	seen := make(map[string]bool, len(entityIDs))
	queue := make([]string, 0, len(entityIDs))
	for _, raw := range entityIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		queue = append(queue, id)
	}
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		for _, linkID := range dom.SchemaMentionLinkIndex[current] {
			link, ok := dom.State.Ledger.MentionLinks[linkID]
			if !ok || link.Kind != domain.MentionSameAs {
				continue
			}
			other := link.LeftMentionID
			if other == current {
				other = link.RightMentionID
			}
			if other != "" && !seen[other] {
				seen[other] = true
				queue = append(queue, other)
			}
		}
	}
	sort.Strings(queue)
	return queue
}

func queryBusinessClaims(dom space.SpaceDomain, req space.QuerySpaceReq) (*space.QuerySpaceResp, error) {
	if req.Offset < 0 || req.Limit <= 0 {
		return nil, fmt.Errorf("%w: offset must be non-negative and limit must be positive", domain.ErrInvalidInput)
	}
	if dom.QueryIndex == nil {
		dom.QueryIndex = domain.BuildQueryIndex(dom.State)
	}
	idx := dom.QueryIndex
	business := make([]string, 0, len(idx.ActiveClaimIDs))
	for _, claimID := range idx.ActiveClaimIDs {
		claim, ok := dom.State.Ledger.Claims[claimID]
		if !ok || isSchemaDependencyPredicate(claim.Predicate) {
			continue
		}
		business = append(business, claimID)
	}
	total := len(business)
	start := min(req.Offset, total)
	count := min(req.Limit, total-start)
	if count > maxQueryScanRows {
		count = maxQueryScanRows
	}
	end := start + count
	resp := &space.QuerySpaceResp{
		Total:    total,
		HasMore:  end < total,
		RowsRead: count,
	}
	if resp.HasMore {
		resp.NextOffset = end
		resp.RowsRead++
	}
	pageIDs := business[start:end]
	if len(pageIDs) == 0 {
		return resp, nil
	}
	if !req.IncludeGroundedFacts {
		resp.Claims = make([]domain.Claim, 0, len(pageIDs))
		for _, claimID := range pageIDs {
			resp.Claims = append(resp.Claims, dom.State.Ledger.Claims[claimID])
		}
		return resp, nil
	}
	for _, claimID := range pageIDs {
		if fact, ok := groundBusinessClaim(dom, idx, claimID); ok {
			resp.GroundedFacts = append(resp.GroundedFacts, fact)
		}
	}
	return resp, nil
}

func groundBusinessClaim(
	dom space.SpaceDomain,
	idx *domain.QueryIndex,
	claimID string,
) (domain.SignedFactRecord, bool) {
	claim, ok := dom.State.Ledger.Claims[claimID]
	if !ok {
		return domain.SignedFactRecord{}, false
	}
	roots := domain.ResolveIndependentRoots(dom.State.Ledger, claim.ObsID, 0)
	if len(roots) == 0 {
		return domain.SignedFactRecord{}, false
	}
	args := slices.Clone(claim.ArgMentionIDs)
	scalar := make(map[int]bool, len(claim.ScalarArgIndexes))
	for _, i := range claim.ScalarArgIndexes {
		scalar[i] = true
	}
	for i := range args {
		if scalar[i] {
			continue
		}
		if resolved := idx.CanonicalByMention[args[i]]; resolved != "" {
			args[i] = resolved
		}
	}
	origin := dom.State.SpacePath
	namespaced := make([]string, 0, len(roots))
	for _, root := range roots {
		if root == "" || origin == "" || strings.Contains(root, "#") {
			namespaced = append(namespaced, root)
			continue
		}
		namespaced = append(namespaced, origin+"#"+root)
	}
	entityIndexes := make([]int, 0, len(args))
	for i := range args {
		if !scalar[i] {
			entityIndexes = append(entityIndexes, i)
		}
	}
	return domain.SignedFactRecord{
		Predicate:        claim.Predicate,
		Args:             args,
		EntityArgIndexes: entityIndexes,
		Polarity:         claim.Polarity,
		NamespacedRoots:  namespaced,
		OriginSpacePath:  origin,
		ClaimID:          claim.ID,
	}, true
}

func isSchemaDependencyPredicate(predicate string) bool {
	switch predicate {
	case "instance_of", "subtype_of", "process_bind":
		return true
	default:
		return false
	}
}

//nolint:gocognit // Phase-aware scoped projection keeps schema exclusion and closure in one pass.
func phaseAwareCatalogResponse(state domain.CatalogState, req catalog.GetCatalogReq) *catalog.GetCatalogResp {
	resp := &catalog.GetCatalogResp{Generation: state.Generation}
	if req.Caller != nil {
		if allowed, denied, err := domain.AllowedSearchScope(state, *req.Caller); err == nil {
			resp.AllowedPrefixes = allowed
			resp.DeniedVaultFences = denied
		}
	}
	if !req.Scoped || len(req.EntityIDs) == 0 {
		resp.Catalog = filterCatalogSchemaPostings(state)
		return resp
	}
	allowed := make(map[string]bool)
	queue := make([]string, 0, len(req.EntityIDs))
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" || allowed[id] {
			return
		}
		allowed[id] = true
		queue = append(queue, id)
	}
	for _, id := range req.EntityIDs {
		add(id)
	}
	for head := 0; head < len(queue); head++ {
		id := queue[head]
		for _, loc := range state.EntityFactIndex[id] {
			if isSchemaDependencyPredicate(loc.Predicate) {
				continue
			}
			for _, endpoint := range loc.EntityArgIDs {
				add(endpoint)
			}
		}
	}
	scoped := domain.CatalogState{
		Generation:       state.Generation,
		Spaces:           cloneCatalogSpaces(state.Spaces),
		AgentCeilings:    cloneCatalogCeilings(state.AgentCeilings),
		EntityFootprints: make(map[string][]domain.FootprintEntry, len(allowed)),
		EntityRegistry:   make(map[string]domain.EntityMeta, len(allowed)),
		PeerLinks:        make(map[string]domain.PeerLink),
		EntityFactIndex:  make(map[string][]domain.FactLocator, len(allowed)),
	}
	included := make([]string, 0, len(allowed))
	for id := range allowed {
		present := false
		if meta, ok := state.EntityRegistry[id]; ok {
			scoped.EntityRegistry[id] = meta
			present = true
		}
		if entries, ok := state.EntityFootprints[id]; ok {
			scoped.EntityFootprints[id] = slices.Clone(entries)
			present = true
		}
		if locators, ok := state.EntityFactIndex[id]; ok {
			kept := filterSchemaLocators(locators)
			if len(kept) > 0 {
				scoped.EntityFactIndex[id] = kept
				present = true
			}
		}
		if present {
			included = append(included, id)
		}
	}
	for id, link := range state.PeerLinks {
		if allowed[link.SourceEntityID] || allowed[link.TargetEntityID] {
			scoped.PeerLinks[id] = link
		}
	}
	scoped = scoped.WithDerivedIndexes()
	sort.Strings(included)
	resp.Catalog = scoped
	resp.ScopedEntityIDs = included
	return resp
}

func filterCatalogSchemaPostings(state domain.CatalogState) domain.CatalogState {
	footprints := make(map[string][]domain.FootprintEntry, len(state.EntityFootprints))
	for entityID, entries := range state.EntityFootprints {
		footprints[entityID] = slices.Clone(entries)
	}
	entities := make(map[string]domain.EntityMeta, len(state.EntityRegistry))
	for entityID, meta := range state.EntityRegistry {
		entities[entityID] = meta
	}
	links := make(map[string]domain.PeerLink, len(state.PeerLinks))
	for id, link := range state.PeerLinks {
		links[id] = link
	}
	factIndex := make(map[string][]domain.FactLocator, len(state.EntityFactIndex))
	for entityID, postings := range state.EntityFactIndex {
		if kept := filterSchemaLocators(postings); len(kept) > 0 {
			factIndex[entityID] = kept
		}
	}
	archivedSpaces := make([]domain.SpaceNode, len(state.ArchivedSpaces))
	for i, node := range state.ArchivedSpaces {
		archivedSpaces[i] = node.Clone()
	}
	return domain.CatalogState{
		Generation:       state.Generation,
		Spaces:           cloneCatalogSpaces(state.Spaces),
		ArchivedSpaces:   archivedSpaces,
		AgentCeilings:    cloneCatalogCeilings(state.AgentCeilings),
		EntityFootprints: footprints,
		EntityRegistry:   entities,
		PeerLinks:        links,
		EntityFactIndex:  factIndex,
	}.WithDerivedIndexes()
}

func filterSchemaLocators(postings []domain.FactLocator) []domain.FactLocator {
	kept := make([]domain.FactLocator, 0, len(postings))
	for _, loc := range postings {
		if isSchemaDependencyPredicate(loc.Predicate) {
			continue
		}
		kept = append(kept, loc)
	}
	return kept
}

func cloneCatalogSpaces(in map[string]domain.SpaceNode) map[string]domain.SpaceNode {
	out := make(map[string]domain.SpaceNode, len(in))
	for path, node := range in {
		out[path] = node.Clone()
	}
	return out
}

func cloneCatalogCeilings(in map[string]domain.AgentCeiling) map[string]domain.AgentCeiling {
	out := make(map[string]domain.AgentCeiling, len(in))
	for id, ceiling := range in {
		out[id] = ceiling.Clone()
	}
	return out
}

func (c *MemCluster) loadSpaceDomain(ctx context.Context, id string, inst *space.SpaceActor) (space.SpaceDomain, error) {
	c.spaceSnapshots.mu.Lock()
	dom, ok := c.spaceSnapshots.entries[id]
	c.spaceSnapshots.mu.Unlock()
	if ok && (len(dom.ObservationMetadata) > 0 || len(dom.ClaimMetadata) > 0) {
		prepareSpaceDomain(&dom)
		return dom, nil
	}
	sm := c.spaceHarness.StateManager(id)
	if exists, err := sm.Contains(ctx, actorrt.KeyActorEnvelope); err == nil && exists {
		var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
		if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err == nil {
			prepareSpaceDomain(&env.Domain)
			c.spaceSnapshots.publish(id, env.Domain)
			return env.Domain, nil
		}
	}
	if ok {
		prepareSpaceDomain(&dom)
		return dom, nil
	}
	raw, err := inst.QuerySpace(ctx, space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: id})
	if err != nil {
		return space.SpaceDomain{}, err
	}
	if raw == nil || raw.State == nil {
		return space.SpaceDomain{}, fmt.Errorf("actorhost: space %s has no state", id)
	}
	dom = space.SpaceDomain{State: *raw.State}
	dom.QueryIndex = domain.BuildQueryIndex(dom.State)
	prepareSpaceDomain(&dom)
	c.spaceSnapshots.publish(id, dom)
	return dom, nil
}

func prepareSpaceDomain(dom *space.SpaceDomain) {
	if dom == nil {
		return
	}
	if dom.QueryIndex == nil {
		dom.QueryIndex = domain.BuildQueryIndex(dom.State)
	}
	dom.QueryIndex = augmentedQueryIndexFor(dom.State.SpacePath, dom.State, dom.QueryIndex)
	dom.EnsureSchemaIndexes()
}

type augmentedQueryIndexEntry struct {
	mu        sync.Mutex
	source    *domain.QueryIndex
	augmented *domain.QueryIndex
}

var augmentedQueryIndexCache sync.Map

// augmentedQueryIndexFor adds role(Subject, Name, Object) claims to the
// entity-claim lookup by subject and object. The generic QueryIndex skips
// arguments declared scalar by an ontology role, while replay role facts are
// always keyed by Subject and Object. The augmented index is cached per space
// and derived QueryIndex so replay RPCs never scan the ledger.
func augmentedQueryIndexFor(
	spacePath string,
	state domain.SpaceState,
	idx *domain.QueryIndex,
) *domain.QueryIndex {
	if idx == nil {
		return nil
	}
	entryAny, _ := augmentedQueryIndexCache.LoadOrStore(spacePath, &augmentedQueryIndexEntry{})
	entry := entryAny.(*augmentedQueryIndexEntry)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.source == idx && entry.augmented != nil {
		return entry.augmented
	}
	entityClaims := make(map[string][]string, len(idx.EntityClaims))
	for id, claims := range idx.EntityClaims {
		entityClaims[id] = claims
	}
	changed := false
	for _, claimID := range idx.SortedClaimIDs {
		claim, ok := state.Ledger.Claims[claimID]
		if !ok || claim.Predicate != domain.RolePredicate || len(claim.ArgMentionIDs) < domain.RoleArity {
			continue
		}
		for _, position := range []int{0, 2} {
			entityID := strings.TrimSpace(claim.ArgMentionIDs[position])
			if entityID == "" || slices.Contains(entityClaims[entityID], claimID) {
				continue
			}
			entityClaims[entityID] = append(entityClaims[entityID], claimID)
			changed = true
		}
	}
	if !changed {
		entry.source = idx
		entry.augmented = idx
		return idx
	}
	augmented := *idx
	augmented.EntityClaims = entityClaims
	entry.source = idx
	entry.augmented = &augmented
	return &augmented
}

// buildReplayLedgerWireBounded assembles replay evidence through indexed
// keyed lookups only. It never scans unrelated claims, mentions, links or
// tombstones, and it stops with Truncated set as soon as the row, record or
// payload allowance is reached.
func buildReplayLedgerWireBounded( //nolint:funlen,gocognit // Bounded indexed selection keeps every collection branch in one place.
	ctx context.Context,
	dom space.SpaceDomain,
	req ReplayLedgerReq,
) (ReplayLedgerResp, error) {
	ledger := domain.NewSpaceLedger()
	out := ReplayLedgerResp{Ledger: ledger}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	dom.EnsureSchemaIndexes()
	if dom.QueryIndex == nil {
		dom.QueryIndex = domain.BuildQueryIndex(dom.State)
	}
	maxRows := req.MaxRows
	if maxRows <= 0 {
		maxRows = maxQueryScanRows
	}
	maxRecords := req.MaxRecords
	if maxRecords <= 0 {
		maxRecords = maxQueryScanRows
	}
	maxPayload := req.MaxPayloadBytes
	if maxPayload <= 0 {
		maxPayload = 1 << 20
	}
	rowsRead := 0
	records := 0
	payload := 0
	truncated := false

	canReadRow := func() bool {
		if ctx.Err() != nil || rowsRead >= maxRows {
			truncated = true
			return false
		}
		return true
	}
	addRecord := func(encoded []byte) bool {
		if records >= maxRecords || payload+len(encoded) > maxPayload {
			truncated = true
			return false
		}
		records++
		payload += len(encoded)
		return true
	}

	claimSet := make(map[string]bool)
	for _, raw := range req.EntityIDs {
		entityID := strings.TrimSpace(raw)
		if entityID == "" {
			continue
		}
		keys := []string{entityID}
		if canonical := dom.QueryIndex.CanonicalByMention[entityID]; canonical != "" && canonical != entityID {
			keys = append(keys, canonical)
		}
		for _, key := range keys {
			if !canReadRow() {
				break
			}
			rowsRead++
			for _, claimID := range dom.QueryIndex.EntityClaims[key] {
				claimSet[claimID] = true
			}
		}
		if truncated {
			break
		}
	}
	for _, raw := range req.ClaimIDs {
		if id := strings.TrimSpace(raw); id != "" {
			claimSet[id] = true
		}
	}

	obsSet := make(map[string]bool)
	mentionSet := make(map[string]bool)
	for _, claimID := range sortedStringSet(claimSet) {
		if !canReadRow() {
			break
		}
		rowsRead++
		claim, ok := dom.State.Ledger.Claims[claimID]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(claim)
		if err != nil {
			return out, err
		}
		if !addRecord(encoded) {
			break
		}
		ledger.Claims[claimID] = claim
		if claim.ObsID != "" {
			obsSet[claim.ObsID] = true
		}
		for _, mentionID := range claim.ArgMentionIDs {
			if mentionID != "" {
				mentionSet[mentionID] = true
			}
		}
	}

	for _, obsID := range sortedStringSet(obsSet) {
		if !canReadRow() {
			break
		}
		rowsRead++
		obs, ok := dom.State.Ledger.Observations[obsID]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(obs)
		if err != nil {
			return out, err
		}
		if !addRecord(encoded) {
			break
		}
		ledger.Observations[obsID] = obs
	}

	linkSet := make(map[string]bool)
	scannedMentions := make(map[string]bool)
	for !truncated {
		progress := false
		for _, mentionID := range sortedStringSet(mentionSet) {
			if scannedMentions[mentionID] {
				continue
			}
			if !canReadRow() {
				break
			}
			rowsRead++
			scannedMentions[mentionID] = true
			progress = true
			for _, linkID := range dom.SchemaMentionLinkIndex[mentionID] {
				if linkSet[linkID] {
					continue
				}
				if !canReadRow() {
					break
				}
				rowsRead++
				link, ok := dom.State.Ledger.MentionLinks[linkID]
				if !ok {
					continue
				}
				if !mentionSet[link.LeftMentionID] && !mentionSet[link.RightMentionID] {
					continue
				}
				encoded, err := json.Marshal(link)
				if err != nil {
					return out, err
				}
				if !addRecord(encoded) {
					break
				}
				ledger.MentionLinks[linkID] = link
				linkSet[linkID] = true
				if link.LeftMentionID != "" {
					mentionSet[link.LeftMentionID] = true
				}
				if link.RightMentionID != "" {
					mentionSet[link.RightMentionID] = true
				}
			}
			if truncated {
				break
			}
		}
		if truncated || !progress {
			break
		}
	}

	for _, mentionID := range sortedStringSet(mentionSet) {
		if !canReadRow() {
			break
		}
		rowsRead++
		mention, ok := dom.State.Ledger.Mentions[mentionID]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(mention)
		if err != nil {
			return out, err
		}
		if !addRecord(encoded) {
			break
		}
		ledger.Mentions[mentionID] = mention
	}

	type tombstoneKey struct {
		kind domain.TombstoneTargetKind
		id   string
	}
	queue := make([]tombstoneKey, 0, len(ledger.Claims)+len(ledger.Observations)+len(ledger.MentionLinks))
	for id := range ledger.Claims {
		queue = append(queue, tombstoneKey{kind: domain.TargetClaim, id: id})
	}
	for id := range ledger.Observations {
		queue = append(queue, tombstoneKey{kind: domain.TargetObservation, id: id})
	}
	for id := range ledger.MentionLinks {
		queue = append(queue, tombstoneKey{kind: domain.TargetMentionLink, id: id})
	}
	sort.Slice(queue, func(i, j int) bool {
		if queue[i].kind != queue[j].kind {
			return queue[i].kind < queue[j].kind
		}
		return queue[i].id < queue[j].id
	})
	visitedTombstoneKeys := make(map[tombstoneKey]bool)
	tombstoneSet := make(map[string]bool)
	for head := 0; head < len(queue) && !truncated; head++ {
		key := queue[head]
		if visitedTombstoneKeys[key] {
			continue
		}
		if !canReadRow() {
			break
		}
		rowsRead++
		visitedTombstoneKeys[key] = true
		for _, tombID := range dom.SchemaTombstoneIndex[space.SchemaTombstoneTargetKey(key.kind, key.id)] {
			if tombstoneSet[tombID] {
				continue
			}
			if !canReadRow() {
				break
			}
			rowsRead++
			tomb, ok := dom.State.Ledger.Tombstones[tombID]
			if !ok {
				continue
			}
			encoded, err := json.Marshal(tomb)
			if err != nil {
				return out, err
			}
			if !addRecord(encoded) {
				break
			}
			ledger.Tombstones[tombID] = tomb
			tombstoneSet[tombID] = true
			queue = append(queue, tombstoneKey{kind: domain.TargetTombstone, id: tombID})
		}
	}

	out.Observations = replayObservationMetadataBounded(dom, ledger.Observations, &rowsRead, &records, &payload, &truncated, maxRows, maxRecords, maxPayload)
	out.Claims = replayClaimMetadataBounded(dom, ledger.Claims, &rowsRead, &records, &payload, &truncated, maxRows, maxRecords, maxPayload)
	out.RowsRead = rowsRead
	out.PayloadBytes = payload
	out.Truncated = truncated
	if err := ctx.Err(); err != nil {
		return out, err
	}
	return out, nil
}

func sortedStringSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func replayObservationMetadataBounded(
	dom space.SpaceDomain,
	observations map[string]domain.Observation,
	rowsRead, records, payload *int,
	truncated *bool,
	maxRows, maxRecords, maxPayload int,
) []ReplayMetadataRecord {
	out := make([]ReplayMetadataRecord, 0, len(observations))
	for _, id := range sortedObservationIDs(observations) {
		if *truncated || *rowsRead >= maxRows {
			*truncated = true
			break
		}
		*rowsRead++
		meta, ok := dom.ObservationMetadata[id]
		if !ok {
			continue
		}
		rec := ReplayMetadataRecord{ID: id, Effective: cloneEffectiveInterval(meta.EffectiveInterval), KnownAt: derefTime(meta.KnownAt)}
		encoded, err := json.Marshal(rec)
		if err != nil || *records >= maxRecords || *payload+len(encoded) > maxPayload {
			*truncated = true
			break
		}
		*records++
		*payload += len(encoded)
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func replayClaimMetadataBounded(
	dom space.SpaceDomain,
	claims map[string]domain.Claim,
	rowsRead, records, payload *int,
	truncated *bool,
	maxRows, maxRecords, maxPayload int,
) []ReplayMetadataRecord {
	out := make([]ReplayMetadataRecord, 0, len(claims))
	for _, id := range sortedClaimIDs(claims) {
		if *truncated || *rowsRead >= maxRows {
			*truncated = true
			break
		}
		*rowsRead++
		meta, ok := dom.ClaimMetadata[id]
		if !ok {
			continue
		}
		rec := ReplayMetadataRecord{ID: id, Effective: cloneEffectiveInterval(meta.EffectiveInterval), KnownAt: derefTime(meta.KnownAt)}
		encoded, err := json.Marshal(rec)
		if err != nil || *records >= maxRecords || *payload+len(encoded) > maxPayload {
			*truncated = true
			break
		}
		*records++
		*payload += len(encoded)
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedObservationIDs(observations map[string]domain.Observation) []string {
	out := make([]string, 0, len(observations))
	for id := range observations {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func sortedClaimIDs(claims map[string]domain.Claim) []string {
	out := make([]string, 0, len(claims))
	for id := range claims {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func cloneEffectiveInterval(interval *domain.EffectiveInterval) *domain.EffectiveInterval {
	if interval == nil {
		return nil
	}
	copied := *interval
	return &copied
}

func derefTime(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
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

// GetEvaluationCatalogSnapshot serves the phase-aware evaluation projection.
// Reverse schema postings (where an entity is the object of instance_of or
// subtype_of) are removed before serialization so explicit type roots never
// materialize unrelated directory members.
func (s *CatalogActorServer) GetEvaluationCatalogSnapshot(
	ctx context.Context,
	req catalog.GetCatalogReq,
) (*catalog.GetCatalogResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	id := decodeActorID(s.binding.transportID)
	state, err := s.snapshots.load(id, func() (*catalog.GetCatalogResp, error) {
		return s.SpaceCatalogActor.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{})
	})
	if err != nil {
		return nil, err
	}
	return phaseAwareCatalogResponse(state, req), nil
}

// QuerySchemaDependencies serves the bounded physical schema query on the
// persistent Dapr host with the same contract as the in-memory router.
func (s *SpaceActorServer) QuerySchemaDependencies(
	ctx context.Context,
	req space.QuerySchemaDepsReq,
) (*space.QuerySchemaDepsResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	dom, err := loadSpaceServerDomain(ctx, s)
	if err != nil {
		return nil, err
	}
	return queryBoundedSchemaDependencies(dom, req)
}

// QueryBusinessClaims serves the bounded phase-1 business-only page on the
// persistent Dapr host with the same contract as the in-memory router.
func (s *SpaceActorServer) QueryBusinessClaims(
	ctx context.Context,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	dom, err := loadSpaceServerDomain(ctx, s)
	if err != nil {
		return nil, err
	}
	req.Kind = space.QueryActiveClaims
	return queryBusinessClaims(dom, req)
}

// QueryReplayLedger serves bounded replay evidence on the persistent Dapr host
// with the same contract as the in-memory router.
func (s *SpaceActorServer) QueryReplayLedger(
	ctx context.Context,
	req ReplayLedgerReq,
) (*ReplayLedgerResp, error) {
	if err := s.migrateLegacyOutbox(ctx); err != nil {
		return nil, err
	}
	dom, err := loadSpaceServerDomain(ctx, s)
	if err != nil {
		return nil, err
	}
	resp, err := buildReplayLedgerWireBounded(ctx, dom, req)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// PersistentSpaceActorServerForTest wraps the persistent SpaceActorServer for
// host-parity tests. It preserves the legacy QuerySpace business-page contract
// alongside the dedicated QueryBusinessClaims method used by the coordinator.
type PersistentSpaceActorServerForTest struct {
	*SpaceActorServer
}

// QuerySpace routes legacy business-page requests through the dedicated
// business-only contract while leaving ordinary space queries unchanged.
func (s *PersistentSpaceActorServerForTest) QuerySpace(
	ctx context.Context,
	req space.QuerySpaceReq,
) (*space.QuerySpaceResp, error) {
	if req.Kind == space.QueryActiveClaims && req.IncludeGroundedFacts {
		return s.QueryBusinessClaims(ctx, req)
	}
	return s.SpaceActorServer.QuerySpace(ctx, req)
}

// NewPersistentSpaceActorServerForTest constructs the persistent actor wrapper
// around an existing space actor. It exists so host-parity tests can dispatch
// the registered actor contract without spawning daprd.
func NewPersistentSpaceActorServerForTest(actor *space.SpaceActor, spacePath string) *PersistentSpaceActorServerForTest {
	srv := &SpaceActorServer{
		SpaceActor: actor,
		binding:    managedStateBinder{tracker: newActorActivationTracker()},
		snapshots:  spaceSnapshotCache{entries: make(map[string]space.SpaceDomain)},
	}
	srv.SetID(encodeActorID(spacePath))
	return &PersistentSpaceActorServerForTest{SpaceActorServer: srv}
}

// DispatchPersistentSpaceActorMethodForTest invokes a method by name on the
// registered SpaceActorServer using the Dapr actor reflection contract.
func DispatchPersistentSpaceActorMethodForTest(
	ctx context.Context,
	srv any,
	method string,
	payload []byte,
) ([]byte, error) {
	fn := reflect.ValueOf(srv).MethodByName(method)
	if !fn.IsValid() {
		return nil, fmt.Errorf("actorhost: SpaceActorServer has no method %q", method)
	}
	sig := fn.Type()
	errorType := reflect.TypeOf((*error)(nil)).Elem()
	if sig.NumIn() != 2 || sig.NumOut() != 2 || !sig.Out(1).Implements(errorType) {
		return nil, fmt.Errorf("actorhost: SpaceActorServer method %q has unsupported signature", method)
	}
	reqType := sig.In(1)
	var arg reflect.Value
	if reqType.Kind() == reflect.Pointer {
		arg = reflect.New(reqType.Elem())
	} else {
		arg = reflect.New(reqType).Elem()
	}
	if len(payload) > 0 && string(payload) != "null" {
		target := arg.Interface()
		if reqType.Kind() != reflect.Pointer {
			target = arg.Addr().Interface()
		}
		if err := json.Unmarshal(payload, target); err != nil {
			return nil, fmt.Errorf("actorhost: decode %s request: %w", method, err)
		}
	}
	out := fn.Call([]reflect.Value{reflect.ValueOf(ctx), arg})
	if !out[1].IsNil() {
		return nil, out[1].Interface().(error)
	}
	return json.Marshal(out[0].Interface())
}

func loadSpaceServerDomain(ctx context.Context, s *SpaceActorServer) (space.SpaceDomain, error) {
	id := decodeActorID(s.binding.transportID)
	s.snapshots.mu.Lock()
	dom, ok := s.snapshots.entries[id]
	s.snapshots.mu.Unlock()
	if ok && (len(dom.ObservationMetadata) > 0 || len(dom.ClaimMetadata) > 0 || dom.SchemaIndexVersion > 0) {
		prepareSpaceDomain(&dom)
		return dom, nil
	}
	if sm := s.GetStateManager(); sm != nil {
		if exists, err := sm.Contains(ctx, actorrt.KeyActorEnvelope); err == nil && exists {
			var env actorrt.PersistedEnvelope[space.SpaceCtrl, space.SpaceDomain]
			if err := sm.Get(ctx, actorrt.KeyActorEnvelope, &env); err == nil {
				prepareSpaceDomain(&env.Domain)
				s.snapshots.publish(id, env.Domain)
				return env.Domain, nil
			}
		}
	}
	if ok {
		prepareSpaceDomain(&dom)
		return dom, nil
	}
	raw, err := s.SpaceActor.QuerySpace(ctx, space.QuerySpaceReq{Kind: space.QueryRawState, SpacePath: id})
	if err != nil {
		return space.SpaceDomain{}, err
	}
	if raw == nil || raw.State == nil {
		return space.SpaceDomain{}, fmt.Errorf("actorhost: space %s has no state", id)
	}
	dom = space.SpaceDomain{State: *raw.State}
	dom.QueryIndex = domain.BuildQueryIndex(dom.State)
	prepareSpaceDomain(&dom)
	s.snapshots.publish(id, dom)
	return dom, nil
}
