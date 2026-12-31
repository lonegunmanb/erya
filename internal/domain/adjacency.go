package domain

import (
	"cmp"
	"maps"
	"slices"
)

// AdjacencyEdge is one directed edge in a space's entity adjacency index.
type AdjacencyEdge struct {
	FromEntity  string `json:"from_entity"`
	ToEntity    string `json:"to_entity"`
	Predicate   string `json:"predicate"`
	FromRoleIdx int    `json:"from_role_idx"`
	ToRoleIdx   int    `json:"to_role_idx"`
	IsCandidate bool   `json:"is_candidate,omitempty"`
}

// AdjacencyIndex is the materialized deterministic entity graph of one space.
type AdjacencyIndex struct {
	EntityKinds       map[string]string          `json:"entity_kinds,omitempty"`
	NeighborsByEntity map[string][]AdjacencyEdge `json:"neighbors_by_entity,omitempty"`
	DegreeByEntity    map[string]int             `json:"degree_by_entity,omitempty"`
	BaselineCovered   bool                       `json:"baseline_covered,omitempty"`
	// Query index materialized alongside the graph so bounded entity queries
	// can select candidates without rescanning the whole ledger per page.
	CanonicalByMention map[string]string   `json:"canonical_by_mention,omitempty"`
	EntityClaims       map[string][]string `json:"entity_claims,omitempty"`
	SortedClaimIDs     []string            `json:"sorted_claim_ids,omitempty"`
	ActiveClaimIDs     []string            `json:"active_claim_ids,omitempty"`
	ActiveClaimCount   int                 `json:"active_claim_count,omitempty"`
}

func (a AdjacencyIndex) Clone() AdjacencyIndex {
	kinds := make(map[string]string, len(a.EntityKinds))
	for id, kind := range a.EntityKinds {
		kinds[id] = kind
	}
	neighbors := make(map[string][]AdjacencyEdge, len(a.NeighborsByEntity))
	for id, edges := range a.NeighborsByEntity {
		neighbors[id] = slices.Clone(edges)
	}
	degree := make(map[string]int, len(a.DegreeByEntity))
	for id, count := range a.DegreeByEntity {
		degree[id] = count
	}
	canon := make(map[string]string, len(a.CanonicalByMention))
	for id, canonical := range a.CanonicalByMention {
		canon[id] = canonical
	}
	entityClaims := make(map[string][]string, len(a.EntityClaims))
	for id, claims := range a.EntityClaims {
		entityClaims[id] = slices.Clone(claims)
	}
	return AdjacencyIndex{
		EntityKinds:        kinds,
		NeighborsByEntity:  neighbors,
		DegreeByEntity:     degree,
		BaselineCovered:    a.BaselineCovered,
		CanonicalByMention: canon,
		EntityClaims:       entityClaims,
		SortedClaimIDs:     slices.Clone(a.SortedClaimIDs),
		ActiveClaimIDs:     slices.Clone(a.ActiveClaimIDs),
		ActiveClaimCount:   a.ActiveClaimCount,
	}
}

// FootprintLinkKind describes how an entity is visible inside a space.
type FootprintLinkKind string

const (
	FootprintNative FootprintLinkKind = "NATIVE"
)

// FootprintEntry records one space where an entity is visible.
type FootprintEntry struct {
	SpacePath string            `json:"space_path"`
	LinkKind  FootprintLinkKind `json:"link_kind"`
	EdgeCount int               `json:"edge_count"`
}

// NormalizeCatalogFootprints discards persisted v1 projection and hoist
// footprints so legacy catalog state exposes only valid v2 NATIVE entries.
func NormalizeCatalogFootprints(c CatalogState) CatalogState {
	c.EntityFootprints = normalizeFootprintMap(c.EntityFootprints)
	return c
}

func normalizeFootprintMap(in map[string][]FootprintEntry) map[string][]FootprintEntry {
	if len(in) == 0 {
		return in
	}
	out := make(map[string][]FootprintEntry, len(in))
	for entityID, entries := range in {
		kept := make([]FootprintEntry, 0, len(entries))
		for _, entry := range entries {
			if entry.LinkKind != FootprintNative || entry.SpacePath == "" {
				continue
			}
			kept = append(kept, entry)
		}
		if len(kept) == 0 {
			continue
		}
		slices.SortFunc(kept, compareFootprintEntry)
		kept = slices.Compact(kept)
		out[entityID] = kept
	}
	return out
}

// RebuildSpaceAdjacency deterministically materializes the entity graph of a space.
func RebuildSpaceAdjacency(onto EffectiveOntology, state SpaceState) AdjacencyIndex {
	adj := newAdjacencyIndex()
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	activity := NewLedgerActivityIndex(state.Ledger, 0)
	sortedClaimIDs := slices.Sorted(maps.Keys(state.Ledger.Claims))
	adj.CanonicalByMention = cloneStringMap(canon.CanonicalByMention)
	adj.SortedClaimIDs = sortedClaimIDs
	adj.EntityClaims = buildEntityClaimIndex(state.Ledger, canon, sortedClaimIDs)
	adj.ActiveClaimIDs = collectActiveClaimIDs(activity, sortedClaimIDs)
	adj.ActiveClaimCount = len(adj.ActiveClaimIDs)
	for _, claimID := range adj.ActiveClaimIDs {
		addClaimAdjacency(&adj, onto, state, state.Ledger.Claims[claimID], canon)
	}
	for _, linkID := range slices.Sorted(maps.Keys(state.Ledger.MentionLinks)) {
		link := state.Ledger.MentionLinks[linkID]
		if link.Kind != MentionPossiblySame || !activity.IsMentionLinkActive(linkID) {
			continue
		}
		addMentionLinkAdjacency(&adj, state, link, canon)
	}
	finalizeAdjacency(&adj)
	return adj
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func buildEntityClaimIndex(
	ledger SpaceLedger,
	canon MentionResolution,
	sortedClaimIDs []string,
) map[string][]string {
	index := make(map[string][]string)
	for _, claimID := range sortedClaimIDs {
		claim := ledger.Claims[claimID]
		seen := make(map[string]bool)
		for i, raw := range claim.ArgMentionIDs {
			if claimArgIsScalar(claim, i) {
				continue
			}
			entityID := raw
			if mapped, ok := canon.CanonicalByMention[raw]; ok && mapped != "" {
				entityID = mapped
			}
			if entityID == "" || seen[entityID] {
				continue
			}
			seen[entityID] = true
			index[entityID] = append(index[entityID], claimID)
		}
	}
	return index
}

func collectActiveClaimIDs(activity LedgerActivityIndex, sortedClaimIDs []string) []string {
	active := make([]string, 0, len(sortedClaimIDs))
	for _, claimID := range sortedClaimIDs {
		if activity.IsClaimActive(claimID) {
			active = append(active, claimID)
		}
	}
	return active
}

func newAdjacencyIndex() AdjacencyIndex {
	return AdjacencyIndex{
		EntityKinds:       make(map[string]string),
		NeighborsByEntity: make(map[string][]AdjacencyEdge),
		DegreeByEntity:    make(map[string]int),
	}
}

func adjacencyIsEmpty(adj AdjacencyIndex) bool {
	return len(adj.NeighborsByEntity) == 0 &&
		len(adj.DegreeByEntity) == 0 &&
		len(adj.EntityKinds) == 0
}

func canonicalID(canon MentionResolution, entityID string) string {
	if canon.CanonicalByMention != nil {
		if id, ok := canon.CanonicalByMention[entityID]; ok && id != "" {
			return id
		}
	}
	return entityID
}

func isSchemaBindingPredicate(predicate string) bool {
	switch predicate {
	case "instance_of", "subtype_of", "process_bind":
		return true
	}
	return false
}

func addClaimAdjacency(
	adj *AdjacencyIndex,
	onto EffectiveOntology,
	state SpaceState,
	claim Claim,
	canon MentionResolution,
) {
	if isSchemaBindingPredicate(claim.Predicate) {
		return
	}
	term, ok := onto.Terms[claim.Predicate]
	if !ok || len(term.Roles) != len(claim.ArgMentionIDs) {
		return
	}
	entityRoles := claimEntityRoles(claim, term.Roles)
	if len(entityRoles) < 2 {
		return
	}
	for i := range entityRoles {
		for j := range entityRoles {
			if i == j {
				continue
			}
			fromIdx, toIdx := entityRoles[i], entityRoles[j]
			from := canonicalID(canon, claim.ArgMentionIDs[fromIdx])
			to := canonicalID(canon, claim.ArgMentionIDs[toIdx])
			addAdjacencyEdge(adj, state, canon, AdjacencyEdge{
				FromEntity: from, ToEntity: to, Predicate: claim.Predicate,
				FromRoleIdx: fromIdx, ToRoleIdx: toIdx,
			}, term.Roles[fromIdx].EntityKind, term.Roles[toIdx].EntityKind)
		}
	}
}

func claimEntityRoles(claim Claim, roles []RoleDef) []int {
	idx := make([]int, 0, len(roles))
	for i, role := range roles {
		if isScalarRoleKind(role.EntityKind) || slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		if isValidScopedMentionID(claim.ArgMentionIDs[i]) {
			idx = append(idx, i)
		}
	}
	return idx
}

func claimEntityRolesFallback(claim Claim) []int {
	idx := make([]int, 0, len(claim.ArgMentionIDs))
	for i, arg := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) || !isValidScopedMentionID(arg) {
			continue
		}
		idx = append(idx, i)
	}
	return idx
}

func addMentionLinkAdjacency(
	adj *AdjacencyIndex,
	state SpaceState,
	link MentionLink,
	canon MentionResolution,
) {
	if !isValidScopedMentionID(link.LeftMentionID) || !isValidScopedMentionID(link.RightMentionID) {
		return
	}
	left := canonicalID(canon, link.LeftMentionID)
	right := canonicalID(canon, link.RightMentionID)
	leftKind := canonicalMentionEntityKindOr(state, left, mentionEntityKind(state, link.LeftMentionID))
	rightKind := canonicalMentionEntityKindOr(state, right, mentionEntityKind(state, link.RightMentionID))
	addAdjacencyEdge(adj, state, canon, AdjacencyEdge{
		FromEntity: left, ToEntity: right,
		Predicate: "$possibly_same", IsCandidate: true,
	}, leftKind, rightKind)
	addAdjacencyEdge(adj, state, canon, AdjacencyEdge{
		FromEntity: right, ToEntity: left,
		Predicate: "$possibly_same", IsCandidate: true,
	}, rightKind, leftKind)
}

func addAdjacencyEdge(
	adj *AdjacencyIndex,
	state SpaceState,
	canon MentionResolution,
	edge AdjacencyEdge,
	fromKind, toKind string,
) {
	adj.NeighborsByEntity[edge.FromEntity] = append(adj.NeighborsByEntity[edge.FromEntity], edge)
	setEntityKind(adj, edge.FromEntity, canonicalMentionEntityKindOr(state, edge.FromEntity, fromKind))
	setEntityKind(adj, edge.ToEntity, canonicalMentionEntityKindOr(state, edge.ToEntity, toKind))
}

func setEntityKind(adj *AdjacencyIndex, entityID, kind string) {
	if kind == "" {
		return
	}
	if _, ok := adj.EntityKinds[entityID]; !ok {
		adj.EntityKinds[entityID] = kind
	}
}

func mentionEntityKind(state SpaceState, entityID string) string {
	if mention, ok := state.Ledger.Mentions[entityID]; ok {
		return mention.EntityKind
	}
	return ""
}

func canonicalMentionEntityKindOr(state SpaceState, entityID, fallback string) string {
	if kind := mentionEntityKind(state, entityID); kind != "" {
		return kind
	}
	return fallback
}

func finalizeAdjacency(adj *AdjacencyIndex) {
	for _, entityID := range slices.Sorted(maps.Keys(adj.NeighborsByEntity)) {
		edges := adj.NeighborsByEntity[entityID]
		slices.SortFunc(edges, compareAdjacencyEdge)
		edges = slices.Compact(edges)
		adj.NeighborsByEntity[entityID] = edges
		if len(edges) > 0 {
			adj.DegreeByEntity[entityID] = len(edges)
		}
	}
}

func compareAdjacencyEdge(a, b AdjacencyEdge) int {
	if c := cmp.Compare(a.ToEntity, b.ToEntity); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Predicate, b.Predicate); c != 0 {
		return c
	}
	if c := cmp.Compare(a.FromRoleIdx, b.FromRoleIdx); c != 0 {
		return c
	}
	return cmp.Compare(a.ToRoleIdx, b.ToRoleIdx)
}

// SyncCatalogFootprint refreshes the catalog entity footprints for one space.
func SyncCatalogFootprint(cat CatalogState, state SpaceState) CatalogState {
	next := cat.Clone()
	counts := collectSpaceFootprintCounts(cat, state)
	removeSpaceFootprintEntries(next.EntityFootprints, state.SpacePath)
	addSpaceFootprintEntries(next.EntityFootprints, state.SpacePath, counts)
	for entityID, entries := range next.EntityFootprints {
		slices.SortFunc(entries, compareFootprintEntry)
		if len(entries) == 0 {
			delete(next.EntityFootprints, entityID)
			continue
		}
		next.EntityFootprints[entityID] = entries
	}
	syncCatalogEntityIndex(&next, state, counts)
	next.evidenceIndex = buildEvidenceEntityIndex(next.EntityFactIndex)
	next.Generation++
	return next
}

func syncCatalogEntityIndex(next *CatalogState, state SpaceState, counts map[string]map[FootprintLinkKind]int) {
	if next.EntityRegistry == nil {
		next.EntityRegistry = make(map[string]EntityMeta)
	}
	if next.EntityFactIndex == nil {
		next.EntityFactIndex = make(map[string][]FactLocator)
	}
	removeOriginFactLocators(next.EntityFactIndex, state.SpacePath)
	onto := footprintOntology(state)
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	activity := NewLedgerActivityIndex(state.Ledger, 0)
	seenLocators := make(map[string]map[string]struct{})
	for _, claimID := range slices.Sorted(maps.Keys(state.Ledger.Claims)) {
		if !activity.IsClaimActive(claimID) {
			continue
		}
		claim := state.Ledger.Claims[claimID]
		entityIDs := claimCanonicalEntityIDs(claim, onto, canon)
		if len(entityIDs) == 0 {
			continue
		}
		for _, entityID := range entityIDs {
			ensureEntityRegistry(next, entityID, state.SpacePath)
		}
		locator := FactLocator{
			OriginSpacePath: state.SpacePath,
			ClaimID:         claim.ID,
			Predicate:       claim.Predicate,
			Polarity:        claim.Polarity,
			EntityArgIDs:    slices.Clone(entityIDs),
		}
		for _, entityID := range entityIDs {
			appendEntityFactLocator(next, seenLocators, entityID, locator)
		}
	}
	for _, entityID := range slices.Sorted(maps.Keys(counts)) {
		if _, ok := counts[entityID][FootprintNative]; !ok {
			continue
		}
		ensureEntityRegistry(next, entityID, state.SpacePath)
	}
	for entityID, locators := range next.EntityFactIndex {
		slices.SortFunc(locators, func(a, b FactLocator) int {
			return cmp.Compare(factLocatorKey(a), factLocatorKey(b))
		})
		next.EntityFactIndex[entityID] = locators
	}
}

func removeOriginFactLocators(index map[string][]FactLocator, origin string) {
	for entityID, locators := range index {
		kept := make([]FactLocator, 0, len(locators))
		for _, locator := range locators {
			if locator.OriginSpacePath != origin {
				kept = append(kept, locator)
			}
		}
		if len(kept) == 0 {
			delete(index, entityID)
			continue
		}
		index[entityID] = kept
	}
}

func claimCanonicalEntityIDs(claim Claim, onto EffectiveOntology, canon MentionResolution) []string {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	for _, roleIdx := range claimRoleIndexes(claim, onto) {
		if roleIdx < 0 || roleIdx >= len(claim.ArgMentionIDs) {
			continue
		}
		raw := claim.ArgMentionIDs[roleIdx]
		if !isValidScopedMentionID(raw) {
			continue
		}
		entityID := canonicalID(canon, raw)
		if !isValidScopedMentionID(entityID) || seen[entityID] {
			continue
		}
		seen[entityID] = true
		ids = append(ids, entityID)
	}
	slices.Sort(ids)
	return ids
}

func ensureEntityRegistry(next *CatalogState, entityID, spacePath string) {
	if !isValidScopedMentionID(entityID) {
		return
	}
	if _, ok := next.EntityRegistry[entityID]; ok {
		return
	}
	visibility := VisibilityInternal
	if node, ok := next.Spaces[spacePath]; ok && node.DefaultObjectVisibility != "" {
		visibility = node.DefaultObjectVisibility
	}
	meta := EntityMeta{
		EntityID:       entityID,
		OwnerSpacePath: spacePath,
		Visibility:     visibility,
	}
	if node, ok := next.Spaces[spacePath]; ok && node.Archived {
		meta.Archived = true
		meta.ArchivedAtSeq = node.ArchivedAtSeq
		meta.ArchivedBy = node.ArchivedBy
		meta.ArchiveBatchID = node.ArchiveBatchID
		meta.ArchiveMode = node.ArchiveMode
		if meta.ArchiveMode == "" {
			meta.ArchiveMode = ArchiveModeCascade
		}
	} else if !archiveSpaceVisible(*next, spacePath) {
		for _, ancestor := range archiveAncestorChain(spacePath) {
			node, ok := next.Spaces[ancestor]
			if !ok || !node.Archived {
				continue
			}
			meta.Archived = true
			meta.ArchivedAtSeq = node.ArchivedAtSeq
			meta.ArchivedBy = node.ArchivedBy
			meta.ArchiveBatchID = node.ArchiveBatchID
			meta.ArchiveMode = ArchiveModeCascade
			break
		}
	}
	next.EntityRegistry[entityID] = meta
}

func appendEntityFactLocator(
	next *CatalogState,
	seen map[string]map[string]struct{},
	entityID string,
	locator FactLocator,
) {
	existing := next.EntityFactIndex[entityID]
	entitySeen := seen[entityID]
	if entitySeen == nil {
		entitySeen = make(map[string]struct{}, len(existing)+1)
		for _, current := range existing {
			entitySeen[factLocatorKey(current)] = struct{}{}
		}
		seen[entityID] = entitySeen
	}
	key := factLocatorKey(locator)
	if _, dup := entitySeen[key]; dup {
		return
	}
	entitySeen[key] = struct{}{}
	copied := locator
	copied.EntityArgIDs = slices.Clone(locator.EntityArgIDs)
	next.EntityFactIndex[entityID] = append(existing, copied)
}

func collectSpaceFootprintCounts(cat CatalogState, state SpaceState) map[string]map[FootprintLinkKind]int {
	counts := make(map[string]map[FootprintLinkKind]int)
	onto := footprintOntology(state)
	adj := ensureSpaceAdjacency(onto, state)
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	collectNativeFootprint(counts, onto, state, adj, canon, cat)
	return counts
}

func footprintOntology(state SpaceState) EffectiveOntology {
	local := ResolveEffectiveOntology(nil, state.Ontology, nil, "")
	for i := len(state.Revisions) - 1; i >= 0; i-- {
		rev := state.Revisions[i]
		if rev.EffectiveOntology == nil {
			continue
		}
		onto := cloneEffectiveOntology(*rev.EffectiveOntology)
		if onto.Terms == nil {
			onto.Terms = make(map[string]TermDef)
		}
		for name, term := range local.Terms {
			onto.Terms[name] = term
		}
		return onto
	}
	return local
}

func ensureSpaceAdjacency(onto EffectiveOntology, state SpaceState) AdjacencyIndex {
	adj := state.Adjacency
	if adjacencyIsEmpty(adj) {
		return RebuildSpaceAdjacency(onto, state)
	}
	return adj
}

func addFootprintCount(counts map[string]map[FootprintLinkKind]int, entityID string, kind FootprintLinkKind, count int) {
	if !isValidScopedMentionID(entityID) {
		return
	}
	byKind := counts[entityID]
	if byKind == nil {
		byKind = make(map[FootprintLinkKind]int)
		counts[entityID] = byKind
	}
	byKind[kind] += count
}

func collectNativeFootprint(
	counts map[string]map[FootprintLinkKind]int,
	onto EffectiveOntology,
	state SpaceState,
	adj AdjacencyIndex,
	canon MentionResolution,
	cat CatalogState,
) {
	native := make(map[string]bool)
	collectNativeClaimEndpoints(native, onto, state, canon)
	collectNativeMentionFootprints(native, state, canon, cat)
	for entityID := range native {
		addFootprintCount(counts, entityID, FootprintNative, footprintDegree(adj, entityID))
	}
}

func collectNativeClaimEndpoints(
	native map[string]bool,
	onto EffectiveOntology,
	state SpaceState,
	canon MentionResolution,
) {
	for _, claimID := range slices.Sorted(maps.Keys(state.Ledger.Claims)) {
		if !IsClaimActive(state.Ledger, claimID, 0) {
			continue
		}
		claim := state.Ledger.Claims[claimID]
		roleIdxs := claimRoleIndexes(claim, onto)
		for _, roleIdx := range roleIdxs {
			raw := claim.ArgMentionIDs[roleIdx]
			if isValidScopedMentionID(raw) {
				native[canonicalID(canon, raw)] = true
			}
		}
	}
}

func claimRoleIndexes(claim Claim, onto EffectiveOntology) []int {
	term, ok := onto.Terms[claim.Predicate]
	if ok && len(term.Roles) == len(claim.ArgMentionIDs) {
		return claimEntityRoles(claim, term.Roles)
	}
	return claimEntityRolesFallback(claim)
}

func collectNativeMentionFootprints(
	native map[string]bool,
	state SpaceState,
	canon MentionResolution,
	cat CatalogState,
) {
	for _, linkID := range slices.Sorted(maps.Keys(state.Ledger.MentionLinks)) {
		link := state.Ledger.MentionLinks[linkID]
		if link.Kind != MentionPossiblySame || !IsMentionLinkActive(state.Ledger, linkID, 0) {
			continue
		}
		for _, endpoint := range []string{link.LeftMentionID, link.RightMentionID} {
			if !isValidScopedMentionID(endpoint) {
				continue
			}
			if surfaceOnlyMentionUnregistered(state, cat, canon, endpoint) {
				continue
			}
			native[canonicalID(canon, endpoint)] = true
		}
	}
	for _, mentionID := range slices.Sorted(maps.Keys(state.Ledger.Mentions)) {
		mention := state.Ledger.Mentions[mentionID]
		if !isValidScopedMentionID(mentionID) || !IsObservationActive(state.Ledger, mention.ObsID, 0) {
			continue
		}
		if mention.SurfaceOnly && !canonicalMentionExplicitlyRegistered(cat, canon, mentionID) {
			continue
		}
		native[canonicalID(canon, mentionID)] = true
	}
}

func surfaceOnlyMentionUnregistered(
	state SpaceState,
	cat CatalogState,
	canon MentionResolution,
	mentionID string,
) bool {
	mention, ok := state.Ledger.Mentions[mentionID]
	if !ok || !mention.SurfaceOnly {
		return false
	}
	return !canonicalMentionExplicitlyRegistered(cat, canon, mentionID)
}

func canonicalMentionExplicitlyRegistered(cat CatalogState, canon MentionResolution, mentionID string) bool {
	meta, ok := cat.EntityRegistry[canonicalID(canon, mentionID)]
	return ok && meta.ObjectKind != ""
}

func footprintDegree(adj AdjacencyIndex, entityID string) int {
	edges := adj.NeighborsByEntity[entityID]
	if len(edges) > 0 {
		confirmed := 0
		for _, edge := range edges {
			if edge.IsCandidate || edge.Predicate == "$possibly_same" {
				continue
			}
			confirmed++
		}
		return confirmed
	}
	return adj.DegreeByEntity[entityID]
}

func displayedFootprintDegree(adj AdjacencyIndex, entityID string) int {
	edges := adj.NeighborsByEntity[entityID]
	if len(edges) > 0 {
		return len(edges)
	}
	return adj.DegreeByEntity[entityID]
}

func removeSpaceFootprintEntries(footprints map[string][]FootprintEntry, spacePath string) {
	for entityID, entries := range footprints {
		kept := entries[:0]
		for _, entry := range entries {
			if entry.SpacePath != spacePath {
				kept = append(kept, entry)
			}
		}
		if len(kept) == 0 {
			delete(footprints, entityID)
			continue
		}
		footprints[entityID] = kept
	}
}

func addSpaceFootprintEntries(
	footprints map[string][]FootprintEntry,
	spacePath string,
	counts map[string]map[FootprintLinkKind]int,
) {
	precedence := []FootprintLinkKind{FootprintNative}
	for entityID, byKind := range counts {
		for _, kind := range precedence {
			if _, ok := byKind[kind]; !ok {
				continue
			}
			footprints[entityID] = append(footprints[entityID], FootprintEntry{
				SpacePath: spacePath, LinkKind: kind, EdgeCount: byKind[kind],
			})
			break
		}
	}
}

func compareFootprintEntry(a, b FootprintEntry) int {
	if c := cmp.Compare(a.SpacePath, b.SpacePath); c != 0 {
		return c
	}
	return cmp.Compare(string(a.LinkKind), string(b.LinkKind))
}
