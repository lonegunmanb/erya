package domain

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	DefaultSuperNodeDegreeThreshold = 50
	DefaultMaxPreviewHops           = 2
)

type HoistRecommendation string

const (
	RecommendKeepLocal            HoistRecommendation = "KEEP_LOCAL"
	RecommendCreateSymlink        HoistRecommendation = "CREATE_SYMLINK"
	RecommendHoistToLCA           HoistRecommendation = "HOIST_TO_LCA"
	RecommendBlockedByPermissions HoistRecommendation = "BLOCKED_BY_RESTRICTED_REFS"
)

type GraphPreviewReq struct {
	EntityID                 string `json:"entity_id"`
	MaxHops                  int    `json:"max_hops,omitempty"`
	SuperNodeDegreeThreshold int    `json:"super_node_degree_threshold,omitempty"`
}

type GraphNode struct {
	EntityID        string   `json:"entity_id"`
	EntityKind      string   `json:"entity_kind,omitempty"`
	VisibleSpaces   []string `json:"visible_spaces"`
	TotalDegree     int      `json:"total_degree"`
	FoldedSuperNode bool     `json:"folded_super_node,omitempty"`
}

type GraphEdge struct {
	SpacePath   string `json:"space_path"`
	FromEntity  string `json:"from_entity"`
	ToEntity    string `json:"to_entity"`
	Predicate   string `json:"predicate"`
	IsCandidate bool   `json:"is_candidate,omitempty"`
}

type GraphPreviewResp struct {
	RootEntityID                 string              `json:"root_entity_id"`
	Nodes                        []GraphNode         `json:"nodes"`
	Edges                        []GraphEdge         `json:"edges"`
	VisibleFootprints            []FootprintEntry    `json:"visible_footprints"`
	RestrictedRefs               int                 `json:"restricted_refs"`
	HoistBlockedByRestrictedRefs bool                `json:"hoist_blocked_by_restricted_refs"`
	RecommendedLCA               string              `json:"recommended_lca,omitempty"`
	AffectedSiblingSpaces        int                 `json:"affected_sibling_spaces"`
	Recommendation               HoistRecommendation `json:"recommendation"`
}

// PreviewEntityGraph builds a bounded, readable-only graph preview and hoist advice.
func PreviewEntityGraph(
	cat CatalogState,
	spaces map[string]SpaceState,
	principal protocol.CallerPrincipal,
	req GraphPreviewReq,
) (GraphPreviewResp, error) {
	if err := principal.Validate(); err != nil {
		return GraphPreviewResp{}, fmt.Errorf("graph preview: %w", err)
	}
	if req.EntityID == "" || strings.TrimSpace(req.EntityID) == "" {
		return GraphPreviewResp{}, fmt.Errorf("%w: blank entity_id", ErrEntityNotFound)
	}
	visibleFootprints, restrictedCount := splitEntityFootprints(cat, principal, cat.EntityFootprints[req.EntityID])
	if len(visibleFootprints) == 0 {
		return GraphPreviewResp{}, ErrEntityNotFound
	}
	builder := newGraphBuilder(cat, spaces, principal, visibleFootprints, req)
	visibleSpaces := uniqueFootprintSpaces(visibleFootprints)
	rec, err := recommendHoist(cat, principal, visibleSpaces, restrictedCount)
	if err != nil {
		return GraphPreviewResp{}, err
	}
	nodes, edges := buildGraphPreview(builder, req.EntityID)
	return GraphPreviewResp{
		RootEntityID:                 req.EntityID,
		Nodes:                        nodes,
		Edges:                        edges,
		VisibleFootprints:            visibleFootprints,
		RestrictedRefs:               restrictedCount,
		HoistBlockedByRestrictedRefs: restrictedCount > 0,
		RecommendedLCA:               rec.lca,
		AffectedSiblingSpaces:        rec.affectedSiblings,
		Recommendation:               rec.recommendation,
	}, nil
}

func splitEntityFootprints(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	entries []FootprintEntry,
) ([]FootprintEntry, int) {
	visible := make([]FootprintEntry, 0, len(entries))
	restricted := 0
	for _, entry := range entries {
		perm, err := EffectivePermissions(cat, principal, entry.SpacePath)
		if err == nil && perm.Has(PermRead) {
			visible = append(visible, entry)
			continue
		}
		restricted++
	}
	slices.SortFunc(visible, compareFootprintEntry)
	return visible, restricted
}

func uniqueFootprintSpaces(footprints []FootprintEntry) []string {
	spaces := make([]string, 0, len(footprints))
	for _, fp := range footprints {
		if !slices.Contains(spaces, fp.SpacePath) {
			spaces = append(spaces, fp.SpacePath)
		}
	}
	slices.Sort(spaces)
	return spaces
}

type hoistAdvice struct {
	lca              string
	affectedSiblings int
	recommendation   HoistRecommendation
}

func recommendHoist(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	visibleSpaces []string,
	restrictedCount int,
) (hoistAdvice, error) {
	if restrictedCount > 0 {
		return hoistAdvice{recommendation: RecommendBlockedByPermissions}, nil
	}
	if len(visibleSpaces) == 1 {
		return hoistAdvice{lca: visibleSpaces[0], recommendation: RecommendKeepLocal}, nil
	}
	lca, err := LowestCommonAncestor(visibleSpaces)
	if err != nil {
		return hoistAdvice{}, fmt.Errorf("graph preview: %w", err)
	}
	affected := countAffectedSiblings(cat, principal, lca, visibleSpaces)
	if lca == "/" && affected >= 3 {
		return hoistAdvice{lca: lca, affectedSiblings: affected, recommendation: RecommendCreateSymlink}, nil
	}
	return hoistAdvice{lca: lca, affectedSiblings: affected, recommendation: RecommendHoistToLCA}, nil
}

func countAffectedSiblings(
	cat CatalogState,
	principal protocol.CallerPrincipal,
	lca string,
	visibleSpaces []string,
) int {
	count := 0
	for spacePath := range cat.Spaces {
		if !IsStrictAncestor(lca, spacePath) || slices.Contains(visibleSpaces, spacePath) {
			continue
		}
		perm, err := EffectivePermissions(cat, principal, spacePath)
		if err == nil && perm.Has(PermRead) {
			count++
		}
	}
	return count
}

type graphBuilder struct {
	cat           CatalogState
	principal     protocol.CallerPrincipal
	states        map[string]SpaceState
	adjBySpace    map[string]AdjacencyIndex
	readCache     map[string]bool
	readableCache map[string][]string
	discovered    map[string]map[string]bool
	rootSpaces    []string
	threshold     int
	hops          int
	root          string
	nodes         map[string]bool
	edges         []GraphEdge
	expanded      map[string]bool
}

func newGraphBuilder(
	cat CatalogState,
	spaces map[string]SpaceState,
	principal protocol.CallerPrincipal,
	visibleFootprints []FootprintEntry,
	req GraphPreviewReq,
) *graphBuilder {
	threshold := req.SuperNodeDegreeThreshold
	if threshold <= 0 {
		threshold = DefaultSuperNodeDegreeThreshold
	}
	hops := req.MaxHops
	if hops <= 0 {
		hops = DefaultMaxPreviewHops
	}
	if hops > DefaultMaxPreviewHops {
		hops = DefaultMaxPreviewHops
	}
	b := &graphBuilder{
		cat:           cat,
		principal:     principal,
		states:        spaces,
		adjBySpace:    make(map[string]AdjacencyIndex),
		readCache:     make(map[string]bool),
		readableCache: make(map[string][]string),
		discovered:    make(map[string]map[string]bool),
		rootSpaces:    uniqueFootprintSpaces(visibleFootprints),
		threshold:     threshold,
		hops:          hops,
		root:          req.EntityID,
		nodes:         make(map[string]bool),
		expanded:      make(map[string]bool),
	}
	for _, path := range b.rootSpaces {
		b.readCache[path] = true
	}
	return b
}

func graphBuilderReadablePath(b *graphBuilder, path string) bool {
	if readable, ok := b.readCache[path]; ok {
		return readable
	}
	perm, err := EffectivePermissions(b.cat, b.principal, path)
	readable := err == nil && perm.Has(PermRead)
	b.readCache[path] = readable
	return readable
}

func graphBuilderReadableFootprintSpaces(b *graphBuilder, entityID string) []string {
	if cached, ok := b.readableCache[entityID]; ok {
		return cached
	}
	spaces := make([]string, 0)
	for _, entry := range b.cat.EntityFootprints[entityID] {
		if !graphBuilderReadablePath(b, entry.SpacePath) {
			continue
		}
		if !slices.Contains(spaces, entry.SpacePath) {
			spaces = append(spaces, entry.SpacePath)
		}
	}
	slices.Sort(spaces)
	b.readableCache[entityID] = spaces
	return spaces
}

func graphBuilderAddDiscovered(b *graphBuilder, entityID, path string) {
	if b.discovered[entityID] == nil {
		b.discovered[entityID] = make(map[string]bool)
	}
	b.discovered[entityID][path] = true
}

func graphBuilderCandidateSpaces(b *graphBuilder, entityID string) []string {
	if entityID == b.root && len(b.rootSpaces) > 0 {
		spaces := slices.Clone(b.rootSpaces)
		for path := range b.discovered[entityID] {
			if graphBuilderReadablePath(b, path) && !slices.Contains(spaces, path) {
				spaces = append(spaces, path)
			}
		}
		slices.Sort(spaces)
		return spaces
	}
	spaces := graphBuilderReadableFootprintSpaces(b, entityID)
	for path := range b.discovered[entityID] {
		if !graphBuilderReadablePath(b, path) {
			continue
		}
		if !slices.Contains(spaces, path) {
			spaces = append(spaces, path)
		}
	}
	slices.Sort(spaces)
	return spaces
}

func graphBuilderEnsureAdjacency(b *graphBuilder, path string) AdjacencyIndex {
	if adj, ok := b.adjBySpace[path]; ok {
		return adj
	}
	state, ok := b.states[path]
	if !ok {
		return newAdjacencyIndex()
	}
	adj := state.Adjacency
	if adjacencyIsEmpty(adj) || (hasEffectiveBaselineFacts(state) && !adj.BaselineCovered) {
		adj = RebuildSpaceAdjacency(spaceEffectiveOntology(b.cat, b.states, path, state), state)
	}
	b.adjBySpace[path] = adj
	return adj
}

func spaceEffectiveOntology(
	cat CatalogState,
	spaces map[string]SpaceState,
	path string,
	state SpaceState,
) EffectiveOntology {
	onto := baseSpaceEffectiveOntology(spaces, path, state)
	mergeMissingTerms(&onto, footprintOntology(state))
	for _, linkID := range slices.Sorted(maps.Keys(state.SymlinkProjections)) {
		link, ok := cat.Symlinks[linkID]
		if !ok {
			continue
		}
		hostState, ok := spaces[link.HostSpacePath]
		if !ok {
			continue
		}
		hostOnto := baseSpaceEffectiveOntology(spaces, link.HostSpacePath, hostState)
		mergeMissingTerms(&hostOnto, footprintOntology(hostState))
		mergeMissingTerms(&onto, hostOnto)
	}
	return onto
}

func baseSpaceEffectiveOntology(spaces map[string]SpaceState, path string, state SpaceState) EffectiveOntology {
	chain, err := AncestorChain(path)
	if err != nil {
		return ResolveEffectiveOntology(nil, state.Ontology, nil, "")
	}
	layers := make([]OntologyLayer, 0, len(chain))
	for _, ancestor := range chain {
		if ancestor == path {
			continue
		}
		if ancestorState, ok := spaces[ancestor]; ok {
			layers = append(layers, ancestorState.Ontology)
		}
	}
	return ResolveEffectiveOntology(layers, state.Ontology, nil, "")
}

func mergeMissingTerms(dst *EffectiveOntology, src EffectiveOntology) {
	if len(src.Terms) == 0 {
		return
	}
	if dst.Terms == nil {
		dst.Terms = make(map[string]TermDef)
	}
	for name, term := range src.Terms {
		if _, ok := dst.Terms[name]; !ok {
			dst.Terms[name] = term
		}
	}
}

func buildGraphPreview(b *graphBuilder, root string) ([]GraphNode, []GraphEdge) {
	b.root = root
	b.nodes[root] = true
	rootEdges := graphBuilderNeighborEdges(b, root)
	if graphBuilderTotalDegree(b, root) > b.threshold && len(rootEdges) > b.threshold {
		rootEdges = rootEdges[:b.threshold]
	}
	for _, edge := range rootEdges {
		b.edges = append(b.edges, edge)
		b.nodes[edge.ToEntity] = true
	}
	if b.hops >= 2 {
		for _, edge := range rootEdges {
			if graphBuilderTotalDegree(b, edge.ToEntity) <= b.threshold {
				graphBuilderExpand(b, edge.ToEntity, 1)
			}
		}
	}
	return graphBuilderFinishNodes(b), graphBuilderFinishEdges(b)
}

func graphBuilderExpand(b *graphBuilder, entityID string, depth int) {
	if depth >= b.hops || b.expanded[entityID] {
		return
	}
	b.expanded[entityID] = true
	if graphBuilderTotalDegree(b, entityID) > b.threshold {
		return
	}
	edges := graphBuilderNeighborEdges(b, entityID)
	for _, edge := range edges {
		b.edges = append(b.edges, edge)
		b.nodes[edge.ToEntity] = true
	}
	if depth+1 >= b.hops {
		return
	}
	for _, edge := range edges {
		if graphBuilderTotalDegree(b, edge.ToEntity) <= b.threshold {
			graphBuilderExpand(b, edge.ToEntity, depth+1)
		}
	}
}

func graphBuilderNeighborEdges(b *graphBuilder, entityID string) []GraphEdge {
	edges := make([]GraphEdge, 0)
	for _, path := range graphBuilderCandidateSpaces(b, entityID) {
		if _, ok := b.states[path]; !ok {
			continue
		}
		adj := graphBuilderEnsureAdjacency(b, path)
		for _, edge := range adj.NeighborsByEntity[entityID] {
			graphBuilderAddDiscovered(b, edge.ToEntity, path)
			edges = append(edges, GraphEdge{
				SpacePath: path, FromEntity: entityID, ToEntity: edge.ToEntity,
				Predicate: edge.Predicate, IsCandidate: edge.IsCandidate,
			})
		}
	}
	slices.SortFunc(edges, compareGraphEdge)
	return slices.Compact(edges)
}

func graphBuilderTotalDegree(b *graphBuilder, entityID string) int {
	total := 0
	for _, path := range graphBuilderCandidateSpaces(b, entityID) {
		if _, ok := b.states[path]; !ok {
			continue
		}
		adj := graphBuilderEnsureAdjacency(b, path)
		total += footprintDegree(adj, entityID)
	}
	return total
}

func graphBuilderVisibleSpaces(b *graphBuilder, entityID string) []string {
	spaces := slices.Clone(graphBuilderReadableFootprintSpaces(b, entityID))
	if entityID == b.root {
		spaces = append(spaces, b.rootSpaces...)
	}
	for path := range b.discovered[entityID] {
		if graphBuilderReadablePath(b, path) {
			spaces = append(spaces, path)
		}
	}
	slices.Sort(spaces)
	return slices.Compact(spaces)
}

func graphBuilderEntityKind(b *graphBuilder, entityID string) string {
	for _, path := range graphBuilderCandidateSpaces(b, entityID) {
		adj := graphBuilderEnsureAdjacency(b, path)
		if kind := adj.EntityKinds[entityID]; kind != "" {
			return kind
		}
		if kind := stateMentionEntityKind(b.states[path], entityID); kind != "" {
			return kind
		}
	}
	return ""
}

func stateMentionEntityKind(state SpaceState, entityID string) string {
	if kind := mentionEntityKind(state, entityID); kind != "" {
		return kind
	}
	canon := ResolveCanonicalMentions(state.Ledger, 0)
	for _, raw := range slices.Sorted(maps.Keys(canon.CanonicalByMention)) {
		if canon.CanonicalByMention[raw] != entityID {
			continue
		}
		if kind := mentionEntityKind(state, raw); kind != "" {
			return kind
		}
	}
	return ""
}

func graphBuilderFinishNodes(b *graphBuilder) []GraphNode {
	ids := make([]string, 0, len(b.nodes))
	for id := range b.nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	nodes := make([]GraphNode, 0, len(ids))
	for _, id := range ids {
		degree := graphBuilderTotalDegree(b, id)
		nodes = append(nodes, GraphNode{
			EntityID:        id,
			EntityKind:      graphBuilderEntityKind(b, id),
			VisibleSpaces:   graphBuilderVisibleSpaces(b, id),
			TotalDegree:     degree,
			FoldedSuperNode: degree > b.threshold,
		})
	}
	return nodes
}

func graphBuilderFinishEdges(b *graphBuilder) []GraphEdge {
	slices.SortFunc(b.edges, compareGraphEdge)
	return slices.Compact(b.edges)
}

func compareGraphEdge(a, b GraphEdge) int {
	if c := cmp.Compare(a.SpacePath, b.SpacePath); c != 0 {
		return c
	}
	if c := cmp.Compare(a.FromEntity, b.FromEntity); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ToEntity, b.ToEntity); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Predicate, b.Predicate); c != 0 {
		return c
	}
	if a.IsCandidate == b.IsCandidate {
		return 0
	}
	if a.IsCandidate {
		return 1
	}
	return -1
}
