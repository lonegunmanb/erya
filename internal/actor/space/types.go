package space

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/dapr/go-sdk/actor"

	"github.com/lonegunmanb/erya/internal/actorrt"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const schemaIndexVersion = 2

type spaceQueryView struct {
	ctrl SpaceCtrl
	dom  SpaceDomain
}

type spaceQueryCache struct {
	mu   sync.RWMutex
	view *spaceQueryView
}

func (c *spaceQueryCache) get() *spaceQueryView {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.view
}

func (c *spaceQueryCache) set(view *spaceQueryView) {
	c.mu.Lock()
	c.view = view
	c.mu.Unlock()
}

func (c *spaceQueryCache) invalidate() {
	c.set(nil)
}

var (
	spaceQueryCachesMu sync.Mutex
	spaceQueryCaches   = make(map[weak.Pointer[SpaceActor]]weak.Pointer[spaceQueryCache])
)

func spaceQueryCacheFor(a *SpaceActor) *spaceQueryCache {
	key := weak.Make(a)
	spaceQueryCachesMu.Lock()
	defer spaceQueryCachesMu.Unlock()
	for actorKey, cacheKey := range spaceQueryCaches {
		if actorKey.Value() == nil || cacheKey.Value() == nil {
			delete(spaceQueryCaches, actorKey)
		}
	}
	if cached := spaceQueryCaches[key].Value(); cached != nil {
		return cached
	}
	cache := &spaceQueryCache{}
	spaceQueryCaches[key] = weak.Make(cache)
	return cache
}

type spaceQueryStateManager struct {
	inner actor.StateManagerContext
	cache *spaceQueryCache

	mu             sync.Mutex
	envelopeStaged bool
	pendingEval    *EvalSnapCache
	committedEval  *EvalSnapCache
}

var _ actor.StateManagerContext = (*spaceQueryStateManager)(nil)

func evalSnapCacheFromEnvelope(value any) *EvalSnapCache {
	switch env := value.(type) {
	case actorrt.PersistedEnvelope[SpaceCtrl, SpaceDomain]:
		return env.Domain.EvalSnapCache.Clone()
	case *actorrt.PersistedEnvelope[SpaceCtrl, SpaceDomain]:
		if env == nil {
			return nil
		}
		return env.Domain.EvalSnapCache.Clone()
	default:
		return nil
	}
}

func (m *spaceQueryStateManager) stageEnvelope(value any) {
	m.mu.Lock()
	m.envelopeStaged = true
	m.pendingEval = evalSnapCacheFromEnvelope(value)
	m.mu.Unlock()
}

func (m *spaceQueryStateManager) clearEvalCache() {
	m.mu.Lock()
	m.pendingEval = nil
	m.committedEval = nil
	m.mu.Unlock()
}

func (m *spaceQueryStateManager) backfillEvalCache(reply any) {
	m.mu.Lock()
	committed := m.committedEval
	m.mu.Unlock()
	if env, ok := reply.(*actorrt.PersistedEnvelope[SpaceCtrl, SpaceDomain]); ok && env != nil {
		env.Domain.EvalSnapCache = committed.Clone()
	}
}

func (m *spaceQueryStateManager) Add(ctx context.Context, stateName string, value any) error {
	if err := m.inner.Add(ctx, stateName, value); err != nil {
		if stateName == actorrt.KeyActorEnvelope {
			m.clearEvalCache()
		}
		return err
	}
	if stateName == actorrt.KeyActorEnvelope {
		m.stageEnvelope(value)
	}
	return nil
}

func (m *spaceQueryStateManager) Get(ctx context.Context, stateName string, reply any) error {
	if err := m.inner.Get(ctx, stateName, reply); err != nil {
		return err
	}
	if stateName == actorrt.KeyActorEnvelope {
		m.backfillEvalCache(reply)
	}
	return nil
}

func (m *spaceQueryStateManager) Set(ctx context.Context, stateName string, value any) error {
	if err := m.inner.Set(ctx, stateName, value); err != nil {
		if stateName == actorrt.KeyActorEnvelope {
			m.clearEvalCache()
		}
		return err
	}
	if stateName == actorrt.KeyActorEnvelope {
		m.stageEnvelope(value)
	}
	return nil
}

func (m *spaceQueryStateManager) SetWithTTL(ctx context.Context, stateName string, value any, ttl time.Duration) error {
	if err := m.inner.SetWithTTL(ctx, stateName, value, ttl); err != nil {
		if stateName == actorrt.KeyActorEnvelope {
			m.clearEvalCache()
		}
		return err
	}
	if stateName == actorrt.KeyActorEnvelope {
		m.stageEnvelope(value)
	}
	return nil
}

func (m *spaceQueryStateManager) Remove(ctx context.Context, stateName string) error {
	if err := m.inner.Remove(ctx, stateName); err != nil {
		if stateName == actorrt.KeyActorEnvelope {
			m.clearEvalCache()
		}
		return err
	}
	if stateName == actorrt.KeyActorEnvelope {
		m.mu.Lock()
		m.envelopeStaged = true
		m.pendingEval = nil
		m.committedEval = nil
		m.mu.Unlock()
	}
	return nil
}

func (m *spaceQueryStateManager) Contains(ctx context.Context, stateName string) (bool, error) {
	return m.inner.Contains(ctx, stateName)
}

func (m *spaceQueryStateManager) Save(ctx context.Context) error {
	if err := m.inner.Save(ctx); err != nil {
		m.mu.Lock()
		m.envelopeStaged = false
		m.pendingEval = nil
		m.committedEval = nil
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	staged := m.envelopeStaged
	if staged {
		m.committedEval = m.pendingEval
		m.pendingEval = nil
		m.envelopeStaged = false
	}
	m.mu.Unlock()
	if staged {
		m.cache.invalidate()
	}
	return nil
}

func (m *spaceQueryStateManager) Flush(ctx context.Context) {
	m.mu.Lock()
	m.envelopeStaged = false
	m.pendingEval = nil
	m.committedEval = nil
	m.mu.Unlock()
	m.inner.Flush(ctx)
}

// evalSnapshotProbe counts full-space snapshotState evaluations performed by
// the space domain logic. Tests use it to assert evaluation de-duplication
// and fallback invariants independently of the self-reported LastEvalCount.
var evalSnapshotProbe atomic.Int64

// RecordEvalSnapshot increments the snapshotState evaluation probe.
func RecordEvalSnapshot() { evalSnapshotProbe.Add(1) }

// EvalSnapshotCount returns the cumulative snapshotState evaluation count.
func EvalSnapshotCount() int64 { return evalSnapshotProbe.Load() }

// discardActorEvalCache clears the actor-side committed evaluation snapshot
// after a rejected ingest turn without changing durable state or the returned
// error. Flush propagates through host state-manager wrappers down to
// spaceQueryStateManager, which drops the transient eval cache and discards
// any uncommitted staged state.
func discardActorEvalCache(ctx context.Context, sm actor.StateManagerContext) {
	sm.Flush(ctx)
}

func (a *SpaceActor) SetStateManager(sm actor.StateManagerContext) {
	if sm == nil {
		a.ServerImplBaseCtx.SetStateManager(nil)
		return
	}
	cache := spaceQueryCacheFor(a)
	current := a.GetStateManager()
	if sm == current {
		return
	}
	if existing, ok := current.(*spaceQueryStateManager); ok {
		if sm == actor.StateManagerContext(existing) {
			return
		}
		// Host wrappers (e.g. actorhost's publishing manager) wrap the current
		// query-aware manager. Keep that wrapper on top so host type assertions
		// remain idempotent while the query cache hook stays in the chain.
		a.ServerImplBaseCtx.SetStateManager(sm)
		return
	}
	a.ServerImplBaseCtx.SetStateManager(&spaceQueryStateManager{inner: sm, cache: cache})
}

func SchemaTombstoneTargetKey(kind domain.TombstoneTargetKind, targetID string) string {
	return string(kind) + "\x00" + targetID
}

func CloneOntologyLayers(in []domain.OntologyLayer) []domain.OntologyLayer {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.OntologyLayer, len(in))
	for i, layer := range in {
		out[i] = layer.Clone()
	}
	return out
}

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for key, values := range in {
		out[key] = slices.Clone(values)
	}
	return out
}

// BitemporalMetadata persists the explicit effective-time interval and
// knowledge instant supplied at observation/claim ingestion time. Every value
// originates from the caller; no wall-clock timestamp is ever synthesized.
type BitemporalMetadata struct {
	EffectiveInterval *domain.EffectiveInterval `json:"effective_interval,omitempty"`
	KnownAt           *time.Time                `json:"known_at,omitempty"`
}

func (m BitemporalMetadata) Clone() BitemporalMetadata {
	out := BitemporalMetadata{}
	if m.EffectiveInterval != nil {
		interval := *m.EffectiveInterval
		out.EffectiveInterval = &interval
	}
	if m.KnownAt != nil {
		known := *m.KnownAt
		out.KnownAt = &known
	}
	return out
}

func (m BitemporalMetadata) Equal(other BitemporalMetadata) bool {
	if (m.EffectiveInterval == nil) != (other.EffectiveInterval == nil) {
		return false
	}
	if m.EffectiveInterval != nil && !effectiveIntervalEqual(*m.EffectiveInterval, *other.EffectiveInterval) {
		return false
	}
	if (m.KnownAt == nil) != (other.KnownAt == nil) {
		return false
	}
	if m.KnownAt != nil && !m.KnownAt.Equal(*other.KnownAt) {
		return false
	}
	return true
}

func effectiveIntervalEqual(a, b domain.EffectiveInterval) bool {
	return a.Kind == b.Kind &&
		a.Start.Equal(b.Start) &&
		a.End.Equal(b.End) &&
		a.Earliest.Equal(b.Earliest) &&
		a.Latest.Equal(b.Latest)
}

func cloneMetadataMap(in map[string]BitemporalMetadata) map[string]BitemporalMetadata {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]BitemporalMetadata, len(in))
	for id, meta := range in {
		out[id] = meta.Clone()
	}
	return out
}

// EvalSnapCache is the transient, save-committed evaluation observation used
// by the Stage 8 mutation de-duplication path. It is excluded from wire and
// actor-envelope JSON and is keyed by the full evaluation input tuple.
type EvalSnapCache struct {
	SpacePath              string               `json:"-"`
	NextSeq                uint64               `json:"-"`
	NextRevID              uint64               `json:"-"`
	MaxCreatedFacts        int                  `json:"-"`
	CaseID                 string               `json:"-"`
	AncestorOntologyDigest string               `json:"-"`
	Snapshot               *domain.EvalSnapshot `json:"-"`
	LastEvalCount          int                  `json:"-"`
	CacheHit               bool                 `json:"-"`
}

// Clone deep-copies the cache and its immutable evaluation snapshot.
func (c *EvalSnapCache) Clone() *EvalSnapCache {
	if c == nil {
		return nil
	}
	out := *c
	out.Snapshot = CloneEvalSnapshot(c.Snapshot)
	return &out
}

// CloneEvalSnapshot deep-copies every map and slice in an evaluation snapshot.
func CloneEvalSnapshot(s *domain.EvalSnapshot) *domain.EvalSnapshot {
	if s == nil {
		return nil
	}
	out := &domain.EvalSnapshot{
		AsOfSeq:              s.AsOfSeq,
		Mentions:             cloneMentionResolution(s.Mentions),
		RuleHitCounts:        maps.Clone(s.RuleHitCounts),
		SafeFactKeys:         maps.Clone(s.SafeFactKeys),
		UnsafeRootsByFactKey: cloneSnapshotStringSliceMap(s.UnsafeRootsByFactKey),
	}
	if s.Facts != nil {
		out.Facts = make(map[string]domain.GroundedFact, len(s.Facts))
		for key, fact := range s.Facts {
			out.Facts[key] = cloneGroundedFact(fact)
		}
	}
	if s.OrderedFacts != nil {
		out.OrderedFacts = make([]domain.GroundedFact, len(s.OrderedFacts))
		for i, fact := range s.OrderedFacts {
			out.OrderedFacts[i] = cloneGroundedFact(fact)
		}
	}
	return out
}

func cloneGroundedFact(fact domain.GroundedFact) domain.GroundedFact {
	fact.Args = slices.Clone(fact.Args)
	fact.SupportingRootObsIDs = slices.Clone(fact.SupportingRootObsIDs)
	fact.RefutingRootObsIDs = slices.Clone(fact.RefutingRootObsIDs)
	fact.TriggeredRuleIDs = slices.Clone(fact.TriggeredRuleIDs)
	return fact
}

func cloneMentionResolution(m domain.MentionResolution) domain.MentionResolution {
	out := domain.MentionResolution{
		CanonicalByMention: maps.Clone(m.CanonicalByMention),
		ClusterMembers:     cloneSnapshotStringSliceMap(m.ClusterMembers),
		PossiblySamePairs:  slices.Clone(m.PossiblySamePairs),
	}
	if m.Conflicts != nil {
		out.Conflicts = make([]domain.ConflictCluster, len(m.Conflicts))
		for i, cluster := range m.Conflicts {
			out.Conflicts[i] = domain.ConflictCluster{
				Members:         slices.Clone(cluster.Members),
				ViolatedLinkIDs: slices.Clone(cluster.ViolatedLinkIDs),
			}
		}
	}
	return out
}

func cloneSnapshotStringSliceMap(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for key, values := range in {
		out[key] = slices.Clone(values)
	}
	return out
}

// AncestorOntologyDigest returns a deterministic digest of the ancestor
// ontology layers used by an evaluation. Empty layers yield an empty digest.
func AncestorOntologyDigest(layers []domain.OntologyLayer) string {
	if len(layers) == 0 {
		return ""
	}
	raw, err := json.Marshal(layers)
	if err != nil {
		return "marshal-error"
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

type SpaceDomain struct {
	State domain.SpaceState `json:"state"`
	// EvalSnapCache is transient and deliberately omitted from persisted JSON.
	EvalSnapCache *EvalSnapCache `json:"-"`
	// LastEvents carries the freshly decided events into the outgoing outbox
	// transformer during the same SaveAtomic turn and is persisted on the
	// same top-level field as Slice 038 so rollback readers stay compatible.
	LastEvents []domain.CognitiveEvent `json:"last_events,omitempty"`
	// QueryIndex caches the derived entity lookup index for readers that hold
	// an immutable decoded domain between mutations. It is never persisted.
	QueryIndex *domain.QueryIndex `json:"-"`
	// ObservationMetadata and ClaimMetadata persist explicit bitemporal
	// metadata keyed by observation/claim ID across restarts.
	ObservationMetadata map[string]BitemporalMetadata `json:"observation_metadata,omitempty"`
	ClaimMetadata       map[string]BitemporalMetadata `json:"claim_metadata,omitempty"`
	// SchemaSubjectIndex maps a subject entity ID to the active schema
	// dependency claim IDs (instance_of/subtype_of/process_bind) whose first
	// argument is that subject. It is derived from the ledger and persisted so
	// bounded schema reads never need a full-ledger scan or reverse lookup.
	SchemaSubjectIndex map[string][]string `json:"schema_subject_index,omitempty"`
	// SchemaMentionLinkIndex maps a mention ID to the mention-link IDs touching
	// it. It keeps cut-aware canonicalization bounded to the requested cluster.
	SchemaMentionLinkIndex map[string][]string `json:"schema_mention_link_index,omitempty"`
	// SchemaTombstoneIndex maps a tombstone target key to the tombstone IDs
	// targeting it. It keeps cut-aware activity checks off unrelated tombstones.
	SchemaTombstoneIndex map[string][]string `json:"schema_tombstone_index,omitempty"`
	// SchemaIndexVersion marks prepared derived schema indexes so legacy
	// persisted state is prepared once during decode, never during a page read.
	SchemaIndexVersion int `json:"schema_index_version,omitempty"`
	// AncestorOntologies preserves the ancestor ontology snapshot used by the
	// ordinary write path so timed claim ingestion validates the same effective
	// ontology as an ordinary actor write.
	AncestorOntologies []domain.OntologyLayer `json:"ancestor_ontologies,omitempty"`
	// SpawnReservations persists durable process-spawn intents keyed by
	// deterministic operation_id across actor deactivation and crashes.
	SpawnReservations map[string]SpawnReservation `json:"spawn_reservations,omitempty"`
	// ActiveSpawnByBusinessKey maps encoded (stable_space_id, process_def_id,
	// normalized_business_key) to the single active or pending operation_id.
	ActiveSpawnByBusinessKey map[string]string `json:"active_spawn_by_business_key,omitempty"`
	// SpawnReceipts maps encoded (process_def_id, spawn_rule_id, trigger_event_id)
	// to its idempotent trigger receipt, surviving instance termination.
	SpawnReceipts map[string]SpawnTriggerReceipt `json:"spawn_receipts,omitempty"`
	// ObservationAppendReceipts maps a caller/space-scoped idempotency key to
	// the committed or queued result of a dedicated observation append.
	ObservationAppendReceipts map[string]ObservationAppendReceipt `json:"observation_append_receipts,omitempty"`
}

// ObservationAppendReceipt records the normalized batch digest and durable
// result for one dedicated observation append request.
type ObservationAppendReceipt struct {
	IdempotencyKey string                   `json:"idempotency_key"`
	Principal      protocol.CallerPrincipal `json:"principal"`
	BatchDigest    string                   `json:"batch_digest"`
	Result         domain.ApplyResult       `json:"result"`
}

func (d *SpaceDomain) RebuildSchemaIndexes() {
	d.SchemaSubjectIndex = buildSchemaSubjectIndex(d.State)
	d.SchemaMentionLinkIndex = buildSchemaMentionLinkIndex(d.State.Ledger)
	d.SchemaTombstoneIndex = buildSchemaTombstoneIndex(d.State.Ledger)
	d.SchemaIndexVersion = schemaIndexVersion
}

// EnsureSchemaIndexes prepares legacy persisted state before it serves a page.
// Prepared state (SchemaIndexVersion == schemaIndexVersion) is never rebuilt.
func (d *SpaceDomain) EnsureSchemaIndexes() {
	if d.SchemaIndexVersion < schemaIndexVersion {
		d.RebuildSchemaIndexes()
	}
}

func buildSchemaSubjectIndex(state domain.SpaceState) map[string][]string {
	index := make(map[string][]string)
	claimIDs := make([]string, 0, len(state.Ledger.Claims))
	for claimID := range state.Ledger.Claims {
		claimIDs = append(claimIDs, claimID)
	}
	slices.SortFunc(claimIDs, func(a, b string) int {
		ca, cb := state.Ledger.Claims[a], state.Ledger.Claims[b]
		if ca.Seq < cb.Seq {
			return -1
		}
		if ca.Seq > cb.Seq {
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, claimID := range claimIDs {
		claim := state.Ledger.Claims[claimID]
		if !isSchemaDependencyPredicate(claim.Predicate) {
			continue
		}
		if len(claim.ArgMentionIDs) == 0 || slices.Contains(claim.ScalarArgIndexes, 0) {
			continue
		}
		subject := strings.TrimSpace(claim.ArgMentionIDs[0])
		if subject == "" {
			continue
		}
		index[subject] = append(index[subject], claimID)
	}
	return index
}

func buildSchemaMentionLinkIndex(ledger domain.SpaceLedger) map[string][]string {
	index := make(map[string][]string)
	for _, linkID := range slices.Sorted(maps.Keys(ledger.MentionLinks)) {
		link := ledger.MentionLinks[linkID]
		if link.LeftMentionID != "" {
			index[link.LeftMentionID] = append(index[link.LeftMentionID], linkID)
		}
		if link.RightMentionID != "" && link.RightMentionID != link.LeftMentionID {
			index[link.RightMentionID] = append(index[link.RightMentionID], linkID)
		}
	}
	return index
}

func buildSchemaTombstoneIndex(ledger domain.SpaceLedger) map[string][]string {
	index := make(map[string][]string)
	for _, id := range slices.Sorted(maps.Keys(ledger.Tombstones)) {
		tombstone := ledger.Tombstones[id]
		key := SchemaTombstoneTargetKey(tombstone.TargetKind, tombstone.TargetID)
		index[key] = append(index[key], id)
	}
	return index
}

func isSchemaDependencyPredicate(predicate string) bool {
	switch predicate {
	case "instance_of", "subtype_of", "process_bind":
		return true
	default:
		return false
	}
}

func (d SpaceDomain) Clone() SpaceDomain {
	out := SpaceDomain{
		State:                     d.State.Clone(),
		EvalSnapCache:             d.EvalSnapCache.Clone(),
		QueryIndex:                domain.CloneQueryIndex(d.QueryIndex),
		ObservationMetadata:       cloneMetadataMap(d.ObservationMetadata),
		ClaimMetadata:             cloneMetadataMap(d.ClaimMetadata),
		SchemaSubjectIndex:        cloneStringSliceMap(d.SchemaSubjectIndex),
		SchemaMentionLinkIndex:    cloneStringSliceMap(d.SchemaMentionLinkIndex),
		SchemaTombstoneIndex:      cloneStringSliceMap(d.SchemaTombstoneIndex),
		SchemaIndexVersion:        d.SchemaIndexVersion,
		AncestorOntologies:        CloneOntologyLayers(d.AncestorOntologies),
		SpawnReservations:         cloneSpawnReservationMap(d.SpawnReservations),
		ActiveSpawnByBusinessKey:  cloneStringMap(d.ActiveSpawnByBusinessKey),
		SpawnReceipts:             cloneSpawnReceiptMap(d.SpawnReceipts),
		ObservationAppendReceipts: cloneObservationAppendReceiptMap(d.ObservationAppendReceipts),
	}
	if len(d.LastEvents) > 0 {
		out.LastEvents = make([]domain.CognitiveEvent, len(d.LastEvents))
		for i, event := range d.LastEvents {
			out.LastEvents[i] = cloneCognitiveEvent(event)
		}
	}
	if out.SchemaIndexVersion < schemaIndexVersion {
		out.RebuildSchemaIndexes()
	}
	return out
}

func cloneObservationAppendReceiptMap(in map[string]ObservationAppendReceipt) map[string]ObservationAppendReceipt {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]ObservationAppendReceipt, len(in))
	for key, receipt := range in {
		out[key] = receipt
	}
	return out
}

func cloneCognitiveEvent(event domain.CognitiveEvent) domain.CognitiveEvent {
	event.RootObsIDs = slices.Clone(event.RootObsIDs)
	return event
}

// UnmarshalJSON keeps the persisted domain on the same JSON state envelope as
// Slice 038 so a rollback binary can still read surviving v2 state. Legacy
// derived adjacency may contain retired v1 projection edges, so it is dropped
// and rebuilt lazily from the surviving ledger.
func (d *SpaceDomain) UnmarshalJSON(data []byte) error {
	type alias SpaceDomain
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	decoded.State.Adjacency = domain.AdjacencyIndex{}
	out := SpaceDomain(decoded)
	if out.SchemaIndexVersion < schemaIndexVersion {
		out.RebuildSchemaIndexes()
	}
	*d = out
	return nil
}

// IngestObservationReq is the Wave A observation ingestion DTO with explicit
// effective-time interval and known-at metadata.
type IngestObservationReq struct {
	SpacePath          string                    `json:"space_path,omitempty"`
	Observation        domain.Observation        `json:"observation"`
	EffectiveInterval  *domain.EffectiveInterval `json:"effective_interval,omitempty"`
	KnownAt            *time.Time                `json:"known_at,omitempty"`
	AncestorOntologies []domain.OntologyLayer    `json:"ancestor_ontologies,omitempty"`
	Catalog            *domain.CatalogState      `json:"catalog,omitempty"`
}

// IngestClaimReq is the Wave A claim ingestion DTO with explicit effective-time
// interval and known-at metadata.
type IngestClaimReq struct {
	SpacePath          string                    `json:"space_path,omitempty"`
	Claim              domain.Claim              `json:"claim"`
	EffectiveInterval  *domain.EffectiveInterval `json:"effective_interval,omitempty"`
	KnownAt            *time.Time                `json:"known_at,omitempty"`
	AncestorOntologies []domain.OntologyLayer    `json:"ancestor_ontologies,omitempty"`
	Catalog            *domain.CatalogState      `json:"catalog,omitempty"`
}

type ObservationIngestReq = IngestObservationReq
type ClaimIngestReq = IngestClaimReq

// QuerySchemaDepsReq requests bounded schema dependency rows for target entity
// ids (instance_of, subtype_of, and process_bind only).
//
// AsOfSeq optionally selects a historical sequence cut that the SpaceActor must
// apply before the bounded read. A nil pointer means the current state, while an
// explicit value (including 0) selects that exact cut. When Cursor is non-empty
// the request must repeat the same AsOfSeq that produced the cursor; the
// SpaceActor must reject a continuation whose cut differs from the cursor's
// bound cut once the behavior lands.
type QuerySchemaDepsReq struct {
	EntityIDs []string `json:"entity_ids"`
	Limit     int      `json:"limit,omitempty"`
	Cursor    string   `json:"cursor,omitempty"`
	AsOfSeq   *uint64  `json:"as_of_seq,omitempty"`
}

// AsOfSequence returns the selected historical cut and whether one was supplied.
// A nil AsOfSeq reports (0, false), meaning the current state.
func (r QuerySchemaDepsReq) AsOfSequence() (uint64, bool) {
	if r.AsOfSeq == nil {
		return 0, false
	}
	return *r.AsOfSeq, true
}

type QuerySchemaDepsResp struct {
	Facts      []domain.SignedFactRecord `json:"facts"`
	NextCursor string                    `json:"next_cursor,omitempty"`
	Truncated  bool                      `json:"truncated,omitempty"`
	RowsRead   int                       `json:"rows_read"`
	// AsOfSeq echoes the bound historical cut served by this page; nil means
	// the response reflects the current state.
	AsOfSeq *uint64 `json:"as_of_seq,omitempty"`
}

// AsOfSequence returns the bound historical cut and whether one was served.
func (r QuerySchemaDepsResp) AsOfSequence() (uint64, bool) {
	if r.AsOfSeq == nil {
		return 0, false
	}
	return *r.AsOfSeq, true
}

// spaceBitemporalLogic is the pure-logic extension surface for Slice 058
// bitemporal ingestion and bounded schema dependency queries.
type spaceBitemporalLogic interface {
	IngestObservation(SpaceCtrl, SpaceDomain, IngestObservationReq) (SpaceDomain, error)
	IngestClaim(SpaceCtrl, SpaceDomain, IngestClaimReq) (SpaceDomain, error)
	QuerySchemaDependencies(SpaceCtrl, SpaceDomain, QuerySchemaDepsReq) (*QuerySchemaDepsResp, error)
}

type spaceObservationAppendLogic interface {
	DecideAppendObservations(
		SpaceCtrl,
		SpaceDomain,
		AppendObservationsReq,
	) (SpaceDomain, MutOutcome, *ApplyMutationResp, bool, error)
}

// AppendObservationsReq is the dedicated observation-append request. The
// idempotency key is scoped to the owning space and verified caller.
type AppendObservationsReq struct {
	SpacePath          string                   `json:"space_path"`
	Catalog            domain.CatalogState      `json:"catalog"`
	AncestorOntologies []domain.OntologyLayer   `json:"ancestor_ontologies,omitempty"`
	Principal          protocol.CallerPrincipal `json:"principal"`
	WriteDiffMaxFacts  int                      `json:"write_diff_max_facts,omitempty"`
	Summary            string                   `json:"summary"`
	Mutation           domain.WriteMutation     `json:"mutation"`
	IdempotencyKey     string                   `json:"idempotency_key"`
}

type IngestObservationResp struct {
	Accepted bool   `json:"accepted"`
	Seq      uint64 `json:"seq,omitempty"`
}

type IngestClaimResp struct {
	Accepted bool   `json:"accepted"`
	Seq      uint64 `json:"seq,omitempty"`
}

func normalizedActorSpacePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: space actor id is required", domain.ErrInvalidInput)
	}
	normalized, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return "", err
	}
	return normalized, nil
}

func resolveActorIngestPath(owner, kind, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return owner, nil
	}
	normalized, err := domain.NormalizeSpacePath(trimmed)
	if err != nil {
		return "", err
	}
	if normalized != owner {
		return "", fmt.Errorf("%w: %s space %q does not match owning space %q", domain.ErrInvalidInput, kind, normalized, owner)
	}
	return normalized, nil
}

func enforceIngestWriteGate(catalog *domain.CatalogState, principal protocol.CallerPrincipal, owner string) error {
	if catalog == nil {
		return principal.Validate()
	}
	decision, err := domain.EvaluateV2WriteGate(*catalog, principal, owner)
	if err != nil {
		return err
	}
	switch decision.Outcome {
	case domain.WriteGateDirect:
		return nil
	case domain.WriteGateReject:
		if decision.AgentMode == domain.AgentModeReadOnly {
			return fmt.Errorf("%w: %s", domain.ErrAgentModeReadOnly, decision.Reason)
		}
		return fmt.Errorf("%w: %s", domain.ErrPermissionDenied, decision.Reason)
	case domain.WriteGatePending:
		return fmt.Errorf("%w: write requires review approval", domain.ErrPermissionDenied)
	default:
		return fmt.Errorf("%w: unknown write gate outcome %q", domain.ErrPermissionDenied, decision.Outcome)
	}
}

func (a *SpaceActor) IngestObservation(ctx context.Context, req IngestObservationReq) (*IngestObservationResp, error) {
	owner, err := normalizedActorSpacePath(a.ID())
	if err != nil {
		return nil, err
	}
	if req.SpacePath, err = resolveActorIngestPath(owner, "request", req.SpacePath); err != nil {
		return nil, err
	}
	if req.Observation.SpacePath, err = resolveActorIngestPath(owner, "observation", req.Observation.SpacePath); err != nil {
		return nil, err
	}
	if err := enforceIngestWriteGate(req.Catalog, req.Observation.Author, owner); err != nil {
		return nil, err
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(spaceBitemporalLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support bitemporal ingestion")
	}
	nextDom, err := logic.IngestObservation(env.Control, domCopy, req)
	if err != nil {
		discardActorEvalCache(ctx, sm)
		a.turnMu.Unlock()
		return nil, err
	}
	workEnv := env
	workEnv.Domain = nextDom
	if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "IngestObservation", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
		a.turnMu.Unlock()
		return nil, err
	}
	a.turnMu.Unlock()
	if err := a.flushOutbox(ctx, sm); err != nil {
		return nil, err
	}
	seq := nextDom.State.Ledger.Observations[req.Observation.ID].Seq
	return &IngestObservationResp{Accepted: true, Seq: seq}, nil
}

func (a *SpaceActor) IngestClaim(ctx context.Context, req IngestClaimReq) (*IngestClaimResp, error) {
	owner, err := normalizedActorSpacePath(a.ID())
	if err != nil {
		return nil, err
	}
	if req.SpacePath, err = resolveActorIngestPath(owner, "request", req.SpacePath); err != nil {
		return nil, err
	}
	if err := enforceIngestWriteGate(req.Catalog, req.Claim.Author, owner); err != nil {
		return nil, err
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(spaceBitemporalLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support bitemporal claim ingestion")
	}
	nextDom, err := logic.IngestClaim(env.Control, domCopy, req)
	if err != nil {
		discardActorEvalCache(ctx, sm)
		a.turnMu.Unlock()
		return nil, err
	}
	workEnv := env
	workEnv.Domain = nextDom
	if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "IngestClaim", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
		a.turnMu.Unlock()
		return nil, err
	}
	a.turnMu.Unlock()
	if err := a.flushOutbox(ctx, sm); err != nil {
		return nil, err
	}
	seq := nextDom.State.Ledger.Claims[req.Claim.ID].Seq
	return &IngestClaimResp{Accepted: true, Seq: seq}, nil
}

// AppendObservations is the dedicated observation append path. It persists an
// idempotency receipt in the same actor turn as the committed revision or
// queued review item, and replays that receipt without staging new outbox work.
func (a *SpaceActor) AppendObservations(ctx context.Context, req AppendObservationsReq) (*ApplyMutationResp, error) {
	owner, err := normalizedActorSpacePath(a.ID())
	if err != nil {
		return nil, err
	}
	if req.SpacePath, err = resolveActorIngestPath(owner, "request", req.SpacePath); err != nil {
		return nil, err
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(spaceObservationAppendLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support dedicated observation append")
	}
	nextDom, outcome, resp, replayed, err := logic.DecideAppendObservations(env.Control, domCopy, req)
	if err != nil {
		discardActorEvalCache(ctx, sm)
		a.turnMu.Unlock()
		return nil, err
	}
	if outcome == MutRejected {
		a.turnMu.Unlock()
		return resp, nil
	}
	if replayed {
		a.turnMu.Unlock()
		if err := a.flushOutbox(ctx, sm); err != nil {
			return nil, err
		}
		return resp, nil
	}

	nextCtrl := cloneSpaceCtrl(env.Control)
	workEnv := env
	workEnv.Domain = nextDom
	switch outcome {
	case MutCommitted:
		nextCtrl.RevisionEpoch++
		workEnv.Control = nextCtrl
		if err := a.rt.StageOutbox(&workEnv, a.ID(), protocol.HandoffBoundary("SPACE_TO_JOURNAL"), "EventJournalActor", "global", "AppendBatch", map[string]any{"rev_epoch": nextCtrl.RevisionEpoch}); err != nil {
			a.turnMu.Unlock()
			return nil, err
		}
		if err := a.rt.StageOutbox(&workEnv, a.ID(), protocol.HandoffBoundary("SPACE_TO_CATALOG"), "SpaceCatalogActor", "global", "SyncFootprint", map[string]any{"rev_epoch": nextCtrl.RevisionEpoch}); err != nil {
			a.turnMu.Unlock()
			return nil, err
		}
	case MutQueuedForReview:
		workEnv.Control = nextCtrl
		if err := a.rt.StageOutbox(&workEnv, a.ID(), protocol.HandoffBoundary("SPACE_TO_JOURNAL"), "EventJournalActor", "global", "AppendBatch", map[string]any{"pending": "true"}); err != nil {
			a.turnMu.Unlock()
			return nil, err
		}
	default:
		a.turnMu.Unlock()
		return nil, fmt.Errorf("%w: %v", actorrt.ErrUndeclaredOutcome, outcome)
	}
	if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "AppendObservations", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
		a.turnMu.Unlock()
		return nil, err
	}
	a.turnMu.Unlock()
	if err := a.flushOutbox(ctx, sm); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetObservationReq requests one persisted observation from a SpaceActor.
type GetObservationReq struct {
	ObservationID string `json:"observation_id"`
}

// GetObservationResp reports whether the observation exists in the space ledger.
type GetObservationResp struct {
	Found       bool                `json:"found"`
	Observation *domain.Observation `json:"observation,omitempty"`
}

// GetObservation looks up one persisted observation by ID without returning the
// full RAW_STATE payload over the actor boundary.
func (a *SpaceActor) GetObservation(ctx context.Context, req GetObservationReq) (*GetObservationResp, error) {
	observationID := strings.TrimSpace(req.ObservationID)
	if observationID == "" {
		return nil, fmt.Errorf("%w: observation id is required", domain.ErrInvalidInput)
	}
	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	a.turnMu.Unlock()
	if err != nil {
		return nil, err
	}
	obs, ok := env.Domain.State.Ledger.Observations[observationID]
	if !ok {
		return &GetObservationResp{Found: false}, nil
	}
	obs.CitesObsIDs = slices.Clone(obs.CitesObsIDs)
	obs.Timestamps = slices.Clone(obs.Timestamps)
	return &GetObservationResp{Found: true, Observation: &obs}, nil
}

func (a *SpaceActor) QuerySchemaDependencies(ctx context.Context, req QuerySchemaDepsReq) (*QuerySchemaDepsResp, error) {
	a.turnMu.Lock()
	sm := a.GetStateManager()
	view, err := a.ensureSchemaQueryViewLocked(ctx, sm)
	a.turnMu.Unlock()
	if err != nil {
		return nil, err
	}
	logic, ok := a.logic.(spaceBitemporalLogic)
	if !ok {
		return nil, fmt.Errorf("space actor logic does not support schema dependency queries")
	}
	return logic.QuerySchemaDependencies(view.ctrl, view.dom, req)
}

func (a *SpaceActor) ensureSchemaQueryViewLocked(
	ctx context.Context,
	sm actor.StateManagerContext,
) (*spaceQueryView, error) {
	cache := spaceQueryCacheFor(a)
	if view := cache.get(); view != nil {
		return view, nil
	}
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain)
	if err != nil {
		return nil, err
	}
	dom := env.Domain
	dom.EnsureSchemaIndexes()
	view := &spaceQueryView{
		ctrl: env.Control,
		dom: SpaceDomain{
			State:                  dom.State,
			SchemaSubjectIndex:     dom.SchemaSubjectIndex,
			SchemaMentionLinkIndex: dom.SchemaMentionLinkIndex,
			SchemaTombstoneIndex:   dom.SchemaTombstoneIndex,
			SchemaIndexVersion:     dom.SchemaIndexVersion,
		},
	}
	cache.set(view)
	return view, nil
}

var (
	// ErrSpawnReservationNotFound reports an unknown spawn reservation operation_id.
	ErrSpawnReservationNotFound = errors.New("space: spawn reservation not found")
	// ErrInvalidSpawnTransition reports an illegal lifecycle transition on a spawn reservation.
	ErrInvalidSpawnTransition = errors.New("space: invalid spawn reservation state transition")
)

// SpawnReservationStatus represents the lifecycle state of a durable process-spawn intent.
type SpawnReservationStatus string

const (
	// SpawnStatusPendingActivation marks a reserved instance that is visible to
	// same-key deduplication but hidden from external active-instance queries.
	SpawnStatusPendingActivation SpawnReservationStatus = "PENDING_ACTIVATION"
	// SpawnStatusActive marks an activated instance visible to external queries.
	SpawnStatusActive SpawnReservationStatus = "ACTIVE"
	// SpawnStatusTerminated marks a completed/terminated instance whose business
	// key slot has been freed while its trigger receipt remains permanently.
	SpawnStatusTerminated SpawnReservationStatus = "TERMINATED"
	// SpawnStatusReleased marks a pre-activation reservation rolled back after failure.
	SpawnStatusReleased SpawnReservationStatus = "RELEASED"
)

// SpawnReserveOutcome classifies the atomic result of ReserveProcessSpawn.
type SpawnReserveOutcome string

const (
	// SpawnReserveReserved indicates a new PENDING_ACTIVATION reservation was persisted.
	SpawnReserveReserved SpawnReserveOutcome = "RESERVED"
	// SpawnReserveReusedActive indicates a different event matched an existing
	// PENDING_ACTIVATION or ACTIVE reservation on the same business key.
	SpawnReserveReusedActive SpawnReserveOutcome = "REUSED_ACTIVE"
	// SpawnReserveReceiptHit indicates an idempotent replay of a previously
	// recorded (process_def_id, spawn_rule_id, trigger_event_id) receipt.
	SpawnReserveReceiptHit SpawnReserveOutcome = "RECEIPT_HIT"
)

// SpawnReservation persists a durable process-spawn intent inside SpaceActor.
type SpawnReservation struct {
	OperationID           string                    `json:"operation_id"`
	ReservedInstanceID    string                    `json:"reserved_instance_id"`
	StableSpaceID         string                    `json:"stable_space_id"`
	ProcessDefID          string                    `json:"process_def_id"`
	ProcessDefVersion     uint64                    `json:"process_def_version,omitempty"`
	SpawnRuleID           string                    `json:"spawn_rule_id"`
	TriggerEventID        string                    `json:"trigger_event_id"`
	NormalizedBusinessKey string                    `json:"normalized_business_key"`
	ManifestDigest        string                    `json:"manifest_digest"`
	InitStateID           string                    `json:"init_state_id,omitempty"`
	SupportingRootObsIDs  []string                  `json:"supporting_root_obs_ids,omitempty"`
	RoleBindings          []domain.SpawnRoleBinding `json:"role_bindings,omitempty"`
	Status                SpawnReservationStatus    `json:"status"`
	ReservedSeq           uint64                    `json:"reserved_seq"`
	ActivatedSeq          uint64                    `json:"activated_seq,omitempty"`
	TerminatedSeq         uint64                    `json:"terminated_seq,omitempty"`
	ReleasedSeq           uint64                    `json:"released_seq,omitempty"`
	TerminalStateID       string                    `json:"terminal_state_id,omitempty"`
	ReleaseReason         string                    `json:"release_reason,omitempty"`
}

func (r SpawnReservation) Clone() SpawnReservation {
	out := r
	out.SupportingRootObsIDs = slices.Clone(r.SupportingRootObsIDs)
	out.RoleBindings = slices.Clone(r.RoleBindings)
	for i := range out.RoleBindings {
		out.RoleBindings[i].SupportingRootObsIDs = slices.Clone(out.RoleBindings[i].SupportingRootObsIDs)
	}
	return out
}

// SpawnTriggerReceipt records an idempotent trigger receipt for
// (process_def_id, spawn_rule_id, trigger_event_id).
type SpawnTriggerReceipt struct {
	StableSpaceID         string `json:"stable_space_id"`
	ProcessDefID          string `json:"process_def_id"`
	SpawnRuleID           string `json:"spawn_rule_id"`
	TriggerEventID        string `json:"trigger_event_id"`
	NormalizedBusinessKey string `json:"normalized_business_key"`
	OperationID           string `json:"operation_id"`
	ReservedInstanceID    string `json:"reserved_instance_id"`
	ReusedExisting        bool   `json:"reused_existing,omitempty"`
	RecordedSeq           uint64 `json:"recorded_seq"`
}

func (r SpawnTriggerReceipt) Clone() SpawnTriggerReceipt {
	return r
}

func cloneSpawnReservationMap(in map[string]SpawnReservation) map[string]SpawnReservation {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]SpawnReservation, len(in))
	for k, v := range in {
		out[k] = v.Clone()
	}
	return out
}

func cloneSpawnReceiptMap(in map[string]SpawnTriggerReceipt) map[string]SpawnTriggerReceipt {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]SpawnTriggerReceipt, len(in))
	for k, v := range in {
		out[k] = v.Clone()
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

type ReserveProcessSpawnReq struct {
	StableSpaceID         string                    `json:"stable_space_id,omitempty"`
	ProcessDefID          string                    `json:"process_def_id"`
	ProcessDefVersion     uint64                    `json:"process_def_version,omitempty"`
	SpawnRuleID           string                    `json:"spawn_rule_id"`
	TriggerEventID        string                    `json:"trigger_event_id"`
	NormalizedBusinessKey string                    `json:"normalized_business_key"`
	ManifestDigest        string                    `json:"manifest_digest"`
	InitStateID           string                    `json:"init_state_id,omitempty"`
	ReservedInstanceID    string                    `json:"reserved_instance_id,omitempty"`
	SupportingRootObsIDs  []string                  `json:"supporting_root_obs_ids,omitempty"`
	RoleBindings          []domain.SpawnRoleBinding `json:"role_bindings,omitempty"`
}

type ReserveProcessSpawnResp struct {
	Outcome            SpawnReserveOutcome    `json:"outcome"`
	Created            bool                   `json:"created"`
	Reused             bool                   `json:"reused"`
	OperationID        string                 `json:"operation_id"`
	ReservedInstanceID string                 `json:"reserved_instance_id"`
	Status             SpawnReservationStatus `json:"status"`
	Reservation        SpawnReservation       `json:"reservation"`
}

type MarkProcessSpawnActivatedReq struct {
	StableSpaceID      string `json:"stable_space_id,omitempty"`
	OperationID        string `json:"operation_id"`
	ReservedInstanceID string `json:"reserved_instance_id,omitempty"`
}

type MarkProcessSpawnActivatedResp struct {
	Activated          bool                   `json:"activated"`
	AlreadyActive      bool                   `json:"already_active,omitempty"`
	OperationID        string                 `json:"operation_id"`
	ReservedInstanceID string                 `json:"reserved_instance_id"`
	Status             SpawnReservationStatus `json:"status"`
	Reservation        SpawnReservation       `json:"reservation"`
}

type ReleaseFailedSpawnReservationReq struct {
	StableSpaceID      string `json:"stable_space_id,omitempty"`
	OperationID        string `json:"operation_id"`
	ReservedInstanceID string `json:"reserved_instance_id,omitempty"`
	Reason             string `json:"reason,omitempty"`
}

type ReleaseFailedSpawnReservationResp struct {
	Released           bool                   `json:"released"`
	AlreadyReleased    bool                   `json:"already_released,omitempty"`
	OperationID        string                 `json:"operation_id"`
	ReservedInstanceID string                 `json:"reserved_instance_id"`
	Status             SpawnReservationStatus `json:"status"`
	Reservation        SpawnReservation       `json:"reservation"`
}

type MarkProcessSpawnTerminatedReq struct {
	StableSpaceID      string `json:"stable_space_id,omitempty"`
	OperationID        string `json:"operation_id,omitempty"`
	ReservedInstanceID string `json:"reserved_instance_id,omitempty"`
	TerminalStateID    string `json:"terminal_state_id,omitempty"`
}

type MarkProcessSpawnTerminatedResp struct {
	Terminated         bool                   `json:"terminated"`
	AlreadyTerminated  bool                   `json:"already_terminated,omitempty"`
	OperationID        string                 `json:"operation_id"`
	ReservedInstanceID string                 `json:"reserved_instance_id"`
	Status             SpawnReservationStatus `json:"status"`
	Reservation        SpawnReservation       `json:"reservation"`
}

type ListProcessSpawnsReq struct {
	StableSpaceID         string `json:"stable_space_id,omitempty"`
	ProcessDefID          string `json:"process_def_id,omitempty"`
	NormalizedBusinessKey string `json:"normalized_business_key,omitempty"`
}

type ListProcessSpawnsResp struct {
	Spawns []SpawnReservation `json:"spawns"`
}

// SpaceSpawnReservationLogic is the pure-logic extension surface for Slice 078
// process-spawn business-key reservation and idempotent event receipts.
type SpaceSpawnReservationLogic interface {
	ReserveProcessSpawn(SpaceCtrl, SpaceDomain, ReserveProcessSpawnReq) (SpaceDomain, *ReserveProcessSpawnResp, error)
	MarkProcessSpawnActivated(SpaceCtrl, SpaceDomain, MarkProcessSpawnActivatedReq) (SpaceDomain, *MarkProcessSpawnActivatedResp, error)
	ReleaseFailedSpawnReservation(SpaceCtrl, SpaceDomain, ReleaseFailedSpawnReservationReq) (SpaceDomain, *ReleaseFailedSpawnReservationResp, error)
	MarkProcessSpawnTerminated(SpaceCtrl, SpaceDomain, MarkProcessSpawnTerminatedReq) (SpaceDomain, *MarkProcessSpawnTerminatedResp, error)
	ListActiveProcessSpawns(SpaceCtrl, SpaceDomain, ListProcessSpawnsReq) (*ListProcessSpawnsResp, error)
	ListPendingProcessSpawns(SpaceCtrl, SpaceDomain, ListProcessSpawnsReq) (*ListProcessSpawnsResp, error)
}

func resolveActorSpawnSpaceID(actorID, reqSpaceID string) (string, error) {
	owner := strings.TrimSpace(actorID)
	if owner == "" {
		return "", fmt.Errorf("%w: space actor id is required", domain.ErrInvalidInput)
	}
	if strings.HasPrefix(owner, "/") {
		norm, err := domain.NormalizeSpacePath(owner)
		if err != nil {
			return "", err
		}
		owner = norm
	}
	trimmed := strings.TrimSpace(reqSpaceID)
	if trimmed == "" {
		return owner, nil
	}
	if strings.HasPrefix(trimmed, "/") {
		norm, err := domain.NormalizeSpacePath(trimmed)
		if err != nil {
			return "", err
		}
		trimmed = norm
	}
	if trimmed != owner {
		return "", fmt.Errorf("%w: stable_space_id %q does not match owning space %q", domain.ErrInvalidInput, trimmed, owner)
	}
	return owner, nil
}

func (a *SpaceActor) ReserveProcessSpawn(ctx context.Context, req ReserveProcessSpawnReq) (*ReserveProcessSpawnResp, error) {
	spaceID, err := resolveActorSpawnSpaceID(a.ID(), req.StableSpaceID)
	if err != nil {
		return nil, err
	}
	req.StableSpaceID = spaceID

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	nextDom, resp, err := logic.ReserveProcessSpawn(env.Control, domCopy, req)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	if resp.Outcome != SpawnReserveReceiptHit {
		workEnv := env
		workEnv.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "ReserveProcessSpawn", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			a.turnMu.Unlock()
			return nil, err
		}
	}
	a.turnMu.Unlock()
	return resp, nil
}

func (a *SpaceActor) MarkProcessSpawnActivated(ctx context.Context, req MarkProcessSpawnActivatedReq) (*MarkProcessSpawnActivatedResp, error) {
	if req.StableSpaceID != "" {
		spaceID, err := resolveActorSpawnSpaceID(a.ID(), req.StableSpaceID)
		if err != nil {
			return nil, err
		}
		req.StableSpaceID = spaceID
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	nextDom, resp, err := logic.MarkProcessSpawnActivated(env.Control, domCopy, req)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	if !resp.AlreadyActive {
		workEnv := env
		workEnv.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "MarkProcessSpawnActivated", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			a.turnMu.Unlock()
			return nil, err
		}
	}
	a.turnMu.Unlock()
	return resp, nil
}

func (a *SpaceActor) ReleaseFailedSpawnReservation(ctx context.Context, req ReleaseFailedSpawnReservationReq) (*ReleaseFailedSpawnReservationResp, error) {
	if req.StableSpaceID != "" {
		spaceID, err := resolveActorSpawnSpaceID(a.ID(), req.StableSpaceID)
		if err != nil {
			return nil, err
		}
		req.StableSpaceID = spaceID
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	nextDom, resp, err := logic.ReleaseFailedSpawnReservation(env.Control, domCopy, req)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	if !resp.AlreadyReleased {
		workEnv := env
		workEnv.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "ReleaseFailedSpawnReservation", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			a.turnMu.Unlock()
			return nil, err
		}
	}
	a.turnMu.Unlock()
	return resp, nil
}

func (a *SpaceActor) MarkProcessSpawnTerminated(ctx context.Context, req MarkProcessSpawnTerminatedReq) (*MarkProcessSpawnTerminatedResp, error) {
	if req.StableSpaceID != "" {
		spaceID, err := resolveActorSpawnSpaceID(a.ID(), req.StableSpaceID)
		if err != nil {
			return nil, err
		}
		req.StableSpaceID = spaceID
	}

	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	domCopy, err := actorrt.CloneDomain(env.Domain)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		a.turnMu.Unlock()
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	nextDom, resp, err := logic.MarkProcessSpawnTerminated(env.Control, domCopy, req)
	if err != nil {
		a.turnMu.Unlock()
		return nil, err
	}
	if !resp.AlreadyTerminated {
		workEnv := env
		workEnv.Domain = nextDom
		if err := a.rt.SaveAtomic(ctx, sm, a.ID(), "MarkProcessSpawnTerminated", workEnv); err != nil { //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
			a.turnMu.Unlock()
			return nil, err
		}
	}
	a.turnMu.Unlock()
	return resp, nil
}

func (a *SpaceActor) ListActiveProcessSpawns(ctx context.Context, req ListProcessSpawnsReq) (*ListProcessSpawnsResp, error) {
	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	a.turnMu.Unlock()
	if err != nil {
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	return logic.ListActiveProcessSpawns(env.Control, env.Domain, req)
}

func (a *SpaceActor) ListPendingProcessSpawns(ctx context.Context, req ListProcessSpawnsReq) (*ListProcessSpawnsResp, error) {
	a.turnMu.Lock()
	sm := a.GetStateManager()
	env, err := a.rt.LoadEnvelope(ctx, sm, defaultSpaceCtrl, defaultSpaceDomain) //nolint:tmgocheck // actor turnMu serializes load-mutate-save per actor instance
	a.turnMu.Unlock()
	if err != nil {
		return nil, err
	}
	logic, ok := a.logic.(SpaceSpawnReservationLogic)
	if !ok {
		return nil, fmt.Errorf("space actor logic does not support spawn reservation")
	}
	return logic.ListPendingProcessSpawns(env.Control, env.Domain, req)
}
