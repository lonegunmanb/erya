package server

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/relay"
)

const observationProjectionFileName = "observation-projection.json"

// observationProjection keeps a compact, space-scoped view of observation
// metadata and claim sources outside the graph preview path so preview does not
// read unrelated ledger state. It is scoped to one actor backend: either a
// durable state directory or the underlying in-process invoker identity.
type observationProjection struct {
	mu            sync.RWMutex
	observations  map[string]map[string]domain.Observation
	claims        map[string]map[string]string
	activeObs     map[string]map[string]bool
	activeSeq     map[string]map[string]uint64
	tombstones    map[string]map[string]projectedTombstone
	spaceSeq      map[string]uint64
	checkpointSeq map[string]uint64
	spaceEpoch    map[string]uint64

	backendID        string
	generation       uint64
	ephemeralInvoker bool
	persistPath      string
	sourcesDir       string
	diskMu           sync.Mutex
}

func newObservationProjection() *observationProjection {
	return &observationProjection{
		observations:  make(map[string]map[string]domain.Observation),
		claims:        make(map[string]map[string]string),
		activeObs:     make(map[string]map[string]bool),
		activeSeq:     make(map[string]map[string]uint64),
		tombstones:    make(map[string]map[string]projectedTombstone),
		spaceSeq:      make(map[string]uint64),
		checkpointSeq: make(map[string]uint64),
		spaceEpoch:    make(map[string]uint64),
	}
}

var sharedProjectionRegistry = struct {
	mu    sync.Mutex
	byKey map[string]weak.Pointer[observationProjection]
}{byKey: make(map[string]weak.Pointer[observationProjection])}

// observationProjectionForInvoker returns a projection shared by every server
// attached to the same underlying actor invoker in this process.
func observationProjectionForInvoker(invoker any) *observationProjection {
	return observationProjectionForBackend(invoker, "", "", 0, false)
}

// observationProjectionForBackend returns the projection scoped to one actor
// backend. Durable state directories are partitioned by a verified backend ID
// and generation so a replaced backend cannot reuse prior media. Ephemeral
// backends stay in process memory only.
func observationProjectionForBackend(
	invoker any,
	stateDir, backendID string,
	generation uint64,
	ephemeral bool,
) *observationProjection {
	trimmed := strings.TrimSpace(stateDir)
	invokerKey, hasInvokerKey := actorInvokerKey(invoker)
	ephemeralInvoker := isEphemeralInvoker(invoker)
	if ephemeral || trimmed == "" {
		if !hasInvokerKey {
			return newObservationProjection()
		}
		return sharedProjectionForKey("invoker:"+invokerKey, nil)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		if !hasInvokerKey {
			return newObservationProjection()
		}
		return sharedProjectionForKey("invoker:"+invokerKey, nil)
	}
	effectiveID := strings.TrimSpace(backendID)
	if ephemeralInvoker {
		// In-process memory backends can reuse a state directory and explicit
		// backend ID across independent clusters, so partition by the actual
		// invoker identity and validate it when loading a persisted snapshot.
		if !hasInvokerKey {
			return newObservationProjection()
		}
		if effectiveID == "" {
			effectiveID = "ephemeral:" + invokerKey
		} else {
			effectiveID = effectiveID + "|invoker:" + invokerKey
		}
	} else if effectiveID == "" {
		effectiveID = "state-dir:" + abs
	}
	if generation == 0 {
		generation = 1
	}
	key := fmt.Sprintf("durable:%s:%d:%s", effectiveID, generation, abs)
	return sharedProjectionForKey(key, func(p *observationProjection) {
		p.backendID = effectiveID
		p.generation = generation
		p.ephemeralInvoker = ephemeralInvoker
		p.persistPath = filepath.Join(abs, observationProjectionFileName)
		p.sourcesDir = filepath.Join(
			abs,
			"observation-projection-sources",
			projectionScopeHash(effectiveID, generation),
		)
		p.loadFromDisk()
	})
}

func sharedProjectionForKey(key string, init func(*observationProjection)) *observationProjection {
	sharedProjectionRegistry.mu.Lock()
	defer sharedProjectionRegistry.mu.Unlock()
	for k, wp := range sharedProjectionRegistry.byKey {
		if wp.Value() == nil {
			delete(sharedProjectionRegistry.byKey, k)
		}
	}
	if projection := sharedProjectionRegistry.byKey[key].Value(); projection != nil {
		return projection
	}
	projection := newObservationProjection()
	if init != nil {
		init(projection)
	}
	sharedProjectionRegistry.byKey[key] = weak.Make(projection)
	return projection
}

func isEphemeralInvoker(invoker any) bool {
	key, ok := actorInvokerKey(invoker)
	if !ok {
		return false
	}
	return strings.Contains(key, "memRouter") || strings.Contains(key, "MemCluster")
}

func projectionScopeHash(backendID string, generation uint64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", backendID, generation)))
	return fmt.Sprintf("%x", sum[:16])
}

func (p *observationProjection) durable() bool {
	return p != nil && p.persistPath != ""
}

func (p *observationProjection) spaceEpochMatches(spacePath string, epoch uint64) bool {
	if p == nil || spacePath == "" || epoch == 0 {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.spaceEpoch[spacePath] == epoch
}

func actorInvokerKey(invoker any) (string, bool) {
	if invoker == nil {
		return "", false
	}
	outer := reflect.ValueOf(invoker)
	if outer.Kind() == reflect.Pointer && !outer.IsNil() {
		fallback := fmt.Sprintf("%s:%x", outer.Type(), outer.Pointer())
		if inner, ok := safeDeepestInvokerPointer(outer); ok {
			return fmt.Sprintf("%s:%x", inner.Type(), inner.Pointer()), true
		}
		return fallback, true
	}
	if inner, ok := safeDeepestInvokerPointer(outer); ok {
		return fmt.Sprintf("%s:%x", inner.Type(), inner.Pointer()), true
	}
	return "", false
}

func safeDeepestInvokerPointer(v reflect.Value) (ptr reflect.Value, ok bool) {
	defer func() {
		if recover() != nil {
			ptr, ok = reflect.Value{}, false
		}
	}()
	return deepestInvokerPointer(v, make(map[uintptr]bool))
}

func deepestInvokerPointer(v reflect.Value, seen map[uintptr]bool) (reflect.Value, bool) {
	for v.IsValid() && v.Kind() == reflect.Interface {
		if v.IsNil() {
			return reflect.Value{}, false
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return reflect.Value{}, false
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Value{}, false
		}
		ptr := v.Pointer()
		if seen[ptr] {
			return v, true
		}
		seen[ptr] = true
		if v.Elem().Kind() == reflect.Struct {
			if inner, ok := findWrappedInvoker(v.Elem(), seen); ok {
				return inner, true
			}
		}
		return v, true
	case reflect.Struct:
		if inner, ok := findWrappedInvoker(v, seen); ok {
			return inner, true
		}
		return reflect.Value{}, false
	default:
		return reflect.Value{}, false
	}
}

func findWrappedInvoker(structVal reflect.Value, seen map[uintptr]bool) (reflect.Value, bool) {
	invokerType := reflect.TypeOf((*relay.ActorInvoker)(nil)).Elem()
	for i := 0; i < structVal.NumField(); i++ {
		field := structVal.Field(i)
		if !field.IsValid() {
			continue
		}
		switch field.Kind() {
		case reflect.Interface:
			if field.IsNil() {
				continue
			}
			elem := field.Elem()
			if elem.IsValid() && elem.Type().Implements(invokerType) {
				if inner, ok := deepestInvokerPointer(elem, seen); ok {
					return inner, true
				}
			}
		case reflect.Pointer:
			if field.IsNil() {
				continue
			}
			if field.Type().Implements(invokerType) || field.Elem().Type().Implements(invokerType) {
				if inner, ok := deepestInvokerPointer(field, seen); ok {
					return inner, true
				}
			}
		}
	}
	return reflect.Value{}, false
}

func cloneProjectedObservation(obs domain.Observation) domain.Observation {
	obs.CitesObsIDs = slices.Clone(obs.CitesObsIDs)
	obs.Timestamps = slices.Clone(obs.Timestamps)
	return obs
}

func (p *observationProjection) obsSpace(spacePath string) map[string]domain.Observation {
	spaceObs := p.observations[spacePath]
	if spaceObs == nil {
		spaceObs = make(map[string]domain.Observation)
		p.observations[spacePath] = spaceObs
	}
	return spaceObs
}

func (p *observationProjection) claimSpace(spacePath string) map[string]string {
	spaceClaims := p.claims[spacePath]
	if spaceClaims == nil {
		spaceClaims = make(map[string]string)
		p.claims[spacePath] = spaceClaims
	}
	return spaceClaims
}

func (p *observationProjection) activeSpace(spacePath string) map[string]bool {
	active := p.activeObs[spacePath]
	if active == nil {
		active = make(map[string]bool)
		p.activeObs[spacePath] = active
	}
	return active
}

func (p *observationProjection) activeSeqSpace(spacePath string) map[string]uint64 {
	seqs := p.activeSeq[spacePath]
	if seqs == nil {
		seqs = make(map[string]uint64)
		p.activeSeq[spacePath] = seqs
	}
	return seqs
}

func (p *observationProjection) tombstoneSpace(spacePath string) map[string]projectedTombstone {
	tombs := p.tombstones[spacePath]
	if tombs == nil {
		tombs = make(map[string]projectedTombstone)
		p.tombstones[spacePath] = tombs
	}
	return tombs
}

type projectedTombstone struct {
	ID         string                     `json:"id"`
	TargetKind domain.TombstoneTargetKind `json:"target_kind"`
	TargetID   string                     `json:"target_id"`
	Seq        uint64                     `json:"seq,omitempty"`
}

func projectedTombstoneKey(kind domain.TombstoneTargetKind, targetID string) string {
	return string(kind) + "\x00" + targetID
}

func evalProjectedTombstoneEffective(
	tombs map[string]projectedTombstone,
	retractors map[string][]string,
	memo map[string]bool,
	id string,
	visiting map[string]bool,
) bool {
	if len(visiting) == 0 {
		if v, ok := memo[id]; ok {
			return v
		}
	}
	if _, ok := tombs[id]; !ok || visiting[id] {
		return false
	}
	visiting[id] = true
	eff := true
	for _, rid := range retractors[id] {
		if evalProjectedTombstoneEffective(tombs, retractors, memo, rid, visiting) {
			eff = false
			break
		}
	}
	delete(visiting, id)
	if len(visiting) == 0 {
		memo[id] = eff
	}
	return eff
}

// effectiveTombstoneTargetsLocked evaluates retraction chains, including
// tombstones that retract other tombstones, so a reversed retraction restores
// the observation's active state exactly as the authoritative ledger does.
func (p *observationProjection) effectiveTombstoneTargetsLocked(spacePath string) map[string]bool {
	tombs := p.tombstones[spacePath]
	if len(tombs) == 0 {
		return nil
	}
	retractors := make(map[string][]string)
	for id, tomb := range tombs {
		if tomb.TargetKind == domain.TargetTombstone {
			retractors[tomb.TargetID] = append(retractors[tomb.TargetID], id)
		}
	}
	memo := make(map[string]bool, len(tombs))
	effective := make(map[string]bool, len(tombs))
	for id, tomb := range tombs {
		if evalProjectedTombstoneEffective(tombs, retractors, memo, id, make(map[string]bool)) {
			effective[projectedTombstoneKey(tomb.TargetKind, tomb.TargetID)] = true
		}
	}
	return effective
}

func affectedObservationIDs(tombs map[string]projectedTombstone, startID string) []string {
	seen := make(map[string]bool)
	var out []string
	id := startID
	for id != "" && !seen[id] {
		seen[id] = true
		tomb, ok := tombs[id]
		if !ok {
			break
		}
		switch tomb.TargetKind {
		case domain.TargetObservation:
			out = append(out, tomb.TargetID)
			id = ""
		case domain.TargetTombstone:
			id = tomb.TargetID
		default:
			id = ""
		}
	}
	return out
}

func (p *observationProjection) recomputeActiveLocked(spacePath string, obsIDs []string, seq uint64) []string {
	effective := p.effectiveTombstoneTargetsLocked(spacePath)
	active := p.activeSpace(spacePath)
	activeSeq := p.activeSeqSpace(spacePath)
	changed := make([]string, 0, len(obsIDs))
	for _, obsID := range obsIDs {
		if obsID == "" {
			continue
		}
		if seq >= activeSeq[obsID] {
			active[obsID] = !effective[projectedTombstoneKey(domain.TargetObservation, obsID)]
			if seq > activeSeq[obsID] {
				activeSeq[obsID] = seq
			}
		}
		changed = append(changed, obsID)
	}
	return changed
}

type revisionDelta struct {
	observations map[string]bool
	claims       map[string]bool
	tombstones   map[string]bool
}

func revisionDeltaFrom(revision *domain.Revision) revisionDelta {
	toSet := func(ids []string) map[string]bool {
		set := make(map[string]bool, len(ids))
		for _, id := range ids {
			set[id] = true
		}
		return set
	}
	return revisionDelta{
		observations: toSet(revision.AddedObsIDs),
		claims:       toSet(revision.AddedClaimIDs),
		tombstones:   toSet(revision.AddedTombstoneIDs),
	}
}

func (d revisionDelta) empty() bool {
	return len(d.observations) == 0 && len(d.claims) == 0 && len(d.tombstones) == 0
}

// recordCommittedMutation updates the projection only from verified commit
// deltas. An idempotent replay leaves the original observation and claim out of
// AddedObsIDs/AddedClaimIDs, so whichever response reaches the facade first
// cannot replace the authoritative committed media.
func (p *observationProjection) recordCommittedMutation(
	spacePath string,
	mutation domain.WriteMutation,
	revision *domain.Revision,
) {
	if p == nil || spacePath == "" || revision == nil {
		return
	}
	delta := revisionDeltaFrom(revision)
	if delta.empty() {
		// Idempotent replays carry no authoritative delta and must neither
		// replace media nor advance the space watermark ahead of the original
		// commit's response.
		return
	}
	p.mu.Lock()
	seq := revision.CommittedAtSeq
	changedObs := p.applyAddedObservationsLocked(spacePath, delta, seq, mutation.Observations)
	changedObs = append(changedObs, p.applyTombstonesLocked(spacePath, delta, seq, mutation.Tombstones)...)
	changedClaims := p.applyAddedClaimsLocked(spacePath, delta, mutation.Claims)
	p.advanceSpaceWatermarkLocked(spacePath, seq, revision.RevID)
	p.mu.Unlock()
	p.persistSourceRecords(spacePath, changedObs, changedClaims)
	p.persist()
}

func (p *observationProjection) applyAddedObservationsLocked(
	spacePath string,
	delta revisionDelta,
	seq uint64,
	observations []domain.Observation,
) []string {
	spaceObs := p.obsSpace(spacePath)
	active := p.activeSpace(spacePath)
	activeSeq := p.activeSeqSpace(spacePath)
	effective := p.effectiveTombstoneTargetsLocked(spacePath)
	changed := make([]string, 0, len(delta.observations))
	for _, obs := range observations {
		if obs.ID == "" || !delta.observations[obs.ID] {
			continue
		}
		// Immutable observation additions merge independently of the space
		// snapshot watermark. Keep the first committed media if already known.
		if _, exists := spaceObs[obs.ID]; !exists {
			spaceObs[obs.ID] = cloneProjectedObservation(obs)
		}
		if seq >= activeSeq[obs.ID] {
			active[obs.ID] = !effective[projectedTombstoneKey(domain.TargetObservation, obs.ID)]
			if seq > activeSeq[obs.ID] {
				activeSeq[obs.ID] = seq
			}
		}
		changed = append(changed, obs.ID)
	}
	return changed
}

func (p *observationProjection) applyAddedClaimsLocked(
	spacePath string,
	delta revisionDelta,
	claims []domain.Claim,
) []string {
	spaceClaims := p.claimSpace(spacePath)
	changed := make([]string, 0, len(delta.claims))
	for _, claim := range claims {
		if claim.ID == "" || !delta.claims[claim.ID] {
			continue
		}
		if _, exists := spaceClaims[claim.ID]; !exists {
			spaceClaims[claim.ID] = claim.ObsID
		}
		changed = append(changed, claim.ID)
	}
	return changed
}

func (p *observationProjection) applyTombstonesLocked(
	spacePath string,
	delta revisionDelta,
	seq uint64,
	tombstones []domain.Tombstone,
) []string {
	spaceTombs := p.tombstoneSpace(spacePath)
	affected := make([]string, 0, len(delta.tombstones))
	seen := make(map[string]bool)
	for _, tombstone := range tombstones {
		if tombstone.ID == "" || !delta.tombstones[tombstone.ID] {
			continue
		}
		if _, exists := spaceTombs[tombstone.ID]; !exists {
			spaceTombs[tombstone.ID] = projectedTombstone{
				ID:         tombstone.ID,
				TargetKind: tombstone.TargetKind,
				TargetID:   tombstone.TargetID,
				Seq:        seq,
			}
		}
		for _, obsID := range affectedObservationIDs(spaceTombs, tombstone.ID) {
			if !seen[obsID] {
				seen[obsID] = true
				affected = append(affected, obsID)
			}
		}
	}
	if len(affected) == 0 {
		return nil
	}
	return p.recomputeActiveLocked(spacePath, affected, seq)
}

// advanceSpaceWatermarkLocked records a verified commit delta and advances the
// persisted checkpoint only across contiguous committed sequence numbers. A gap
// (for example when an earlier commit's reply was lost and a later reply
// arrived first) leaves the checkpoint behind so the next reconciliation
// detects the incomplete projection and rebuilds it from authoritative state.
func (p *observationProjection) advanceSpaceWatermarkLocked(spacePath string, seq, revID uint64) {
	if seq == 0 {
		return
	}
	if seq > p.spaceSeq[spacePath] {
		p.spaceSeq[spacePath] = seq
	}
	if seq == p.checkpointSeq[spacePath]+1 {
		p.checkpointSeq[spacePath] = seq
		p.spaceEpoch[spacePath] = domain.SpaceEpoch(seq+1, revID+1)
	}
}

func (p *observationProjection) recordState(spacePath string, state *domain.SpaceState) {
	p.applyState(spacePath, state, false)
}

// replaceState authoritatively overwrites one space from committed actor state
// even when persisted counters are equal or higher, so a replaced backend
// reusing the same identity cannot keep serving prior media.
func (p *observationProjection) replaceState(spacePath string, state *domain.SpaceState) {
	p.applyState(spacePath, state, true)
}

func (p *observationProjection) applyState(spacePath string, state *domain.SpaceState, force bool) {
	if p == nil || spacePath == "" || state == nil {
		return
	}
	p.mu.Lock()
	seq := uint64(0)
	if state.NextSeq > 0 {
		seq = state.NextSeq - 1
	}
	if !force && seq < p.spaceSeq[spacePath] {
		p.mu.Unlock()
		return
	}
	if force || seq > p.spaceSeq[spacePath] {
		p.spaceSeq[spacePath] = seq
	}
	p.checkpointSeq[spacePath] = seq
	p.spaceEpoch[spacePath] = domain.SpaceEpoch(state.NextSeq, state.NextRevID)
	spaceObs := make(map[string]domain.Observation, len(state.Ledger.Observations))
	active := make(map[string]bool, len(state.Ledger.Observations))
	activeSeqs := make(map[string]uint64, len(state.Ledger.Observations))
	for id, obs := range state.Ledger.Observations {
		if id == "" {
			continue
		}
		spaceObs[id] = cloneProjectedObservation(obs)
		active[id] = domain.IsObservationActive(state.Ledger, id, 0)
		activeSeqs[id] = seq
	}
	spaceClaims := make(map[string]string, len(state.Ledger.Claims))
	for id, claim := range state.Ledger.Claims {
		if id == "" {
			continue
		}
		spaceClaims[id] = claim.ObsID
	}
	spaceTombs := make(map[string]projectedTombstone, len(state.Ledger.Tombstones))
	for id, tomb := range state.Ledger.Tombstones {
		if id == "" {
			continue
		}
		spaceTombs[id] = projectedTombstone{
			ID:         id,
			TargetKind: tomb.TargetKind,
			TargetID:   tomb.TargetID,
			Seq:        tomb.Seq,
		}
	}
	removedObs := missingProjectedIDs(p.observations[spacePath], spaceObs)
	removedClaims := missingProjectedClaimIDs(p.claims[spacePath], spaceClaims)
	// A full authoritative snapshot replaces the space view so observations or
	// claims removed from the ledger cannot linger in the projection.
	p.observations[spacePath] = spaceObs
	p.activeObs[spacePath] = active
	p.activeSeq[spacePath] = activeSeqs
	p.claims[spacePath] = spaceClaims
	p.tombstones[spacePath] = spaceTombs
	p.mu.Unlock()
	p.removeSourceRecords(spacePath, removedObs, removedClaims)
	p.persistSpaceSources(spacePath)
	p.persist()
}

func missingProjectedIDs(old map[string]domain.Observation, next map[string]domain.Observation) []string {
	var removed []string
	for id := range old {
		if _, ok := next[id]; !ok {
			removed = append(removed, id)
		}
	}
	return removed
}

func missingProjectedClaimIDs(old map[string]string, next map[string]string) []string {
	var removed []string
	for id := range old {
		if _, ok := next[id]; !ok {
			removed = append(removed, id)
		}
	}
	return removed
}

func (p *observationProjection) removeSourceRecords(spacePath string, obsIDs, claimIDs []string) {
	if p == nil || p.sourcesDir == "" || spacePath == "" || (len(obsIDs) == 0 && len(claimIDs) == 0) {
		return
	}
	p.diskMu.Lock()
	defer p.diskMu.Unlock()
	for _, id := range obsIDs {
		if id != "" {
			_ = os.Remove(p.sourcePath(spacePath, "obs", id))
		}
	}
	for _, id := range claimIDs {
		if id != "" {
			_ = os.Remove(p.sourcePath(spacePath, "claim", id))
		}
	}
}

// resetForRebuild clears the cached projection and its persisted files so that
// server construction can rebuild authoritatively from the actor backend
// without trusting a projection from a possibly replaced backend.
func (p *observationProjection) resetForRebuild() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.observations = make(map[string]map[string]domain.Observation)
	p.claims = make(map[string]map[string]string)
	p.activeObs = make(map[string]map[string]bool)
	p.activeSeq = make(map[string]map[string]uint64)
	p.tombstones = make(map[string]map[string]projectedTombstone)
	p.spaceSeq = make(map[string]uint64)
	p.checkpointSeq = make(map[string]uint64)
	p.spaceEpoch = make(map[string]uint64)
	p.mu.Unlock()
	p.diskMu.Lock()
	if p.persistPath != "" {
		_ = os.Remove(p.persistPath)
	}
	if p.sourcesDir != "" {
		if entries, err := os.ReadDir(p.sourcesDir); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					_ = os.Remove(filepath.Join(p.sourcesDir, entry.Name()))
				}
			}
		}
	}
	p.diskMu.Unlock()
}

type removedSpaceRecords struct {
	obsIDs   []string
	claimIDs []string
}

func dropMissingSpaceKeys[V any](m map[string]V, keep map[string]bool) bool {
	changed := false
	for spacePath := range m {
		if keep[spacePath] {
			continue
		}
		delete(m, spacePath)
		changed = true
	}
	return changed
}

func collectRemovedSpaceIDs[V any](
	m map[string]map[string]V,
	keep map[string]bool,
	removed map[string]*removedSpaceRecords,
	pick func(*removedSpaceRecords) *[]string,
) bool {
	changed := false
	for spacePath, ids := range m {
		if keep[spacePath] {
			continue
		}
		entry := removed[spacePath]
		if entry == nil {
			entry = &removedSpaceRecords{}
			removed[spacePath] = entry
		}
		target := pick(entry)
		for id := range ids {
			*target = append(*target, id)
		}
		delete(m, spacePath)
		changed = true
	}
	return changed
}

// retainSpaces drops projected spaces that are absent from an authoritative
// catalog snapshot, so a replaced backend reusing the same state directory
// cannot reuse prior media.
func (p *observationProjection) retainSpaces(spacePaths map[string]bool) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	removed := make(map[string]*removedSpaceRecords)
	changed := collectRemovedSpaceIDs(
		p.observations, spacePaths, removed,
		func(r *removedSpaceRecords) *[]string { return &r.obsIDs },
	)
	changed = collectRemovedSpaceIDs(
		p.claims, spacePaths, removed,
		func(r *removedSpaceRecords) *[]string { return &r.claimIDs },
	) || changed
	changed = dropMissingSpaceKeys(p.activeObs, spacePaths) || changed
	changed = dropMissingSpaceKeys(p.activeSeq, spacePaths) || changed
	changed = dropMissingSpaceKeys(p.tombstones, spacePaths) || changed
	changed = dropMissingSpaceKeys(p.spaceSeq, spacePaths) || changed
	changed = dropMissingSpaceKeys(p.checkpointSeq, spacePaths) || changed
	changed = dropMissingSpaceKeys(p.spaceEpoch, spacePaths) || changed
	p.mu.Unlock()
	for spacePath, entry := range removed {
		p.removeSourceRecords(spacePath, entry.obsIDs, entry.claimIDs)
	}
	return changed
}

type observationProjectionSnapshot struct {
	BackendID     string                                   `json:"backend_id,omitempty"`
	Generation    uint64                                   `json:"generation,omitempty"`
	Observations  map[string]map[string]domain.Observation `json:"observations"`
	Claims        map[string]map[string]string             `json:"claims"`
	Active        map[string]map[string]bool               `json:"active"`
	ActiveSeq     map[string]map[string]uint64             `json:"active_seq"`
	Tombstones    map[string]map[string]projectedTombstone `json:"tombstones"`
	SpaceSeq      map[string]uint64                        `json:"space_seq"`
	CheckpointSeq map[string]uint64                        `json:"checkpoint_seq"`
	SpaceEpoch    map[string]uint64                        `json:"space_epoch"`
}

func (p *observationProjection) applySnapshotLocked(snapshot observationProjectionSnapshot) {
	if snapshot.Observations == nil {
		snapshot.Observations = make(map[string]map[string]domain.Observation)
	}
	if snapshot.Claims == nil {
		snapshot.Claims = make(map[string]map[string]string)
	}
	if snapshot.Active == nil {
		snapshot.Active = make(map[string]map[string]bool)
	}
	if snapshot.ActiveSeq == nil {
		snapshot.ActiveSeq = make(map[string]map[string]uint64)
	}
	if snapshot.Tombstones == nil {
		snapshot.Tombstones = make(map[string]map[string]projectedTombstone)
	}
	if snapshot.SpaceSeq == nil {
		snapshot.SpaceSeq = make(map[string]uint64)
	}
	if snapshot.CheckpointSeq == nil {
		snapshot.CheckpointSeq = make(map[string]uint64)
	}
	if snapshot.SpaceEpoch == nil {
		snapshot.SpaceEpoch = make(map[string]uint64)
	}
	for spacePath, localSeq := range p.spaceSeq {
		if snapshot.SpaceSeq[spacePath] < localSeq {
			snapshot.Observations[spacePath] = p.observations[spacePath]
			snapshot.Claims[spacePath] = p.claims[spacePath]
			snapshot.Active[spacePath] = p.activeObs[spacePath]
			snapshot.ActiveSeq[spacePath] = p.activeSeq[spacePath]
			snapshot.Tombstones[spacePath] = p.tombstones[spacePath]
			snapshot.SpaceSeq[spacePath] = localSeq
			snapshot.CheckpointSeq[spacePath] = p.checkpointSeq[spacePath]
			snapshot.SpaceEpoch[spacePath] = p.spaceEpoch[spacePath]
		}
	}
	p.observations = snapshot.Observations
	p.claims = snapshot.Claims
	p.activeObs = snapshot.Active
	p.activeSeq = snapshot.ActiveSeq
	p.tombstones = snapshot.Tombstones
	p.spaceSeq = snapshot.SpaceSeq
	p.checkpointSeq = snapshot.CheckpointSeq
	p.spaceEpoch = snapshot.SpaceEpoch
}

func (p *observationProjection) loadFromDisk() {
	if p == nil || p.persistPath == "" {
		return
	}
	p.diskMu.Lock()
	defer p.diskMu.Unlock()
	raw, err := os.ReadFile(p.persistPath)
	if err != nil {
		return
	}
	var snapshot observationProjectionSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return
	}
	if snapshot.BackendID != p.backendID || snapshot.Generation != p.generation {
		return
	}
	p.mu.Lock()
	p.applySnapshotLocked(snapshot)
	p.mu.Unlock()
}

func writeProjectionFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".erya-projection-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (p *observationProjection) persist() {
	if p == nil || p.persistPath == "" {
		return
	}
	p.mu.RLock()
	snapshot := observationProjectionSnapshot{
		BackendID:     p.backendID,
		Generation:    p.generation,
		Observations:  make(map[string]map[string]domain.Observation, len(p.observations)),
		Claims:        make(map[string]map[string]string, len(p.claims)),
		Active:        make(map[string]map[string]bool, len(p.activeObs)),
		ActiveSeq:     make(map[string]map[string]uint64, len(p.activeSeq)),
		Tombstones:    make(map[string]map[string]projectedTombstone, len(p.tombstones)),
		SpaceSeq:      make(map[string]uint64, len(p.spaceSeq)),
		CheckpointSeq: make(map[string]uint64, len(p.checkpointSeq)),
		SpaceEpoch:    make(map[string]uint64, len(p.spaceEpoch)),
	}
	for spacePath, seq := range p.spaceSeq {
		snapshot.SpaceSeq[spacePath] = seq
	}
	for spacePath, seq := range p.checkpointSeq {
		snapshot.CheckpointSeq[spacePath] = seq
	}
	for spacePath, epoch := range p.spaceEpoch {
		snapshot.SpaceEpoch[spacePath] = epoch
	}
	for spacePath, spaceObs := range p.observations {
		copied := make(map[string]domain.Observation, len(spaceObs))
		for id, obs := range spaceObs {
			copied[id] = cloneProjectedObservation(obs)
		}
		snapshot.Observations[spacePath] = copied
	}
	for spacePath, spaceClaims := range p.claims {
		copied := make(map[string]string, len(spaceClaims))
		for id, obsID := range spaceClaims {
			copied[id] = obsID
		}
		snapshot.Claims[spacePath] = copied
	}
	for spacePath, active := range p.activeObs {
		copied := make(map[string]bool, len(active))
		for id, state := range active {
			copied[id] = state
		}
		snapshot.Active[spacePath] = copied
	}
	for spacePath, seqs := range p.activeSeq {
		copied := make(map[string]uint64, len(seqs))
		for id, seq := range seqs {
			copied[id] = seq
		}
		snapshot.ActiveSeq[spacePath] = copied
	}
	for spacePath, tombs := range p.tombstones {
		copied := make(map[string]projectedTombstone, len(tombs))
		for id, tomb := range tombs {
			copied[id] = tomb
		}
		snapshot.Tombstones[spacePath] = copied
	}
	p.mu.RUnlock()

	raw, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	p.diskMu.Lock()
	_ = writeProjectionFile(p.persistPath, raw)
	p.diskMu.Unlock()
}

type projectedObservationRecord struct {
	SpacePath   string              `json:"space_path"`
	ID          string              `json:"id"`
	Observation *domain.Observation `json:"observation,omitempty"`
	Active      bool                `json:"active"`
	ActiveSeq   uint64              `json:"active_seq,omitempty"`
}

type projectedClaimRecord struct {
	SpacePath string `json:"space_path"`
	ID        string `json:"id"`
	ObsID     string `json:"obs_id"`
}

func (p *observationProjection) sourcePath(spacePath, kind, id string) string {
	if p == nil || p.sourcesDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(spacePath + "\x00" + kind + "\x00" + id))
	return filepath.Join(p.sourcesDir, fmt.Sprintf("%s-%x.json", kind, sum[:16]))
}

func (p *observationProjection) persistSourceRecords(spacePath string, obsIDs, claimIDs []string) {
	if p == nil || p.sourcesDir == "" || spacePath == "" {
		return
	}
	obsSet := make(map[string]bool, len(obsIDs))
	for _, id := range obsIDs {
		if id != "" {
			obsSet[id] = true
		}
	}
	claimSet := make(map[string]bool, len(claimIDs))
	for _, id := range claimIDs {
		if id != "" {
			claimSet[id] = true
		}
	}
	if len(obsSet) == 0 && len(claimSet) == 0 {
		return
	}
	type writeItem struct {
		path string
		raw  []byte
	}
	items := make([]writeItem, 0, len(obsSet)+len(claimSet))
	p.mu.RLock()
	for id := range obsSet {
		obs, hasObs := p.observations[spacePath][id]
		active, hasActive := p.activeObs[spacePath][id]
		if !hasObs && !hasActive {
			continue
		}
		rec := projectedObservationRecord{
			SpacePath: spacePath,
			ID:        id,
			Active:    active,
			ActiveSeq: p.activeSeq[spacePath][id],
		}
		if hasObs {
			cloned := cloneProjectedObservation(obs)
			rec.Observation = &cloned
		}
		if raw, err := json.Marshal(rec); err == nil {
			items = append(items, writeItem{path: p.sourcePath(spacePath, "obs", id), raw: raw})
		}
	}
	for id := range claimSet {
		obsID, ok := p.claims[spacePath][id]
		if !ok {
			continue
		}
		rec := projectedClaimRecord{SpacePath: spacePath, ID: id, ObsID: obsID}
		if raw, err := json.Marshal(rec); err == nil {
			items = append(items, writeItem{path: p.sourcePath(spacePath, "claim", id), raw: raw})
		}
	}
	p.mu.RUnlock()
	if len(items) == 0 {
		return
	}
	p.diskMu.Lock()
	for _, item := range items {
		_ = writeProjectionFile(item.path, item.raw)
	}
	p.diskMu.Unlock()
}

func (p *observationProjection) persistSpaceSources(spacePath string) {
	if p == nil || p.sourcesDir == "" || spacePath == "" {
		return
	}
	p.mu.RLock()
	obsSet := make(map[string]bool, len(p.observations[spacePath])+len(p.activeObs[spacePath]))
	for id := range p.observations[spacePath] {
		obsSet[id] = true
	}
	for id := range p.activeObs[spacePath] {
		obsSet[id] = true
	}
	claimSet := make(map[string]bool, len(p.claims[spacePath]))
	for id := range p.claims[spacePath] {
		claimSet[id] = true
	}
	p.mu.RUnlock()
	obsIDs := make([]string, 0, len(obsSet))
	for id := range obsSet {
		obsIDs = append(obsIDs, id)
	}
	claimIDs := make([]string, 0, len(claimSet))
	for id := range claimSet {
		claimIDs = append(claimIDs, id)
	}
	p.persistSourceRecords(spacePath, obsIDs, claimIDs)
}

func (p *observationProjection) refreshSourceFromDisk(spacePath, claimID string) {
	if p == nil || p.sourcesDir == "" || spacePath == "" || claimID == "" {
		return
	}
	var claimRec projectedClaimRecord
	if err := readProjectionJSON(p.sourcePath(spacePath, "claim", claimID), &claimRec); err == nil &&
		claimRec.SpacePath == spacePath && claimRec.ID == claimID && claimRec.ObsID != "" {
		p.mu.Lock()
		spaceClaims := p.claimSpace(spacePath)
		if _, exists := spaceClaims[claimID]; !exists {
			spaceClaims[claimID] = claimRec.ObsID
		}
		p.mu.Unlock()
	}
	p.mu.RLock()
	startID := p.claims[spacePath][claimID]
	p.mu.RUnlock()
	if startID == "" {
		return
	}
	queue := []string{startID}
	seen := make(map[string]bool)
	for head := 0; head < len(queue); head++ {
		id := queue[head]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		var rec projectedObservationRecord
		if err := readProjectionJSON(p.sourcePath(spacePath, "obs", id), &rec); err == nil &&
			rec.SpacePath == spacePath && rec.ID == id {
			p.mergeProjectedObservationRecord(spacePath, rec)
		}
		p.mu.RLock()
		obs, ok := p.observations[spacePath][id]
		var cites []string
		if ok {
			cites = slices.Clone(obs.CitesObsIDs)
		}
		p.mu.RUnlock()
		queue = append(queue, cites...)
	}
}

func (p *observationProjection) mergeProjectedObservationRecord(spacePath string, rec projectedObservationRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	spaceObs := p.obsSpace(spacePath)
	if rec.Observation != nil && rec.ID != "" {
		if _, exists := spaceObs[rec.ID]; !exists {
			spaceObs[rec.ID] = cloneProjectedObservation(*rec.Observation)
		}
	}
	active := p.activeSpace(spacePath)
	activeSeq := p.activeSeqSpace(spacePath)
	localSeq, tracked := activeSeq[rec.ID]
	if !shouldApplyProjectedActive(tracked, localSeq, rec.ActiveSeq, active[rec.ID], rec.Active) {
		return
	}
	active[rec.ID] = rec.Active
	if !tracked || rec.ActiveSeq > localSeq {
		activeSeq[rec.ID] = rec.ActiveSeq
	}
}

func shouldApplyProjectedActive(tracked bool, localSeq, recSeq uint64, localActive, recActive bool) bool {
	if !tracked || recSeq > localSeq {
		return true
	}
	if localSeq == 0 {
		return localActive != recActive
	}
	return false
}

func readProjectionJSON(path string, out any) error {
	if path == "" {
		return fmt.Errorf("empty projection path")
	}
	//nolint:gosec // G304: path is built from the validated projection state directory and a hashed source filename.
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func namespaceProjectedRoot(origin, root string) string {
	if root == "" || origin == "" || strings.Contains(root, "#") {
		return root
	}
	return origin + "#" + root
}

// hydrateObservationMedia fills media metadata for one rendered observation
// node by resolving the node's claim to its exact active local roots. It never
// probes the rendered namespaced root as a literal observation ID on its own,
// so a local observation like "interview" cannot be shadowed by an unrelated
// qualified observation "/media#interview".
func (p *observationProjection) hydrateObservationMedia(obs *domain.GraphObservationNode) {
	if p == nil || obs == nil || obs.SpacePath == "" || obs.ObsID == "" || obs.ClaimID == "" {
		return
	}
	p.refreshSourceFromDisk(obs.SpacePath, obs.ClaimID)
	p.mu.RLock()
	spaceObs := p.observations[obs.SpacePath]
	claimObsID, hasClaim := p.claims[obs.SpacePath][obs.ClaimID]
	active := p.activeObs[obs.SpacePath]
	roots := resolveProjectedRoots(spaceObs, active, claimObsID)
	var source domain.Observation
	found := false
	if hasClaim {
		matches := make([]string, 0, 1)
		for _, root := range roots {
			if namespaceProjectedRoot(obs.SpacePath, root) == obs.ObsID {
				matches = append(matches, root)
			}
		}
		if len(matches) == 1 {
			source, found = spaceObs[matches[0]]
		}
	}
	var hydrated domain.Observation
	if found {
		hydrated = cloneProjectedObservation(source)
	}
	p.mu.RUnlock()
	if !found {
		return
	}
	obs.SourceID = hydrated.SourceID
	obs.SourceKind = hydrated.SourceKind
	obs.Excerpt = hydrated.Excerpt
	obs.Title = hydrated.Title
	obs.BlobID = hydrated.BlobID
	obs.ExternalURL = hydrated.ExternalURL
	obs.MediaCategory = hydrated.MediaCategory
	obs.Timestamps = hydrated.Timestamps
}

func resolveProjectedRoots(
	spaceObs map[string]domain.Observation,
	active map[string]bool,
	obsID string,
) []string {
	if obsID == "" {
		return nil
	}
	isActive := func(id string) bool {
		if _, exists := spaceObs[id]; !exists {
			return false
		}
		if active == nil {
			return true
		}
		state, tracked := active[id]
		return !tracked || state
	}
	if !isActive(obsID) {
		return nil
	}
	queue := []string{obsID}
	visited := make(map[string]bool)
	rootSet := make(map[string]bool)
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		if visited[current] {
			continue
		}
		visited[current] = true
		obs, ok := spaceObs[current]
		if !ok || !isActive(current) {
			continue
		}
		if len(obs.CitesObsIDs) == 0 {
			if obs.SourceKind == domain.SourceDirectRecord || obs.SourceKind == domain.SourceFirsthandWitness {
				rootSet[current] = true
			}
			continue
		}
		queue = append(queue, obs.CitesObsIDs...)
	}
	if len(rootSet) == 0 {
		return nil
	}
	roots := make([]string, 0, len(rootSet))
	for id := range rootSet {
		roots = append(roots, id)
	}
	slices.Sort(roots)
	return roots
}
