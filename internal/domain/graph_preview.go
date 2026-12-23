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
	RecommendBlockedByPermissions HoistRecommendation = "BLOCKED_BY_RESTRICTED_REFS"
)

type GraphPreviewReq struct {
	EntityID                 string `json:"entity_id"`
	MaxHops                  int    `json:"max_hops,omitempty"`
	SuperNodeDegreeThreshold int    `json:"super_node_degree_threshold,omitempty"`
	IncludeNonActiveLinks    bool   `json:"include_non_active_links,omitempty"`
}

type GraphNode struct {
	EntityID        string     `json:"entity_id"`
	EntityKind      string     `json:"entity_kind,omitempty"`
	VisibleSpaces   []string   `json:"visible_spaces"`
	TotalDegree     int        `json:"total_degree"`
	FoldedSuperNode bool       `json:"folded_super_node,omitempty"`
	Opaque          bool       `json:"opaque,omitempty"`
	Label           string     `json:"label,omitempty"`
	Visibility      Visibility `json:"visibility,omitempty"`
}

type GraphEdge struct {
	SpacePath            string          `json:"space_path"`
	FromEntity           string          `json:"from_entity"`
	ToEntity             string          `json:"to_entity"`
	Predicate            string          `json:"predicate"`
	IsCandidate          bool            `json:"is_candidate,omitempty"`
	LinkID               string          `json:"link_id,omitempty"`
	LinkVersion          uint64          `json:"link_version,omitempty"`
	LinkStatus           PeerLinkStatus  `json:"link_status,omitempty"`
	PendingSide          PeerReviewSide  `json:"pending_side,omitempty"`
	EpistemicStatus      EpistemicStatus `json:"epistemic_status,omitempty"`
	RootObsIDs           []string        `json:"root_obs_ids,omitempty"`
	SupportingRootObsIDs []string        `json:"supporting_root_obs_ids,omitempty"`
	RefutingRootObsIDs   []string        `json:"refuting_root_obs_ids,omitempty"`
	relationKey          string
	claimID              string
	originSpace          string
	hasSupportFact       bool
	hasRefuteFact        bool
	orientationStable    bool
}

type GraphClaimNode struct {
	ClaimID         string          `json:"claim_id"`
	Predicate       string          `json:"predicate"`
	EntityID        string          `json:"entity_id,omitempty"`
	Args            []string        `json:"args,omitempty"`
	Polarity        Polarity        `json:"polarity,omitempty"`
	EpistemicStatus EpistemicStatus `json:"epistemic_status,omitempty"`
	RootObsIDs      []string        `json:"root_obs_ids,omitempty"`
	SpacePath       string          `json:"space_path,omitempty"`
}

type GraphObservationNode struct {
	ObsID         string           `json:"obs_id"`
	SpacePath     string           `json:"space_path,omitempty"`
	SourceID      string           `json:"source_id,omitempty"`
	SourceKind    SourceKind       `json:"source_kind,omitempty"`
	Excerpt       string           `json:"excerpt,omitempty"`
	EntityID      string           `json:"entity_id,omitempty"`
	ClaimID       string           `json:"claim_id,omitempty"`
	Title         string           `json:"title,omitempty"`
	BlobID        string           `json:"blob_id,omitempty"`
	ExternalURL   string           `json:"external_url,omitempty"`
	MediaCategory string           `json:"media_category,omitempty"`
	Timestamps    []MediaTimestamp `json:"timestamps,omitempty"`
}

type GraphPreviewResp struct {
	RootEntityID                 string                 `json:"root_entity_id"`
	Nodes                        []GraphNode            `json:"nodes"`
	Edges                        []GraphEdge            `json:"edges"`
	StandaloneClaims             []GraphClaimNode       `json:"standalone_claims,omitempty"`
	Observations                 []GraphObservationNode `json:"observations,omitempty"`
	VisibleFootprints            []FootprintEntry       `json:"visible_footprints"`
	RestrictedRefs               int                    `json:"restricted_refs"`
	HoistBlockedByRestrictedRefs bool                   `json:"hoist_blocked_by_restricted_refs"`
	RecommendedLCA               string                 `json:"recommended_lca,omitempty"`
	AffectedSiblingSpaces        int                    `json:"affected_sibling_spaces"`
	Recommendation               HoistRecommendation    `json:"recommendation"`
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
	if meta, ok := cat.EntityRegistry[req.EntityID]; ok &&
		(meta.Archived || !archiveSpaceVisible(cat, meta.OwnerSpacePath)) {
		return GraphPreviewResp{}, ErrEntityNotFound
	}
	visibleFootprints, restrictedCount := splitEntityFootprints(cat, principal, cat.EntityFootprints[req.EntityID])
	if len(visibleFootprints) == 0 {
		return GraphPreviewResp{}, ErrEntityNotFound
	}
	builder := newGraphBuilder(cat, spaces, principal, visibleFootprints, req)
	visibleSpaces := uniqueFootprintSpaces(visibleFootprints)
	rec, err := recommendHoist(cat, visibleSpaces, restrictedCount)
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
		if !archiveSpaceVisible(cat, entry.SpacePath) {
			continue
		}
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

func recommendHoist(cat CatalogState, visibleSpaces []string, restrictedCount int) (hoistAdvice, error) {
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
	affected := countAffectedSiblings(cat, lca, visibleSpaces)
	return hoistAdvice{lca: lca, affectedSiblings: affected, recommendation: RecommendKeepLocal}, nil
}

func countAffectedSiblings(cat CatalogState, lca string, visibleSpaces []string) int {
	count := 0
	for spacePath, node := range cat.Spaces {
		if node.Archived || !archiveSpaceVisible(cat, spacePath) {
			continue
		}
		if IsStrictAncestor(lca, spacePath) && !slices.Contains(visibleSpaces, spacePath) {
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
	if !archiveSpaceVisible(b.cat, path) {
		b.readCache[path] = false
		return false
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
	if adjacencyIsEmpty(adj) {
		onto := baseSpaceEffectiveOntology(b.states, path, state)
		mergeMissingTerms(&onto, footprintOntology(state))
		adj = RebuildSpaceAdjacency(onto, state)
	}
	b.adjBySpace[path] = adj
	return adj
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
		if !archiveSpaceVisible(b.cat, path) {
			continue
		}
		adj := graphBuilderEnsureAdjacency(b, path)
		for _, edge := range adj.NeighborsByEntity[entityID] {
			if !entityActiveInCatalog(b.cat, edge.ToEntity) || !entityActiveInCatalog(b.cat, entityID) {
				continue
			}
			graphBuilderAddDiscovered(b, edge.ToEntity, path)
			edges = append(edges, GraphEdge{
				SpacePath: path, FromEntity: entityID, ToEntity: edge.ToEntity,
				Predicate: edge.Predicate, IsCandidate: edge.IsCandidate,
			})
		}
	}
	slices.SortFunc(edges, compareGraphEdge)
	return compactGraphEdges(edges)
}

func graphBuilderTotalDegree(b *graphBuilder, entityID string) int {
	total := 0
	for _, path := range graphBuilderCandidateSpaces(b, entityID) {
		if _, ok := b.states[path]; !ok {
			continue
		}
		adj := graphBuilderEnsureAdjacency(b, path)
		total += displayedFootprintDegree(adj, entityID)
	}
	return total
}

func graphBuilderVisibleSpaces(b *graphBuilder, entityID string) []string {
	spaces := slices.Clone(graphBuilderReadableFootprintSpaces(b, entityID))
	if entityID == b.root {
		spaces = append(spaces, b.rootSpaces...)
	}
	for path := range b.discovered[entityID] {
		if graphBuilderReadablePath(b, path) && archiveSpaceVisible(b.cat, path) {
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
	return compactGraphEdges(b.edges)
}

func compactGraphEdges(edges []GraphEdge) []GraphEdge {
	if len(edges) < 2 {
		return edges
	}
	out := edges[:1]
	for _, edge := range edges[1:] {
		if compareGraphEdge(out[len(out)-1], edge) != 0 {
			out = append(out, edge)
		}
	}
	return out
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
	if c := cmp.Compare(a.LinkID, b.LinkID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.LinkStatus, b.LinkStatus); c != 0 {
		return c
	}
	if c := cmp.Compare(a.LinkVersion, b.LinkVersion); c != 0 {
		return c
	}
	if c := cmp.Compare(a.PendingSide, b.PendingSide); c != 0 {
		return c
	}
	if c := cmp.Compare(a.EpistemicStatus, b.EpistemicStatus); c != 0 {
		return c
	}
	if c := comparePreviewStrings(a.RootObsIDs, b.RootObsIDs); c != 0 {
		return c
	}
	if c := comparePreviewStrings(a.SupportingRootObsIDs, b.SupportingRootObsIDs); c != 0 {
		return c
	}
	if c := comparePreviewStrings(a.RefutingRootObsIDs, b.RefutingRootObsIDs); c != 0 {
		return c
	}
	if c := cmp.Compare(a.relationKey, b.relationKey); c != 0 {
		return c
	}
	if c := cmp.Compare(a.originSpace, b.originSpace); c != 0 {
		return c
	}
	if c := cmp.Compare(a.claimID, b.claimID); c != 0 {
		return c
	}
	if a.hasSupportFact != b.hasSupportFact {
		if a.hasSupportFact {
			return 1
		}
		return -1
	}
	if a.hasRefuteFact != b.hasRefuteFact {
		if a.hasRefuteFact {
			return 1
		}
		return -1
	}
	if a.IsCandidate == b.IsCandidate {
		return 0
	}
	if a.IsCandidate {
		return 1
	}
	return -1
}

func comparePreviewStrings(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := cmp.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

type previewV2State struct {
	reader         BoundedGraphReader
	cat            CatalogState
	caller         protocol.CallerPrincipal
	viewer         string
	rootID         string
	req            GraphPreviewReq
	hops           int
	threshold      int
	maxEdges       int
	maxFacts       int
	edgesRead      int
	factsRead      int
	projectedLinks int
	nodes          map[string]GraphNode
	edges          []GraphEdge
	edgeSeen       map[string]bool
	facts          []SignedFactRecord
	factSeen       map[string]bool
	factNodes      map[string]bool
	folded         map[string]bool
	observedDegree map[string]int
}

// PreviewEntityGraphV2 builds a bounded, permission-trimmed graph preview via the
// BoundedGraphReader SPI and replaces unreadable neighbors with zero-information opaque stubs.
func PreviewEntityGraphV2(
	reader BoundedGraphReader,
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	req GraphPreviewReq,
) (GraphPreviewResp, error) {
	if err := caller.Validate(); err != nil {
		return GraphPreviewResp{}, fmt.Errorf("graph preview v2: %w", err)
	}
	if reader == nil {
		return GraphPreviewResp{}, fmt.Errorf("%w: reader is required", ErrInvalidInput)
	}
	viewer, err := NormalizeSpacePath(viewerSpace)
	if err != nil {
		return GraphPreviewResp{}, err
	}
	if _, ok := cat.Spaces[viewer]; !ok {
		return GraphPreviewResp{}, spaceNotFound(viewer)
	}
	if !archiveSpaceVisible(cat, viewer) {
		return GraphPreviewResp{}, fmt.Errorf("%w: viewer space %q is archived", ErrPermissionDenied, viewer)
	}
	perm, err := EffectivePermissions(cat, caller, viewer)
	if err != nil {
		return GraphPreviewResp{}, err
	}
	if !perm.Has(PermRead) {
		return GraphPreviewResp{}, fmt.Errorf("%w: caller cannot read viewer space", ErrPermissionDenied)
	}
	rootID := strings.TrimSpace(req.EntityID)
	if rootID == "" {
		return GraphPreviewResp{}, fmt.Errorf("%w: blank entity_id", ErrEntityNotFound)
	}
	readable, err := entityReadableForCaller(cat, caller, viewer, rootID)
	if err != nil {
		return GraphPreviewResp{}, err
	}
	if !readable {
		return GraphPreviewResp{}, ErrEntityNotFound
	}
	visibleFootprints, restrictedCount := previewRootFootprints(cat, caller, viewer, rootID)
	st := newPreviewV2State(reader, cat, caller, viewer, rootID, req)
	st.nodes[rootID] = previewVisibleNode(st, rootID)
	st.factNodes[rootID] = true
	if err := expandPreviewV2(st); err != nil {
		return GraphPreviewResp{}, err
	}
	if err := collectPreviewV2Facts(st); err != nil {
		return GraphPreviewResp{}, err
	}
	claims, observations := previewV2ClaimsAndObservations(st)
	nodes, edges := finalizePreviewV2(st)
	rec := previewRecommendation(cat, visibleFootprints, restrictedCount)
	return GraphPreviewResp{
		RootEntityID:                 rootID,
		Nodes:                        nodes,
		Edges:                        edges,
		StandaloneClaims:             claims,
		Observations:                 observations,
		VisibleFootprints:            visibleFootprints,
		RestrictedRefs:               restrictedCount,
		HoistBlockedByRestrictedRefs: restrictedCount > 0,
		RecommendedLCA:               rec.lca,
		AffectedSiblingSpaces:        rec.affectedSiblings,
		Recommendation:               rec.recommendation,
	}, nil
}

func newPreviewV2State(
	reader BoundedGraphReader,
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer, rootID string,
	req GraphPreviewReq,
) *previewV2State {
	cat = ensureCatalogPeerIndex(cat)
	hops := req.MaxHops
	if hops <= 0 {
		hops = DefaultMaxPreviewHops
	}
	if hops > DefaultMaxPreviewHops {
		hops = DefaultMaxPreviewHops
	}
	threshold := req.SuperNodeDegreeThreshold
	if threshold <= 0 {
		threshold = DefaultSuperNodeDegreeThreshold
	}
	return &previewV2State{
		reader:         reader,
		cat:            cat,
		caller:         caller,
		viewer:         viewer,
		rootID:         rootID,
		req:            req,
		hops:           hops,
		threshold:      threshold,
		maxEdges:       DefaultMaxEdgesRead,
		maxFacts:       DefaultMaxFactsRead,
		nodes:          make(map[string]GraphNode),
		edgeSeen:       make(map[string]bool),
		factSeen:       make(map[string]bool),
		factNodes:      make(map[string]bool),
		folded:         make(map[string]bool),
		observedDegree: make(map[string]int),
	}
}

// previewPeerDegree counts permission-trimmed active catalog PeerLinks incident
// to a single reached entity using the endpoint-keyed incident index.
func previewPeerDegree(st *previewV2State, entityID string) int {
	if entityID == "" {
		return 0
	}
	readableSelf, err := entityReadableForCaller(st.cat, st.caller, st.viewer, entityID)
	if err != nil || !readableSelf {
		return 0
	}
	count := 0
	for _, linkID := range catalogIncidentPeerLinks(st.cat, entityID) {
		link, ok := st.cat.PeerLinks[linkID]
		if !ok || link.Status != PeerLinkActive {
			continue
		}
		if link.SourceEntityID == entityID && link.TargetEntityID == entityID {
			count++
			continue
		}
		other := previewLinkOtherEndpoint(link, entityID)
		if other == "" || other == entityID {
			continue
		}
		readable, err := entityReadableForCaller(st.cat, st.caller, st.viewer, other)
		if err != nil || !readable {
			continue
		}
		count++
	}
	return count
}

func previewRootFootprints(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer, rootID string,
) ([]FootprintEntry, int) {
	visible, restricted := splitEntityFootprints(cat, caller, cat.EntityFootprints[rootID])
	if len(visible) > 0 {
		return visible, restricted
	}
	if meta, ok := cat.EntityRegistry[rootID]; ok {
		readable, err := CanCallerReadObject(cat, caller, viewer, meta.OwnerSpacePath, meta.Visibility)
		if err == nil && readable && !meta.Archived && archiveSpaceVisible(cat, meta.OwnerSpacePath) {
			visible = []FootprintEntry{{SpacePath: meta.OwnerSpacePath, LinkKind: FootprintNative}}
		}
	}
	return visible, restricted
}

func previewRecommendation(
	cat CatalogState,
	visibleFootprints []FootprintEntry,
	restricted int,
) hoistAdvice {
	spaces := uniqueFootprintSpaces(visibleFootprints)
	rec, err := recommendHoist(cat, spaces, restricted)
	if err != nil {
		return hoistAdvice{}
	}
	return rec
}

func expandPreviewV2(st *previewV2State) error {
	visited := map[string]bool{st.rootID: true}
	frontier := []string{st.rootID}
	for depth := 0; depth < st.hops && len(frontier) > 0; depth++ {
		next := make([]string, 0)
		for _, entityID := range frontier {
			if err := expandPreviewV2Entity(st, entityID, visited, &next); err != nil {
				return err
			}
		}
		slices.Sort(next)
		frontier = next
	}
	return nil
}

func expandPreviewV2Entity(
	st *previewV2State,
	entityID string,
	visited map[string]bool,
	next *[]string,
) error {
	hub := previewShouldFold(st, entityID)
	if entityID != st.rootID && hub {
		st.folded[entityID] = true
		return nil
	}
	if hub {
		st.folded[entityID] = true
	}
	perCallLimit := st.threshold + 1
	if hub {
		perCallLimit = st.threshold
	}
	edges, err := readPreviewNeighbors(st, entityID, perCallLimit)
	if err != nil {
		return err
	}
	if len(edges) > st.threshold {
		edges = edges[:st.threshold]
		st.folded[entityID] = true
	}
	for _, edge := range edges {
		if !scopeEdgeConfirmed(st.cat, entityID, edge) {
			continue
		}
		if err := addPreviewNeighborEdge(st, entityID, edge, visited, next); err != nil {
			return err
		}
	}
	if entityID == st.rootID && st.req.IncludeNonActiveLinks {
		appendPreviewNonActiveLinks(st)
	}
	return nil
}

func previewShouldFold(st *previewV2State, entityID string) bool {
	if st.folded[entityID] {
		return true
	}
	return previewTotalDegree(st, entityID) > st.threshold
}

func previewTotalDegree(st *previewV2State, entityID string) int {
	local := indexedDegree(st, entityID)
	if observed := st.observedDegree[entityID]; observed > local {
		local = observed
	}
	return local + previewPeerDegree(st, entityID)
}

func indexedDegree(st *previewV2State, entityID string) int {
	visible, _ := splitEntityFootprints(st.cat, st.caller, st.cat.EntityFootprints[entityID])
	total := 0
	for _, fp := range visible {
		if fp.EdgeCount > 0 {
			total += fp.EdgeCount
		}
	}
	return total
}

func readPreviewNeighbors(
	st *previewV2State,
	entityID string,
	perCallLimit int,
) ([]EntityNeighborEdge, error) {
	remaining := st.maxEdges - st.edgesRead - st.projectedLinks
	if remaining <= 0 {
		return nil, nil
	}
	limit := remaining
	if perCallLimit > 0 && perCallLimit < limit {
		limit = perCallLimit
	}
	edges, _, _, err := st.reader.BatchReadEntityNeighbors([]string{entityID}, limit)
	if err != nil {
		return nil, err
	}
	if len(edges) > limit {
		edges = edges[:limit]
	}
	st.edgesRead += len(edges)
	return edges, nil
}

func addPreviewNeighborEdge(
	st *previewV2State,
	from string,
	edge EntityNeighborEdge,
	visited map[string]bool,
	next *[]string,
) error {
	neighbor := strings.TrimSpace(edge.NeighborEntityID)
	if neighbor == "" {
		return nil
	}
	if edge.OriginSpacePath != "" && !archiveSpaceVisible(st.cat, edge.OriginSpacePath) {
		return nil
	}
	readable, err := entityReadableForCaller(st.cat, st.caller, st.viewer, neighbor)
	if err != nil {
		return err
	}
	link := previewPeerLink(st.cat, edge.PeerLinkID)
	if link != nil && !st.req.IncludeNonActiveLinks &&
		(link.Status == PeerLinkRevoked || !entityActiveInCatalog(st.cat, link.SourceEntityID) ||
			!entityActiveInCatalog(st.cat, link.TargetEntityID)) {
		return nil
	}
	if !readable {
		if link == nil || link.Status == PeerLinkRevoked {
			return nil
		}
		handle := "opaque:" + link.LinkID
		addPreviewOpaqueNode(st, handle)
		addPreviewEdge(st, previewOpaqueEdge(st, from, neighbor, handle, edge, link))
		return nil
	}
	st.nodes[neighbor] = previewVisibleNode(st, neighbor)
	st.factNodes[neighbor] = true
	addPreviewEdge(st, previewVisibleEdge(st, from, neighbor, edge, link))
	if !visited[neighbor] {
		visited[neighbor] = true
		if previewShouldFold(st, neighbor) {
			st.folded[neighbor] = true
			return nil
		}
		*next = append(*next, neighbor)
	}
	return nil
}

func previewVisibleNode(st *previewV2State, entityID string) GraphNode {
	return GraphNode{
		EntityID:      entityID,
		VisibleSpaces: previewVisibleSpaces(st.cat, st.caller, entityID),
		Visibility:    previewEntityVisibility(st.cat, entityID),
	}
}

func previewVisibleSpaces(cat CatalogState, caller protocol.CallerPrincipal, entityID string) []string {
	spaces := make([]string, 0)
	for _, fp := range cat.EntityFootprints[entityID] {
		if _, ok := cat.Spaces[fp.SpacePath]; !ok {
			continue
		}
		if !archiveSpaceVisible(cat, fp.SpacePath) {
			continue
		}
		perm, err := EffectivePermissions(cat, caller, fp.SpacePath)
		if err == nil && perm.Has(PermRead) && !slices.Contains(spaces, fp.SpacePath) {
			spaces = append(spaces, fp.SpacePath)
		}
	}
	if meta, ok := cat.EntityRegistry[entityID]; ok && !meta.Archived && archiveSpaceVisible(cat, meta.OwnerSpacePath) {
		if perm, err := EffectivePermissions(cat, caller, meta.OwnerSpacePath); err == nil &&
			perm.Has(PermRead) && !slices.Contains(spaces, meta.OwnerSpacePath) {
			spaces = append(spaces, meta.OwnerSpacePath)
		}
	}
	slices.Sort(spaces)
	return spaces
}

func previewEntityVisibility(cat CatalogState, entityID string) Visibility {
	meta, ok := cat.EntityRegistry[entityID]
	if !ok {
		return ""
	}
	node, ok := cat.Spaces[meta.OwnerSpacePath]
	if !ok {
		return EffectiveObjectVisibility("", meta.Visibility)
	}
	return EffectiveObjectVisibility(node.PackageVisibility, meta.Visibility)
}

func addPreviewOpaqueNode(st *previewV2State, handle string) {
	if _, exists := st.nodes[handle]; exists {
		return
	}
	st.nodes[handle] = GraphNode{EntityID: handle, Opaque: true, Label: "[REDACTED]"}
}

func previewOpaqueEdge(
	st *previewV2State,
	current, neighbor, handle string,
	edge EntityNeighborEdge,
	link *PeerLink,
) GraphEdge {
	from, to := current, handle
	relationKey := previewLocalRelationKey(current, neighbor, edge)
	if link != nil {
		from, to = link.SourceEntityID, link.TargetEntityID
		if link.SourceEntityID == neighbor {
			from = handle
		}
		if link.TargetEntityID == neighbor {
			to = handle
		}
		relationKey = "link:" + link.LinkID
	}
	ge := GraphEdge{
		SpacePath:         "",
		FromEntity:        from,
		ToEntity:          to,
		Predicate:         edge.Predicate,
		relationKey:       relationKey,
		claimID:           edge.ClaimID,
		originSpace:       edge.OriginSpacePath,
		orientationStable: link != nil,
	}
	fillPreviewLinkFields(&ge, link)
	return ge
}

func previewVisibleEdge(
	st *previewV2State,
	current, neighbor string,
	edge EntityNeighborEdge,
	link *PeerLink,
) GraphEdge {
	from, to := current, neighbor
	relationKey := previewLocalRelationKey(current, neighbor, edge)
	if link != nil {
		from, to = link.SourceEntityID, link.TargetEntityID
		relationKey = "link:" + link.LinkID
	}
	ge := GraphEdge{
		SpacePath:         previewEdgeSpace(st, edge, link, neighbor),
		FromEntity:        from,
		ToEntity:          to,
		Predicate:         edge.Predicate,
		relationKey:       relationKey,
		claimID:           edge.ClaimID,
		originSpace:       edge.OriginSpacePath,
		orientationStable: link != nil,
	}
	fillPreviewLinkFields(&ge, link)
	return ge
}

func fillPreviewLinkFields(ge *GraphEdge, link *PeerLink) {
	if link == nil {
		return
	}
	ge.LinkID = link.LinkID
	ge.LinkVersion = link.Version
	ge.LinkStatus = link.Status
	ge.PendingSide = pendingSideForStatus(link.Status)
}

func previewLocalRelationKey(from, neighbor string, edge EntityNeighborEdge) string {
	ends := []string{from, neighbor}
	slices.Sort(ends)
	claim := strings.TrimSpace(edge.ClaimID)
	if claim == "" {
		claim = strings.TrimSpace(edge.EdgeID)
	}
	return strings.Join([]string{
		"claim", edge.OriginSpacePath, claim, edge.Predicate, ends[0], ends[1],
	}, "\x1f")
}

func previewEdgeSpace(
	st *previewV2State,
	edge EntityNeighborEdge,
	link *PeerLink,
	fallbackEntity string,
) string {
	origins := []string{edge.OriginSpacePath}
	if link != nil {
		origins = append(origins, link.EvidenceOriginSpace)
	}
	for _, origin := range origins {
		if origin == "" {
			continue
		}
		readable, err := originSpaceReadable(st.cat, st.caller, origin)
		if err == nil && readable {
			return origin
		}
	}
	if meta, ok := st.cat.EntityRegistry[fallbackEntity]; ok {
		readable, err := originSpaceReadable(st.cat, st.caller, meta.OwnerSpacePath)
		if err == nil && readable {
			return meta.OwnerSpacePath
		}
	}
	return ""
}

func previewPeerLink(cat CatalogState, linkID string) *PeerLink {
	if linkID == "" {
		return nil
	}
	link, ok := cat.PeerLinks[linkID]
	if !ok {
		return nil
	}
	copied := link
	return &copied
}

func pendingSideForStatus(status PeerLinkStatus) PeerReviewSide {
	switch status {
	case PeerLinkPendingSource:
		return PeerReviewSource
	case PeerLinkPendingTarget:
		return PeerReviewTarget
	default:
		return ""
	}
}

func appendPreviewNonActiveLinks(st *previewV2State) {
	budget := st.maxEdges - st.edgesRead - st.projectedLinks
	if budget <= 0 {
		return
	}
	for _, linkID := range catalogIncidentPeerLinks(st.cat, st.rootID) {
		if budget <= 0 {
			return
		}
		link, ok := st.cat.PeerLinks[linkID]
		if !ok || link.Status == PeerLinkActive || previewLinkOtherEndpoint(link, st.rootID) == "" {
			continue
		}
		if !entityActiveInCatalog(st.cat, link.SourceEntityID) ||
			!entityActiveInCatalog(st.cat, link.TargetEntityID) {
			continue
		}
		if addPreviewProjectedLink(st, link) {
			budget--
			st.projectedLinks++
		}
	}
}

func addPreviewProjectedLink(st *previewV2State, link PeerLink) bool {
	other := previewLinkOtherEndpoint(link, st.rootID)
	if other == "" {
		return false
	}
	target := "opaque:" + link.LinkID
	spacePath := ""
	readable, err := entityReadableForCaller(st.cat, st.caller, st.viewer, other)
	if err == nil && readable {
		target = other
		spacePath = previewLinkSpace(st, link)
		if _, exists := st.nodes[other]; !exists {
			st.nodes[other] = previewVisibleNode(st, other)
		}
	} else {
		addPreviewOpaqueNode(st, target)
	}
	from, to := link.SourceEntityID, link.TargetEntityID
	if from != st.rootID {
		from = target
	}
	if to != st.rootID {
		to = target
	}
	ge := GraphEdge{
		SpacePath:         spacePath,
		FromEntity:        from,
		ToEntity:          to,
		Predicate:         link.Predicate,
		IsCandidate:       true,
		relationKey:       "link:" + link.LinkID,
		orientationStable: true,
	}
	fillPreviewLinkFields(&ge, &link)
	return addPreviewEdge(st, ge)
}

func previewLinkSpace(st *previewV2State, link PeerLink) string {
	if link.EvidenceOriginSpace == "" {
		return ""
	}
	readable, err := originSpaceReadable(st.cat, st.caller, link.EvidenceOriginSpace)
	if err == nil && readable {
		return link.EvidenceOriginSpace
	}
	return ""
}

func previewLinkOtherEndpoint(link PeerLink, entityID string) string {
	switch entityID {
	case link.SourceEntityID:
		return link.TargetEntityID
	case link.TargetEntityID:
		return link.SourceEntityID
	default:
		return ""
	}
}

func addPreviewEdge(st *previewV2State, edge GraphEdge) bool {
	key := previewEdgeDedupKey(edge)
	if st.edgeSeen[key] {
		return false
	}
	st.edgeSeen[key] = true
	st.edges = append(st.edges, edge)
	if edge.LinkID == "" {
		if edge.FromEntity != "" {
			st.observedDegree[edge.FromEntity]++
		}
		if edge.ToEntity != "" {
			st.observedDegree[edge.ToEntity]++
		}
	}
	return true
}

func previewEdgeDedupKey(edge GraphEdge) string {
	if edge.relationKey != "" {
		return fmt.Sprintf("%s\x00%s\x00%t", edge.relationKey, edge.LinkStatus, edge.IsCandidate)
	}
	return fmt.Sprintf("edge\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%t",
		edge.SpacePath, edge.FromEntity, edge.ToEntity, edge.Predicate,
		edge.LinkID, edge.LinkStatus, edge.PendingSide, edge.IsCandidate)
}

func collectPreviewV2Facts(st *previewV2State) error {
	for _, entityID := range slices.Sorted(maps.Keys(st.factNodes)) {
		facts, err := readPreviewEntityFacts(st, entityID)
		if err != nil {
			return err
		}
		for _, raw := range facts {
			fact := normalizeSignedFact(raw)
			if !previewFactVisible(st, fact) {
				continue
			}
			key := canonicalFactKey(fact)
			if st.factSeen[key] {
				continue
			}
			st.factSeen[key] = true
			st.facts = append(st.facts, fact)
		}
	}
	return nil
}

func readPreviewEntityFacts(st *previewV2State, entityID string) ([]SignedFactRecord, error) {
	remaining := st.maxFacts - st.factsRead
	if remaining <= 0 {
		return nil, nil
	}
	facts, _, _, err := st.reader.BatchReadEntityFacts([]string{entityID}, remaining)
	if err != nil {
		return nil, err
	}
	if len(facts) > remaining {
		facts = facts[:remaining]
	}
	st.factsRead += len(facts)
	return facts, nil
}

func previewFactVisible(st *previewV2State, fact SignedFactRecord) bool {
	entityIDs := uniquePreviewIDs(signedFactEntityIDs(fact))
	if len(entityIDs) == 0 {
		return false
	}
	for _, entityID := range entityIDs {
		node, ok := st.nodes[entityID]
		if !ok || node.Opaque {
			return false
		}
		readable, err := entityReadableForCaller(st.cat, st.caller, st.viewer, entityID)
		if err != nil || !readable {
			return false
		}
	}
	if fact.OriginSpacePath != "" {
		readable, err := originSpaceReadable(st.cat, st.caller, fact.OriginSpacePath)
		if err != nil || !readable {
			return false
		}
	}
	if !scopeFactLinkConfirmed(st.cat, fact) {
		return false
	}
	return true
}

func previewV2ClaimsAndObservations(
	st *previewV2State,
) ([]GraphClaimNode, []GraphObservationNode) {
	claims := make([]GraphClaimNode, 0)
	observations := make([]GraphObservationNode, 0)
	obsSeen := make(map[string]bool)
	ordered := make([]SignedFactRecord, 0, len(st.facts))
	for _, fact := range st.facts {
		if fact.Polarity != PolarityNegative {
			ordered = append(ordered, fact)
		}
	}
	for _, fact := range st.facts {
		if fact.Polarity == PolarityNegative {
			ordered = append(ordered, fact)
		}
	}
	for _, fact := range ordered {
		rawIDs := signedFactEntityIDs(fact)
		entityIDs := uniquePreviewIDs(rawIDs)
		matched := enrichPreviewEdgesWithFact(st, fact, entityIDs)
		displayed := matched
		if len(rawIDs) <= 1 && previewNodeInGraph(st, entityIDs) {
			claims = append(claims, previewClaimNode(fact, entityIDs))
			displayed = true
		}
		if displayed {
			observations = appendPreviewObservations(observations, obsSeen, fact, entityIDs)
		}
	}
	slices.SortFunc(observations, comparePreviewObservation)
	slices.SortFunc(claims, comparePreviewClaim)
	return claims, observations
}

func previewNodeInGraph(st *previewV2State, entityIDs []string) bool {
	if len(entityIDs) != 1 {
		return false
	}
	node, ok := st.nodes[entityIDs[0]]
	return ok && !node.Opaque
}

func comparePreviewObservation(a, b GraphObservationNode) int {
	if c := cmp.Compare(a.ObsID, b.ObsID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.SpacePath, b.SpacePath); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ClaimID, b.ClaimID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.EntityID, b.EntityID); c != 0 {
		return c
	}
	return cmp.Compare(a.SourceID, b.SourceID)
}

func comparePreviewClaim(a, b GraphClaimNode) int {
	if c := cmp.Compare(a.SpacePath, b.SpacePath); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ClaimID, b.ClaimID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Predicate, b.Predicate); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Polarity, b.Polarity); c != 0 {
		return c
	}
	if c := slices.Compare(a.Args, b.Args); c != 0 {
		return c
	}
	if c := cmp.Compare(a.EntityID, b.EntityID); c != 0 {
		return c
	}
	return comparePreviewStrings(a.RootObsIDs, b.RootObsIDs)
}

func appendPreviewObservations(
	observations []GraphObservationNode,
	seen map[string]bool,
	fact SignedFactRecord,
	entityIDs []string,
) []GraphObservationNode {
	for _, root := range fact.NamespacedRoots {
		key := root + "\x00" + fact.OriginSpacePath + "\x00" + fact.ClaimID
		if seen[key] {
			continue
		}
		seen[key] = true
		obs := GraphObservationNode{ObsID: root, SpacePath: fact.OriginSpacePath, ClaimID: fact.ClaimID}
		if len(entityIDs) > 0 {
			obs.EntityID = entityIDs[0]
		}
		observations = append(observations, obs)
	}
	return observations
}

func previewClaimNode(fact SignedFactRecord, entityIDs []string) GraphClaimNode {
	entityID := ""
	if len(entityIDs) > 0 {
		entityID = entityIDs[0]
	}
	return GraphClaimNode{
		ClaimID:         fact.ClaimID,
		Predicate:       fact.Predicate,
		EntityID:        entityID,
		Args:            slices.Clone(fact.Args),
		Polarity:        fact.Polarity,
		EpistemicStatus: previewFactStatus(fact),
		RootObsIDs:      slices.Clone(fact.NamespacedRoots),
		SpacePath:       fact.OriginSpacePath,
	}
}

func previewFactStatus(fact SignedFactRecord) EpistemicStatus {
	if fact.Polarity == PolarityNegative {
		return StatusRefuted
	}
	if len(fact.NamespacedRoots) == 0 {
		return StatusUnknown
	}
	return StatusSupported
}

func uniquePreviewIDs(ids []string) []string {
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	return unique
}

func enrichPreviewEdgesWithFact(
	st *previewV2State,
	fact SignedFactRecord,
	entityIDs []string,
) bool {
	matched := make([]int, 0, 1)
	for i := range st.edges {
		if previewEdgeMatchesFactExact(st, &st.edges[i], fact, entityIDs) {
			matched = append(matched, i)
		}
	}
	if len(matched) == 0 && fact.Polarity == PolarityNegative {
		matched = previewUniqueCandidateEdges(st, fact, entityIDs)
	}
	for _, i := range matched {
		attachPreviewFactToEdge(&st.edges[i], fact)
	}
	return len(matched) > 0
}

func previewEdgeMatchesFactExact(
	st *previewV2State,
	edge *GraphEdge,
	fact SignedFactRecord,
	entityIDs []string,
) bool {
	if edge.Predicate != fact.Predicate {
		return false
	}
	if fact.PeerLinkID != "" {
		if edge.LinkID != fact.PeerLinkID {
			return false
		}
		if fact.Polarity == PolarityNegative && !previewEdgeOrderedEndpointsMatch(edge, entityIDs) {
			return false
		}
		return previewEdgeContainsLinkEndpoints(edge, entityIDs)
	}
	if fact.Polarity == PolarityNegative {
		if !edge.orientationStable || !previewEdgeOrderedEndpointsMatch(edge, entityIDs) {
			return false
		}
	} else if !previewEdgeEndpointsMatch(edge, entityIDs) {
		return false
	}
	if fact.OriginSpacePath == "" || fact.ClaimID == "" {
		return false
	}
	if edge.originSpace == fact.OriginSpacePath && edge.claimID == fact.ClaimID {
		return true
	}
	if edge.LinkID == "" {
		return false
	}
	link, ok := st.cat.PeerLinks[edge.LinkID]
	return ok && link.EvidenceOriginSpace == fact.OriginSpacePath &&
		link.EvidenceClaimID == fact.ClaimID
}

func previewEdgeEndpointsMatch(edge *GraphEdge, entityIDs []string) bool {
	if len(entityIDs) != 2 {
		return false
	}
	return previewEndpointsMatch(edge.FromEntity, edge.ToEntity, entityIDs[0], entityIDs[1])
}

func previewEdgeOrderedEndpointsMatch(edge *GraphEdge, entityIDs []string) bool {
	if len(entityIDs) != 2 {
		return false
	}
	return edge.FromEntity == entityIDs[0] && edge.ToEntity == entityIDs[1]
}

func previewEdgeContainsLinkEndpoints(edge *GraphEdge, entityIDs []string) bool {
	if edge.FromEntity == "" || edge.ToEntity == "" {
		return false
	}
	roles := make(map[string]bool, len(entityIDs))
	for _, id := range entityIDs {
		roles[id] = true
	}
	return roles[edge.FromEntity] && roles[edge.ToEntity]
}

func previewEndpointsMatch(from, to, first, second string) bool {
	return (from == first && to == second) || (from == second && to == first)
}

func previewUniqueCandidateEdges(
	st *previewV2State,
	fact SignedFactRecord,
	entityIDs []string,
) []int {
	if len(entityIDs) != 2 {
		return nil
	}
	found := make([]int, 0, 1)
	for i := range st.edges {
		edge := &st.edges[i]
		if edge.Predicate != fact.Predicate || !edge.orientationStable {
			continue
		}
		if fact.PeerLinkID != "" && edge.LinkID != fact.PeerLinkID {
			continue
		}
		if edge.FromEntity != entityIDs[0] || edge.ToEntity != entityIDs[1] {
			continue
		}
		found = append(found, i)
	}
	return found
}

func attachPreviewFactToEdge(edge *GraphEdge, fact SignedFactRecord) {
	if fact.Polarity != PolarityNegative && edge.LinkID == "" && !edge.orientationStable {
		previewOrientEdgeWithFact(edge, fact)
		edge.orientationStable = true
	}
	if fact.Polarity == PolarityNegative {
		edge.hasRefuteFact = true
		edge.RefutingRootObsIDs = mergePreviewRoots(edge.RefutingRootObsIDs, fact.NamespacedRoots)
	} else {
		edge.hasSupportFact = true
		edge.SupportingRootObsIDs = mergePreviewRoots(edge.SupportingRootObsIDs, fact.NamespacedRoots)
	}
	edge.RootObsIDs = mergePreviewRoots(edge.SupportingRootObsIDs, edge.RefutingRootObsIDs)
	edge.EpistemicStatus = previewAggregateEdgeStatus(*edge)
}

func previewAggregateEdgeStatus(edge GraphEdge) EpistemicStatus {
	if edge.hasSupportFact && edge.hasRefuteFact {
		return StatusContested
	}
	if edge.hasRefuteFact {
		return StatusRefuted
	}
	if edge.hasSupportFact {
		if len(edge.SupportingRootObsIDs) > 0 {
			return StatusSupported
		}
		return StatusUnknown
	}
	return edge.EpistemicStatus
}

func previewOrientEdgeWithFact(edge *GraphEdge, fact SignedFactRecord) {
	if edge.LinkID != "" {
		return
	}
	roles := signedFactEntityIDs(fact)
	if len(roles) < 2 {
		return
	}
	first, second := roles[0], roles[1]
	if first == second {
		return
	}
	if previewEndpointsMatch(edge.FromEntity, edge.ToEntity, first, second) {
		edge.FromEntity = first
		edge.ToEntity = second
	}
}

func mergePreviewRoots(existing, incoming []string) []string {
	merged := append(slices.Clone(existing), incoming...)
	slices.Sort(merged)
	return slices.Compact(merged)
}

func finalizePreviewV2(st *previewV2State) ([]GraphNode, []GraphEdge) {
	nodes := make([]GraphNode, 0, len(st.nodes))
	for _, id := range slices.Sorted(maps.Keys(st.nodes)) {
		node := st.nodes[id]
		if node.Opaque {
			node = GraphNode{EntityID: id, Opaque: true, Label: "[REDACTED]"}
		} else {
			degree := previewTotalDegree(st, id)
			node.TotalDegree = degree
			node.FoldedSuperNode = st.folded[id] || degree > st.threshold
		}
		nodes = append(nodes, node)
	}
	slices.SortFunc(st.edges, compareGraphEdge)
	return nodes, slices.Clone(st.edges)
}
