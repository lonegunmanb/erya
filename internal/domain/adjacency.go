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
	FootprintNative          FootprintLinkKind = "NATIVE"
	FootprintHoistedBaseline FootprintLinkKind = "HOISTED_BASELINE"
	FootprintSymlinkRO       FootprintLinkKind = "SYMLINK_RO"
	FootprintSymlinkRW       FootprintLinkKind = "SYMLINK_RW"
)

// FootprintEntry records one space where an entity is visible.
type FootprintEntry struct {
	SpacePath string            `json:"space_path"`
	LinkKind  FootprintLinkKind `json:"link_kind"`
	EdgeCount int               `json:"edge_count"`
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
	adj.BaselineCovered = addBaselineFactsAdjacency(&adj, onto, state, canon)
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

func withBaselineRoleMetadata(onto EffectiveOntology, fact BaselineFact) BaselineFact {
	if _, _, ok := durableRoleMetadata(fact); ok {
		return fact
	}
	term, ok := onto.Terms[fact.Predicate]
	if !ok {
		return fact
	}
	indexes, kinds := roleMetadataFromTerm(term, len(fact.Args))
	if len(indexes) == 0 {
		return fact
	}
	fact.EntityRoleIndexes = slices.Clone(indexes)
	fact.EntityRoleKinds = slices.Clone(kinds)
	return fact
}

func durableRoleMetadata(fact BaselineFact) ([]int, []string, bool) {
	if len(fact.EntityRoleIndexes) == 0 || len(fact.EntityRoleIndexes) != len(fact.EntityRoleKinds) {
		return nil, nil, false
	}
	for _, idx := range fact.EntityRoleIndexes {
		if idx < 0 || idx >= len(fact.Args) {
			return nil, nil, false
		}
	}
	return fact.EntityRoleIndexes, fact.EntityRoleKinds, true
}

func roleMetadataFromTerm(term TermDef, argCount int) ([]int, []string) {
	if len(term.Roles) != argCount {
		return nil, nil
	}
	indexes, kinds := make([]int, 0, len(term.Roles)), make([]string, 0, len(term.Roles))
	for idx, role := range term.Roles {
		if isScalarRoleKind(role.EntityKind) {
			continue
		}
		indexes = append(indexes, idx)
		kinds = append(kinds, role.EntityKind)
	}
	return indexes, kinds
}

func addClaimAdjacency(
	adj *AdjacencyIndex,
	onto EffectiveOntology,
	state SpaceState,
	claim Claim,
	canon MentionResolution,
) {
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

func addBaselineFactsAdjacency(
	adj *AdjacencyIndex,
	onto EffectiveOntology,
	state SpaceState,
	canon MentionResolution,
) bool {
	facts := EffectiveBaselineFacts(state)
	if len(facts) == 0 {
		return false
	}
	covered := true
	for _, fact := range facts {
		if !baselineFactCovered(onto, fact) {
			covered = false
		}
		indexes, kinds := baselineRoleMetadata(fact, onto)
		if len(indexes) < 2 {
			continue
		}
		addPairwiseFactEdges(adj, state, canon, fact, indexes, kinds)
	}
	return covered
}

func baselineFactCovered(onto EffectiveOntology, fact BaselineFact) bool {
	if _, _, ok := durableRoleMetadata(fact); ok {
		return true
	}
	term, ok := onto.Terms[fact.Predicate]
	return ok && len(term.Roles) == len(fact.Args)
}

func addPairwiseFactEdges(
	adj *AdjacencyIndex,
	state SpaceState,
	canon MentionResolution,
	fact BaselineFact,
	indexes []int,
	kinds []string,
) {
	for i := range indexes {
		for j := range indexes {
			if i == j {
				continue
			}
			fromIdx, toIdx := indexes[i], indexes[j]
			if fromIdx >= len(fact.Args) || toIdx >= len(fact.Args) {
				continue
			}
			rawFrom, rawTo := fact.Args[fromIdx], fact.Args[toIdx]
			if !isValidScopedMentionID(rawFrom) || !isValidScopedMentionID(rawTo) {
				continue
			}
			addAdjacencyEdge(adj, state, canon, AdjacencyEdge{
				FromEntity:  canonicalID(canon, rawFrom),
				ToEntity:    canonicalID(canon, rawTo),
				Predicate:   fact.Predicate,
				FromRoleIdx: fromIdx,
				ToRoleIdx:   toIdx,
			}, roleKindAt(kinds, i), roleKindAt(kinds, j))
		}
	}
}

func roleKindAt(kinds []string, idx int) string {
	if idx >= 0 && idx < len(kinds) {
		return kinds[idx]
	}
	return ""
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
	counts := collectSpaceFootprintCounts(next, state)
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
		if counts[entityID][FootprintNative] == 0 {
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
	next.EntityRegistry[entityID] = EntityMeta{
		EntityID:       entityID,
		OwnerSpacePath: spacePath,
		Visibility:     VisibilityInternal,
	}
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
	collectNativeFootprint(counts, onto, state, adj, canon)
	collectBaselineFootprint(counts, onto, state, canon)
	collectSymlinkFootprints(counts, cat, onto, state, canon)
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
	if adjacencyIsEmpty(adj) || (hasEffectiveBaselineFacts(state) && !adj.BaselineCovered) {
		return RebuildSpaceAdjacency(onto, state)
	}
	return adj
}

func hasEffectiveBaselineFacts(state SpaceState) bool {
	return len(state.InheritedBaseline) > 0 || len(state.SymlinkProjections) > 0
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
) {
	native := make(map[string]bool)
	collectNativeClaimEndpoints(native, onto, state, canon)
	collectNativeMentionFootprints(native, state, canon)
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

func collectNativeMentionFootprints(native map[string]bool, state SpaceState, canon MentionResolution) {
	for _, linkID := range slices.Sorted(maps.Keys(state.Ledger.MentionLinks)) {
		link := state.Ledger.MentionLinks[linkID]
		if link.Kind != MentionPossiblySame || !IsMentionLinkActive(state.Ledger, linkID, 0) {
			continue
		}
		if isValidScopedMentionID(link.LeftMentionID) {
			native[canonicalID(canon, link.LeftMentionID)] = true
		}
		if isValidScopedMentionID(link.RightMentionID) {
			native[canonicalID(canon, link.RightMentionID)] = true
		}
	}
	for _, mentionID := range slices.Sorted(maps.Keys(state.Ledger.Mentions)) {
		mention := state.Ledger.Mentions[mentionID]
		if isValidScopedMentionID(mentionID) && IsObservationActive(state.Ledger, mention.ObsID, 0) {
			native[canonicalID(canon, mentionID)] = true
		}
	}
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

func baselineRoleMetadata(fact BaselineFact, onto EffectiveOntology) ([]int, []string) {
	if indexes, kinds, ok := durableRoleMetadata(fact); ok {
		return indexes, kinds
	}
	if term, ok := onto.Terms[fact.Predicate]; ok {
		if indexes, kinds := roleMetadataFromTerm(term, len(fact.Args)); len(indexes) > 0 {
			return indexes, kinds
		}
	}
	return nil, nil
}

// BaselineFactEntityRoleIndexes resolves entity-bearing argument positions
// from durable baseline role metadata or the effective ontology. Unknown
// predicates fail closed so scalar literals never masquerade as entity IDs.
func BaselineFactEntityRoleIndexes(fact BaselineFact, onto EffectiveOntology) []int {
	indexes, kinds := baselineRoleMetadata(fact, onto)
	if len(indexes) == 0 {
		return nil
	}
	out := make([]int, 0, len(indexes))
	for i, idx := range indexes {
		if i < len(kinds) && isScalarRoleKind(kinds[i]) {
			continue
		}
		out = append(out, idx)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func collectBaselineFootprint(
	counts map[string]map[FootprintLinkKind]int,
	onto EffectiveOntology,
	state SpaceState,
	canon MentionResolution,
) {
	for _, fact := range state.InheritedBaseline {
		collectFactFootprint(counts, onto, canon, fact, FootprintHoistedBaseline)
	}
}

func collectSymlinkFootprints(
	counts map[string]map[FootprintLinkKind]int,
	cat CatalogState,
	onto EffectiveOntology,
	state SpaceState,
	canon MentionResolution,
) {
	for _, linkID := range slices.Sorted(maps.Keys(state.SymlinkProjections)) {
		kind := FootprintSymlinkRO
		if link, ok := cat.Symlinks[linkID]; ok && link.Mode == SymlinkRW {
			kind = FootprintSymlinkRW
		}
		for _, fact := range state.SymlinkProjections[linkID] {
			collectFactFootprint(counts, onto, canon, fact, kind)
		}
	}
}

func collectFactFootprint(
	counts map[string]map[FootprintLinkKind]int,
	onto EffectiveOntology,
	canon MentionResolution,
	fact BaselineFact,
	kind FootprintLinkKind,
) {
	indexes, _ := baselineRoleMetadata(fact, onto)
	for _, idx := range indexes {
		if idx < 0 || idx >= len(fact.Args) {
			continue
		}
		raw := fact.Args[idx]
		if !isValidScopedMentionID(raw) {
			continue
		}
		addFootprintCount(counts, canonicalID(canon, raw), kind, 1)
	}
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
	precedence := []FootprintLinkKind{
		FootprintNative, FootprintHoistedBaseline, FootprintSymlinkRW, FootprintSymlinkRO,
	}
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
