package server

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	overlayGraphDefaultMaxNodes = 200
	overlayGraphHardMaxNodes    = 500

	overlayStatusAdded         = "ADDED"
	overlayStatusModified      = "MODIFIED"
	overlayStatusRemoved       = "REMOVED"
	overlayStatusBaseUnchanged = "BASE_UNCHANGED"
)

type overlayGraphNode struct {
	EntityID              string `json:"entity_id"`
	Status                string `json:"status"`
	WikiChanged           bool   `json:"wiki_changed"`
	AddedClaims           int    `json:"added_claims"`
	RetractedClaims       int    `json:"retracted_claims"`
	CommentCount          int    `json:"comment_count"`
	TotalDegree           int    `json:"total_degree"`
	FoldedSuperNode       bool   `json:"folded_super_node"`
	IsUnregisteredMention bool   `json:"is_unregistered_mention,omitempty"`
	SurfaceText           string `json:"surface_text,omitempty"`
	EntityKind            string `json:"entity_kind,omitempty"`
}

type overlayGraphEdge struct {
	From        string `json:"from_entity"`
	To          string `json:"to_entity"`
	Predicate   string `json:"predicate"`
	Status      string `json:"status"`
	LinkID      string `json:"link_id,omitempty"`
	IsCandidate bool   `json:"is_candidate,omitempty"`
}

type overlayGraphDiffResp struct {
	Nodes                []overlayGraphNode `json:"nodes"`
	Edges                []overlayGraphEdge `json:"edges"`
	Truncated            bool               `json:"truncated"`
	TotalChangedEntities int                `json:"total_changed_entities"`
}

type overlayEntityReadResp struct {
	ObjectKind     domain.ObjectKind `json:"object_kind"`
	EntityKind     string            `json:"entity_kind"`
	Owner          string            `json:"owner_space_path"`
	Visibility     domain.Visibility `json:"visibility"`
	InOverlaySpace *bool             `json:"in_overlay_space"`
	Status         string            `json:"overlay_status"`
	Content        string            `json:"content_markdown"`
	BaseMarkdown   string            `json:"base_markdown"`
	BaseVersion    *uint64           `json:"base_version"`
	Deleted        bool              `json:"deleted"`
}

type overlayEntityChange struct {
	status          string
	wikiChanged     bool
	addedClaims     int
	retractedClaims int
}

func (c *overlayEntityChange) setStatus(status string) {
	switch status {
	case overlayStatusAdded:
		c.status = overlayStatusAdded
	case overlayStatusRemoved:
		if c.status != overlayStatusAdded {
			c.status = overlayStatusRemoved
		}
	case overlayStatusModified:
		if c.status == "" {
			c.status = overlayStatusModified
		}
	}
}

type overlayItemIndex struct {
	entityRegs    map[string]domain.EntityMeta
	wikiDocs      map[string]domain.OverlayWikiDoc
	observations  map[string]domain.Observation
	mentions      map[string]domain.ScopedMention
	claimEntities map[string]bool
	peerProposes  []domain.ProposePeerLinkReq
	peerRevokes   []domain.RevokePeerLinkReq
}

func indexOverlayItems(items map[string]domain.OverlayItem) overlayItemIndex {
	index := overlayItemIndex{
		entityRegs:    make(map[string]domain.EntityMeta),
		wikiDocs:      make(map[string]domain.OverlayWikiDoc),
		observations:  make(map[string]domain.Observation),
		mentions:      make(map[string]domain.ScopedMention),
		claimEntities: make(map[string]bool),
	}
	for _, key := range slices.Sorted(maps.Keys(items)) {
		item := items[key]
		switch item.Kind {
		case domain.ItemEntityReg:
			if item.EntityReg != nil {
				index.entityRegs[item.EntityReg.EntityID] = *item.EntityReg
			}
		case domain.ItemWikiDoc:
			if item.WikiDoc != nil {
				index.wikiDocs[item.WikiDoc.EntityID] = *item.WikiDoc
			}
		case domain.ItemObservation:
			if item.Observation != nil {
				index.observations[item.Observation.ID] = *item.Observation
			}
		case domain.ItemMention:
			if item.Mention != nil {
				index.mentions[item.Mention.ID] = *item.Mention
			}
		case domain.ItemClaim:
			if item.Claim != nil {
				for _, arg := range item.Claim.ArgMentionIDs {
					index.claimEntities[arg] = true
				}
			}
		case domain.ItemPeerLinkPropose:
			if item.PeerLinkPropose != nil {
				index.peerProposes = append(index.peerProposes, *item.PeerLinkPropose)
			}
		case domain.ItemPeerLinkRevoke:
			if item.PeerLinkRevoke != nil {
				index.peerRevokes = append(index.peerRevokes, *item.PeerLinkRevoke)
			}
		}
	}
	slices.SortFunc(index.peerProposes, func(a, b domain.ProposePeerLinkReq) int {
		return strings.Compare(a.LinkID, b.LinkID)
	})
	slices.SortFunc(index.peerRevokes, func(a, b domain.RevokePeerLinkReq) int {
		return strings.Compare(a.LinkID, b.LinkID)
	})
	return index
}

type overlayReadScope struct {
	cat          domain.CatalogState
	principal    protocol.CallerPrincipal
	overlaySpace string
	index        overlayItemIndex
	synthetic    *domain.SpaceState
	baseState    *domain.SpaceState
	baseView     *wikiReadView
	activity     *domain.LedgerActivityIndex
}

func (s overlayReadScope) overlayRegReadable(reg domain.EntityMeta) bool {
	owner := reg.OwnerSpacePath
	if owner == "" {
		owner = s.overlaySpace
	}
	vis := reg.Visibility
	if vis == "" {
		vis = domain.VisibilityInternal
	}
	readable, err := domain.CanCallerReadObject(s.cat, s.principal, s.overlaySpace, owner, vis)
	return err == nil && readable
}

// graphEntityReadable enforces the overlay viewer's cross-space visibility
// rules for graph nodes/edges and authoritative base metadata on collisions.
func (s overlayReadScope) graphEntityReadable(entityID string) bool {
	if entityID == "" {
		return false
	}
	if meta, ok := s.cat.EntityRegistry[entityID]; ok {
		readable, err := domain.CanCallerReadObject(s.cat, s.principal, s.overlaySpace, meta.OwnerSpacePath, meta.Visibility)
		return err == nil && readable
	}
	if reg, ok := s.index.entityRegs[entityID]; ok {
		return s.overlayRegReadable(reg)
	}
	_, ok := s.candidateMention(entityID)
	return ok
}

func (s overlayReadScope) overlaySpaceReadable() bool {
	perm, err := domain.EffectivePermissions(s.cat, s.principal, s.overlaySpace)
	return err == nil && perm.Has(domain.PermRead)
}

func (s overlayReadScope) candidateMention(entityID string) (domain.ScopedMention, bool) {
	if entityID == "" || s.synthetic == nil || !s.overlaySpaceReadable() {
		return domain.ScopedMention{}, false
	}
	if _, exists := s.cat.EntityRegistry[entityID]; exists {
		return domain.ScopedMention{}, false
	}
	if _, exists := s.index.entityRegs[entityID]; exists {
		return domain.ScopedMention{}, false
	}
	mention, ok := s.synthetic.Ledger.Mentions[entityID]
	if !ok || !mention.SurfaceOnly {
		return domain.ScopedMention{}, false
	}
	obs, ok := s.synthetic.Ledger.Observations[mention.ObsID]
	if !ok || obs.SpacePath != s.overlaySpace {
		return domain.ScopedMention{}, false
	}
	if !s.observationActive(mention.ObsID) {
		return domain.ScopedMention{}, false
	}
	return mention, true
}

func (s overlayReadScope) observationActive(observationID string) bool {
	if s.activity != nil {
		return s.activity.IsObservationActive(observationID)
	}
	if s.synthetic == nil {
		return false
	}
	return domain.IsObservationActive(s.synthetic.Ledger, observationID, 0)
}

// directEntityReadable authorizes the single-entity route. Existing base
// entities use the owner-space permission rule permitted by the spec; only a
// genuinely new overlay registration can bypass the base lookup.
func (s overlayReadScope) directEntityReadable(entityID string) bool {
	if entityID == "" {
		return false
	}
	if _, ok := s.cat.EntityRegistry[entityID]; ok {
		return wikiCanReadEntity(s.cat, s.principal, entityID)
	}
	if reg, ok := s.index.entityRegs[entityID]; ok {
		return s.overlayRegReadable(reg)
	}
	return false
}

func (s overlayReadScope) edgeReadable(fromEntity, toEntity string) bool {
	return s.graphEntityReadable(fromEntity) && s.graphEntityReadable(toEntity)
}

type overlayRedactionPolicy struct {
	scope          overlayReadScope
	includeOverlay bool
	baseView       *wikiReadView
}

func (p overlayRedactionPolicy) CanReadEntity(entityID string) bool {
	if !p.includeOverlay {
		if p.baseView != nil {
			return p.baseView.CanReadEntity(entityID)
		}
		return wikiCanReadEntity(p.scope.cat, p.scope.principal, entityID)
	}
	if _, baseExists := p.scope.cat.EntityRegistry[entityID]; baseExists {
		return p.scope.graphEntityReadable(entityID)
	}
	if p.scope.graphEntityReadable(entityID) {
		return true
	}
	if p.scope.synthetic != nil {
		if _, ok := p.scope.synthetic.Ledger.Mentions[entityID]; ok {
			if p.baseView == nil {
				return true
			}
			if _, inBase := p.baseView.mentions[entityID]; !inBase {
				return true
			}
		}
	}
	if p.baseView != nil {
		return p.baseView.CanReadEntity(entityID)
	}
	return false
}

func (p overlayRedactionPolicy) CanReadObservation(observationID string) bool {
	if p.includeOverlay && p.scope.synthetic != nil {
		if _, ok := p.scope.synthetic.Ledger.Observations[observationID]; ok {
			return p.scope.observationActive(observationID)
		}
	}
	if p.baseView != nil {
		return p.baseView.CanReadObservation(observationID)
	}
	if p.scope.baseState != nil {
		if _, ok := p.scope.baseState.Ledger.Observations[observationID]; ok &&
			domain.IsObservationActive(p.scope.baseState.Ledger, observationID, 0) {
			return true
		}
	}
	return false
}

func (p overlayRedactionPolicy) CanSeeActiveLink(linkID string) bool {
	if p.includeOverlay {
		for _, req := range p.scope.index.peerRevokes {
			if req.LinkID == linkID {
				return false
			}
		}
		for _, req := range p.scope.index.peerProposes {
			if req.LinkID == linkID {
				return p.scope.graphEntityReadable(req.SourceEntityID) && p.scope.graphEntityReadable(req.TargetEntityID)
			}
		}
	}
	link, ok := p.scope.cat.PeerLinks[linkID]
	if !ok || link.Status != domain.PeerLinkActive {
		return false
	}
	if p.includeOverlay {
		return p.scope.graphEntityReadable(link.SourceEntityID) && p.scope.graphEntityReadable(link.TargetEntityID)
	}
	if p.baseView != nil {
		return p.baseView.CanSeeActiveLink(linkID)
	}
	return wikiCanReadEntity(p.scope.cat, p.scope.principal, link.SourceEntityID) &&
		wikiCanReadEntity(p.scope.cat, p.scope.principal, link.TargetEntityID)
}

func (h *overlayHandlers) overlayUnresolvedComments(
	ctx context.Context,
	access overlayAccess,
) (map[string]int, *overlayError) {
	counts := make(map[string]int)
	if h.service.comments == nil {
		return counts, nil
	}
	comments, err := h.service.comments.ListReviewComments(ctx, collab.CommentTarget{
		Kind:      collab.CommentTargetOverlay,
		ID:        access.meta.OverlayID,
		SpacePath: access.meta.SpacePath,
	})
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	for _, comment := range comments {
		if comment.Resolved {
			continue
		}
		if entityID, ok := overlayGraphCommentAnchorID(comment.AnchorRef); ok {
			counts[entityID]++
		}
	}
	return counts, nil
}

func overlayGraphCommentAnchorID(anchorRef string) (string, bool) {
	if entityID, ok := overlayAnchorEntityID(anchorRef); ok {
		return entityID, true
	}
	mentionID, ok := strings.CutPrefix(anchorRef, "mention:")
	if !ok || mentionID == "" {
		return "", false
	}
	return mentionID, true
}

func (h *overlayHandlers) handleOverlayGraphDiff(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	overlayID := resolveRouteParam(r, "overlayID")
	access, oerr := h.service.loadOverlay(r.Context(), authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	query, oerr := parseOverlayQuery(r)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	params, oerr := overlayReadParamsFromQuery(query)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if oerr := validateOverlayReadRevision(params.rev, params.includeWorking, access.meta.CurrentRev); oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	diffOnly := true
	if raw := query.Get("diff_only"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeOverlayFailure(w, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid diff_only"))
			return
		}
		diffOnly = parsed
	}
	maxNodes := overlayGraphDefaultMaxNodes
	if raw := query.Get("max_nodes"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeOverlayFailure(w, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid max_nodes"))
			return
		}
		maxNodes = parsed
	}
	if maxNodes > overlayGraphHardMaxNodes {
		maxNodes = overlayGraphHardMaxNodes
	}
	centerEntityID := strings.TrimSpace(query.Get("center_entity_id"))

	items, err := h.service.store.LoadOverlayMaterializedItems(r.Context(), overlayID, params.rev, params.includeWorking)
	if err != nil {
		writeOverlayFailure(w, overlayStoreFailure(err))
		return
	}
	baseState, ontos, oerr := h.overlayBaseState(r.Context(), access, principal)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	synthetic, err := domain.SynthesizeOverlaySpaceState(*baseState, ontos, items)
	if err != nil {
		if overlayCorrectableSynthesisError(err) {
			writeOverlayFailure(w, overlayErr(http.StatusBadRequest, "INVALID_INPUT", err.Error()))
			return
		}
		writeInternalError(w)
		return
	}
	baseSynthetic, err := domain.SynthesizeOverlaySpaceState(*baseState, ontos, nil)
	if err != nil {
		writeInternalError(w)
		return
	}
	commentCounts, oerr := h.overlayUnresolvedComments(r.Context(), access)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	resp := buildOverlayGraphDiff(access, principal, baseState, ontos, baseSynthetic.Adjacency, synthetic, items, commentCounts, diffOnly, centerEntityID, maxNodes)
	WriteJSON(w, http.StatusOK, resp)
}

func buildOverlayGraphDiff(
	access overlayAccess,
	principal protocol.CallerPrincipal,
	baseState *domain.SpaceState,
	ontos []domain.OntologyLayer,
	baseAdj domain.AdjacencyIndex,
	synthetic domain.SpaceState,
	items map[string]domain.OverlayItem,
	commentCounts map[string]int,
	diffOnly bool,
	centerEntityID string,
	maxNodes int,
) overlayGraphDiffResp {
	index := indexOverlayItems(items)
	activity := domain.NewLedgerActivityIndex(synthetic.Ledger, 0)
	scope := overlayReadScope{
		cat:          access.catalog,
		principal:    principal,
		overlaySpace: access.meta.SpacePath,
		index:        index,
		synthetic:    &synthetic,
		baseState:    baseState,
		activity:     &activity,
	}
	changes := collectOverlayChanges(access.catalog, baseState, ontos, synthetic, items, index.entityRegs)
	edges := buildOverlayGraphEdges(scope, baseAdj, synthetic.Adjacency, index)
	overlayPromoteLocalEdgeEndpoints(scope, changes, edges)
	changedNodes := overlayChangedGraphNodes(scope, changes)
	contextNodes := overlayContextGraphNodes(scope, changedNodes, baseAdj, synthetic.Adjacency, edges, diffOnly, centerEntityID)
	ordered := orderOverlayGraphNodes(changedNodes, contextNodes, centerEntityID)
	totalChanged := len(changedNodes)
	truncated := len(ordered) > maxNodes
	if truncated {
		ordered = ordered[:maxNodes]
	}
	degrees := overlayAuthorizedDegrees(scope, baseAdj, synthetic.Adjacency)
	ordered, selected := annotateOverlayGraphNodes(scope, ordered, degrees, commentCounts)
	return overlayGraphDiffResp{
		Nodes:                ordered,
		Edges:                filterOverlayGraphEdges(edges, selected),
		Truncated:            truncated,
		TotalChangedEntities: totalChanged,
	}
}

func overlayPromoteLocalEdgeEndpoints(
	scope overlayReadScope,
	changes map[string]*overlayEntityChange,
	edges []overlayGraphEdge,
) {
	for _, edge := range edges {
		if edge.Status == overlayStatusBaseUnchanged {
			continue
		}
		for _, entityID := range []string{edge.From, edge.To} {
			if !scope.graphEntityReadable(entityID) {
				continue
			}
			if meta, baseExists := scope.cat.EntityRegistry[entityID]; baseExists {
				if meta.OwnerSpacePath != scope.overlaySpace {
					continue
				}
			} else {
				if _, baseMention := scope.baseState.Ledger.Mentions[entityID]; !baseMention {
					continue
				}
				if _, candidate := scope.candidateMention(entityID); !candidate {
					continue
				}
			}
			change, ok := changes[entityID]
			if !ok {
				change = &overlayEntityChange{}
				changes[entityID] = change
			}
			change.setStatus(overlayStatusModified)
		}
	}
}

func overlayChangedGraphNodes(
	scope overlayReadScope,
	changes map[string]*overlayEntityChange,
) map[string]overlayGraphNode {
	changed := make(map[string]overlayGraphNode)
	for entityID, change := range changes {
		if change.status == "" || !scope.graphEntityReadable(entityID) {
			continue
		}
		changed[entityID] = overlayGraphNode{
			EntityID:        entityID,
			Status:          change.status,
			WikiChanged:     change.wikiChanged,
			AddedClaims:     change.addedClaims,
			RetractedClaims: change.retractedClaims,
		}
	}
	return changed
}

func overlayAuthorizedDegrees(
	scope overlayReadScope,
	baseAdj, syntheticAdj domain.AdjacencyIndex,
) map[string]int {
	keysByEntity := make(map[string]map[overlayAdjacencyEdgeKey]bool)
	add := func(adj domain.AdjacencyIndex) {
		for entityID, edges := range adj.NeighborsByEntity {
			for _, edge := range edges {
				if !scope.edgeReadable(edge.FromEntity, edge.ToEntity) {
					continue
				}
				if keysByEntity[entityID] == nil {
					keysByEntity[entityID] = make(map[overlayAdjacencyEdgeKey]bool)
				}
				keysByEntity[entityID][overlayAdjacencyEdgeKeyOf(edge)] = true
			}
		}
	}
	add(baseAdj)
	add(syntheticAdj)
	degrees := make(map[string]int, len(keysByEntity))
	for entityID, keys := range keysByEntity {
		degrees[entityID] = len(keys)
	}
	return degrees
}

func overlayContextGraphNodes(
	scope overlayReadScope,
	changedNodes map[string]overlayGraphNode,
	baseAdj, syntheticAdj domain.AdjacencyIndex,
	edges []overlayGraphEdge,
	diffOnly bool,
	centerEntityID string,
) map[string]overlayGraphNode {
	contextNodes := make(map[string]overlayGraphNode)
	addContext := func(entityID string) {
		if entityID == "" {
			return
		}
		if _, changed := changedNodes[entityID]; changed {
			return
		}
		if _, exists := contextNodes[entityID]; exists {
			return
		}
		if !scope.graphEntityReadable(entityID) {
			return
		}
		contextNodes[entityID] = overlayGraphNode{EntityID: entityID, Status: overlayStatusBaseUnchanged}
	}
	addNeighbors := func(entityID string) {
		for _, edge := range syntheticAdj.NeighborsByEntity[entityID] {
			addContext(edge.ToEntity)
		}
		for _, edge := range baseAdj.NeighborsByEntity[entityID] {
			addContext(edge.ToEntity)
		}
	}
	for _, edge := range edges {
		if edge.Status == overlayStatusBaseUnchanged {
			continue
		}
		addContext(edge.From)
		addContext(edge.To)
	}
	if !diffOnly {
		for entityID := range changedNodes {
			addNeighbors(entityID)
		}
	}
	if centerEntityID != "" && scope.graphEntityReadable(centerEntityID) {
		if _, changed := changedNodes[centerEntityID]; !changed {
			contextNodes[centerEntityID] = overlayGraphNode{EntityID: centerEntityID, Status: overlayStatusBaseUnchanged}
		}
		addNeighbors(centerEntityID)
	}
	return contextNodes
}

func orderOverlayGraphNodes(
	changedNodes, contextNodes map[string]overlayGraphNode,
	centerEntityID string,
) []overlayGraphNode {
	ordered := make([]overlayGraphNode, 0, len(changedNodes)+len(contextNodes))
	if centerEntityID != "" {
		if node, ok := changedNodes[centerEntityID]; ok {
			ordered = append(ordered, node)
		} else if node, ok := contextNodes[centerEntityID]; ok {
			ordered = append(ordered, node)
		}
	}
	for _, entityID := range slices.Sorted(maps.Keys(changedNodes)) {
		if entityID != centerEntityID {
			ordered = append(ordered, changedNodes[entityID])
		}
	}
	for _, entityID := range slices.Sorted(maps.Keys(contextNodes)) {
		if entityID != centerEntityID {
			ordered = append(ordered, contextNodes[entityID])
		}
	}
	return ordered
}

func annotateOverlayGraphNodes(
	scope overlayReadScope,
	ordered []overlayGraphNode,
	degrees map[string]int,
	commentCounts map[string]int,
) ([]overlayGraphNode, map[string]bool) {
	selected := make(map[string]bool, len(ordered))
	for i := range ordered {
		node := ordered[i]
		node.TotalDegree = degrees[node.EntityID]
		node.FoldedSuperNode = node.TotalDegree >= domain.DefaultSuperNodeDegreeThreshold
		node.CommentCount = commentCounts[node.EntityID]
		if mention, ok := scope.candidateMention(node.EntityID); ok {
			node.IsUnregisteredMention = true
			node.SurfaceText = mention.SurfaceText
			node.EntityKind = mention.EntityKind
		}
		ordered[i] = node
		selected[node.EntityID] = true
	}
	return ordered, selected
}

func filterOverlayGraphEdges(edges []overlayGraphEdge, selected map[string]bool) []overlayGraphEdge {
	filtered := make([]overlayGraphEdge, 0, len(edges))
	for _, edge := range edges {
		if selected[edge.From] && selected[edge.To] {
			filtered = append(filtered, edge)
		}
	}
	slices.SortFunc(filtered, compareOverlayGraphEdge)
	return filtered
}

type overlayAdjacencyEdgeKey struct {
	from      string
	to        string
	predicate string
	fromRole  int
	toRole    int
	candidate bool
}

func overlayAdjacencyEdgeKeyOf(edge domain.AdjacencyEdge) overlayAdjacencyEdgeKey {
	return overlayAdjacencyEdgeKey{
		from:      edge.FromEntity,
		to:        edge.ToEntity,
		predicate: edge.Predicate,
		fromRole:  edge.FromRoleIdx,
		toRole:    edge.ToRoleIdx,
		candidate: edge.IsCandidate,
	}
}

func buildOverlayGraphEdges(
	scope overlayReadScope,
	baseAdj, syntheticAdj domain.AdjacencyIndex,
	index overlayItemIndex,
) []overlayGraphEdge {
	baseEdges := overlayAdjacencyEdgeKeys(baseAdj)
	out := make([]overlayGraphEdge, 0)
	out, syntheticEdges := appendSyntheticGraphEdges(out, scope, syntheticAdj, baseEdges)
	out = appendRemovedGraphEdges(out, scope, baseAdj, syntheticEdges)
	return appendPeerGraphEdges(out, scope, index)
}

func overlayAdjacencyEdgeKeys(adj domain.AdjacencyIndex) map[overlayAdjacencyEdgeKey]bool {
	keys := make(map[overlayAdjacencyEdgeKey]bool)
	for _, edges := range adj.NeighborsByEntity {
		for _, edge := range edges {
			keys[overlayAdjacencyEdgeKeyOf(edge)] = true
		}
	}
	return keys
}

func appendSyntheticGraphEdges(
	out []overlayGraphEdge,
	scope overlayReadScope,
	adj domain.AdjacencyIndex,
	baseEdges map[overlayAdjacencyEdgeKey]bool,
) ([]overlayGraphEdge, map[overlayAdjacencyEdgeKey]bool) {
	syntheticEdges := make(map[overlayAdjacencyEdgeKey]bool)
	for _, edges := range adj.NeighborsByEntity {
		for _, edge := range edges {
			key := overlayAdjacencyEdgeKeyOf(edge)
			syntheticEdges[key] = true
			if !scope.edgeReadable(edge.FromEntity, edge.ToEntity) {
				continue
			}
			status := overlayStatusAdded
			if baseEdges[key] {
				status = overlayStatusBaseUnchanged
			}
			out = append(out, overlayGraphEdge{
				From:        edge.FromEntity,
				To:          edge.ToEntity,
				Predicate:   edge.Predicate,
				Status:      status,
				IsCandidate: edge.IsCandidate,
			})
		}
	}
	return out, syntheticEdges
}

func appendRemovedGraphEdges(
	out []overlayGraphEdge,
	scope overlayReadScope,
	adj domain.AdjacencyIndex,
	syntheticEdges map[overlayAdjacencyEdgeKey]bool,
) []overlayGraphEdge {
	for _, edges := range adj.NeighborsByEntity {
		for _, edge := range edges {
			if syntheticEdges[overlayAdjacencyEdgeKeyOf(edge)] || !scope.edgeReadable(edge.FromEntity, edge.ToEntity) {
				continue
			}
			out = append(out, overlayGraphEdge{
				From:        edge.FromEntity,
				To:          edge.ToEntity,
				Predicate:   edge.Predicate,
				Status:      overlayStatusRemoved,
				IsCandidate: edge.IsCandidate,
			})
		}
	}
	return out
}

func appendPeerGraphEdges(
	out []overlayGraphEdge,
	scope overlayReadScope,
	index overlayItemIndex,
) []overlayGraphEdge {
	for _, req := range index.peerProposes {
		if !scope.edgeReadable(req.SourceEntityID, req.TargetEntityID) {
			continue
		}
		out = append(out, overlayGraphEdge{
			From:        req.SourceEntityID,
			To:          req.TargetEntityID,
			Predicate:   req.Predicate,
			Status:      overlayStatusAdded,
			LinkID:      req.LinkID,
			IsCandidate: true,
		})
	}
	for _, req := range index.peerRevokes {
		link, ok := scope.cat.PeerLinks[req.LinkID]
		if !ok || !scope.edgeReadable(link.SourceEntityID, link.TargetEntityID) {
			continue
		}
		out = append(out, overlayGraphEdge{
			From:      link.SourceEntityID,
			To:        link.TargetEntityID,
			Predicate: link.Predicate,
			Status:    overlayStatusRemoved,
			LinkID:    link.LinkID,
		})
	}
	return out
}

func compareOverlayGraphEdge(a, b overlayGraphEdge) int {
	if c := cmp.Compare(a.From, b.From); c != 0 {
		return c
	}
	if c := cmp.Compare(a.To, b.To); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Predicate, b.Predicate); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Status, b.Status); c != 0 {
		return c
	}
	if c := cmp.Compare(a.LinkID, b.LinkID); c != 0 {
		return c
	}
	if a.IsCandidate != b.IsCandidate {
		if a.IsCandidate {
			return 1
		}
		return -1
	}
	return 0
}

type overlayChangeCollector struct {
	cat                domain.CatalogState
	baseState          *domain.SpaceState
	synthetic          domain.SpaceState
	ontos              []domain.OntologyLayer
	onto               domain.EffectiveOntology
	baseActivity       domain.LedgerActivityIndex
	synActivity        domain.LedgerActivityIndex
	baseCanon          domain.MentionResolution
	synCanon           domain.MentionResolution
	entityRegs         map[string]domain.EntityMeta
	changes            map[string]*overlayEntityChange
	canonicalByMention map[string]string
	mentionsByObs      map[string][]string
	claimsByObs        map[string][]domain.Claim
	scalarMentions     map[string]bool
	entityMentions     map[string]bool
}

func collectOverlayChanges(
	cat domain.CatalogState,
	baseState *domain.SpaceState,
	ontos []domain.OntologyLayer,
	synthetic domain.SpaceState,
	items map[string]domain.OverlayItem,
	entityRegs map[string]domain.EntityMeta,
) map[string]*overlayEntityChange {
	collector := newOverlayChangeCollector(cat, baseState, ontos, synthetic, entityRegs)
	for _, key := range slices.Sorted(maps.Keys(items)) {
		collector.apply(items[key])
	}
	collector.collectClaimDeltas()
	return collector.changes
}

func newOverlayChangeCollector(
	cat domain.CatalogState,
	baseState *domain.SpaceState,
	ontos []domain.OntologyLayer,
	synthetic domain.SpaceState,
	entityRegs map[string]domain.EntityMeta,
) *overlayChangeCollector {
	onto := domain.ResolveEffectiveOntology(ontos, synthetic.Ontology, nil, "")
	collector := &overlayChangeCollector{
		cat:                cat,
		baseState:          baseState,
		synthetic:          synthetic,
		ontos:              ontos,
		onto:               onto,
		baseActivity:       domain.NewLedgerActivityIndex(baseState.Ledger, 0),
		synActivity:        domain.NewLedgerActivityIndex(synthetic.Ledger, 0),
		baseCanon:          domain.ResolveCanonicalMentions(baseState.Ledger, 0),
		synCanon:           domain.ResolveCanonicalMentions(synthetic.Ledger, 0),
		entityRegs:         entityRegs,
		changes:            make(map[string]*overlayEntityChange),
		canonicalByMention: domain.ResolveCanonicalMentions(synthetic.Ledger, 0).CanonicalByMention,
		mentionsByObs:      make(map[string][]string),
		claimsByObs:        make(map[string][]domain.Claim),
	}
	for _, mention := range synthetic.Ledger.Mentions {
		collector.mentionsByObs[mention.ObsID] = append(collector.mentionsByObs[mention.ObsID], mention.ID)
	}
	for _, claim := range synthetic.Ledger.Claims {
		collector.claimsByObs[claim.ObsID] = append(collector.claimsByObs[claim.ObsID], claim)
	}
	collector.scalarMentions = make(map[string]bool)
	collector.entityMentions = make(map[string]bool)
	collector.indexMentionRoles(baseState.Ledger.Claims)
	collector.indexMentionRoles(synthetic.Ledger.Claims)
	return collector
}

func (c *overlayChangeCollector) indexMentionRoles(claims map[string]domain.Claim) {
	for _, claim := range claims {
		for i, raw := range claim.ArgMentionIDs {
			if raw == "" {
				continue
			}
			if overlayClaimArgIsScalar(c.onto, claim, i) {
				c.scalarMentions[raw] = true
			} else {
				c.entityMentions[raw] = true
			}
		}
	}
}

func overlayClaimArgIsScalar(onto domain.EffectiveOntology, claim domain.Claim, index int) bool {
	if slices.Contains(claim.ScalarArgIndexes, index) {
		return true
	}
	term, ok := onto.Terms[claim.Predicate]
	if !ok || len(term.Roles) != len(claim.ArgMentionIDs) {
		return false
	}
	kind := term.Roles[index].EntityKind
	return kind == "" || kind == "string"
}

func (c *overlayChangeCollector) ensure(entityID string) *overlayEntityChange {
	change, ok := c.changes[entityID]
	if !ok {
		change = &overlayEntityChange{}
		c.changes[entityID] = change
	}
	return change
}

func (c *overlayChangeCollector) mark(entityID, status string) {
	if entityID == "" {
		return
	}
	c.ensure(entityID).setStatus(status)
}

func (c *overlayChangeCollector) markReferenced(entityID string) {
	if entityID == "" {
		return
	}
	if _, baseExists := c.cat.EntityRegistry[entityID]; baseExists {
		c.mark(entityID, overlayStatusModified)
		return
	}
	if _, regExists := c.entityRegs[entityID]; regExists {
		c.mark(entityID, overlayStatusAdded)
		return
	}
	if _, baseMention := c.baseState.Ledger.Mentions[entityID]; baseMention {
		if _, stillPresent := c.synthetic.Ledger.Mentions[entityID]; stillPresent {
			c.mark(entityID, overlayStatusModified)
		}
		return
	}
	if mention, ok := c.synthetic.Ledger.Mentions[entityID]; ok && mention.SurfaceOnly {
		c.mark(entityID, overlayStatusAdded)
	}
}

func (c *overlayChangeCollector) canonical(entityID string) string {
	if mapped, ok := c.canonicalByMention[entityID]; ok && mapped != "" {
		return mapped
	}
	return entityID
}

func (c *overlayChangeCollector) markMentionReferenced(mentionID string) {
	if mentionID == "" {
		return
	}
	if c.scalarMentions[mentionID] && !c.entityMentions[mentionID] && !c.activeSurfaceMention(mentionID) {
		return
	}
	c.markReferenced(c.canonical(mentionID))
}

func (c *overlayChangeCollector) activeSurfaceMention(mentionID string) bool {
	mention, ok := c.synthetic.Ledger.Mentions[mentionID]
	if !ok || !mention.SurfaceOnly {
		return false
	}
	return c.synActivity.IsObservationActive(mention.ObsID)
}

func (c *overlayChangeCollector) apply(item domain.OverlayItem) {
	switch item.Kind {
	case domain.ItemEntityReg:
		c.applyEntityReg(item)
	case domain.ItemWikiDoc:
		c.applyWikiDoc(item)
	case domain.ItemClaim:
		c.applyClaim(item)
	case domain.ItemObservation:
		c.applyObservation(item)
	case domain.ItemMention:
		c.applyMention(item)
	case domain.ItemMentionLink:
		c.applyMentionLink(item)
	case domain.ItemTombstone:
		c.applyTombstone(item)
	case domain.ItemPeerLinkPropose:
		c.applyPeerLinkPropose(item)
	case domain.ItemPeerLinkRevoke:
		c.applyPeerLinkRevoke(item)
	}
}

func (c *overlayChangeCollector) applyEntityReg(item domain.OverlayItem) {
	if item.EntityReg == nil {
		return
	}
	entityID := item.EntityReg.EntityID
	baseMeta, exists := c.cat.EntityRegistry[entityID]
	if !exists {
		c.mark(entityID, overlayStatusAdded)
		return
	}
	if !overlayEntityMetaEquivalent(baseMeta, *item.EntityReg, c.baseState.SpacePath) {
		c.mark(entityID, overlayStatusModified)
	}
}

func (c *overlayChangeCollector) applyWikiDoc(item domain.OverlayItem) {
	if item.WikiDoc == nil {
		return
	}
	entityID := item.WikiDoc.EntityID
	change := c.ensure(entityID)
	change.wikiChanged = true
	if _, exists := c.cat.EntityRegistry[entityID]; !exists {
		change.setStatus(overlayStatusAdded)
		return
	}
	if item.WikiDoc.Deleted {
		change.setStatus(overlayStatusRemoved)
		return
	}
	change.setStatus(overlayStatusModified)
}

func (c *overlayChangeCollector) applyClaim(item domain.OverlayItem) {
	_ = item
}

func (c *overlayChangeCollector) applyObservation(item domain.OverlayItem) {
	if item.Observation == nil {
		return
	}
	obsID := item.Observation.ID
	if _, exists := c.baseState.Ledger.Observations[obsID]; exists {
		return
	}
	c.markObservationEntities(obsID)
}

func (c *overlayChangeCollector) applyMention(item domain.OverlayItem) {
	if item.Mention == nil {
		return
	}
	if _, exists := c.baseState.Ledger.Mentions[item.Mention.ID]; exists {
		return
	}
	c.markMentionReferenced(item.Mention.ID)
}

func (c *overlayChangeCollector) applyMentionLink(item domain.OverlayItem) {
	if item.MentionLink == nil {
		return
	}
	if _, exists := c.baseState.Ledger.MentionLinks[item.MentionLink.ID]; exists {
		return
	}
	c.markMentionReferenced(item.MentionLink.LeftMentionID)
	c.markMentionReferenced(item.MentionLink.RightMentionID)
}

func (c *overlayChangeCollector) applyTombstone(item domain.OverlayItem) {
	if item.Tombstone == nil {
		return
	}
	tomb := item.Tombstone
	switch tomb.TargetKind {
	case domain.TargetClaim:
	case domain.TargetObservation:
		c.markObservationEntities(tomb.TargetID)
	case domain.TargetMentionLink:
		c.applyTombstoneMentionLink(tomb.TargetID)
	case domain.TargetTombstone:
		c.applyTombstoneTombstone(tomb.TargetID)
	}
}

func (c *overlayChangeCollector) applyPeerLinkPropose(item domain.OverlayItem) {
	if item.PeerLinkPropose == nil {
		return
	}
	req := item.PeerLinkPropose
	c.markLocalPeerEntity(req.SourceSpacePath, req.SourceEntityID)
	c.markLocalPeerEntity(req.TargetSpacePath, req.TargetEntityID)
}

func (c *overlayChangeCollector) applyPeerLinkRevoke(item domain.OverlayItem) {
	if item.PeerLinkRevoke == nil {
		return
	}
	link, ok := c.cat.PeerLinks[item.PeerLinkRevoke.LinkID]
	if !ok {
		return
	}
	c.markLocalPeerEntity(link.SourceSpacePath, link.SourceEntityID)
	c.markLocalPeerEntity(link.TargetSpacePath, link.TargetEntityID)
}

func (c *overlayChangeCollector) markLocalPeerEntity(spacePath, entityID string) {
	if entityID == "" {
		return
	}
	if spacePath == "" || spacePath == c.synthetic.SpacePath {
		c.markReferenced(entityID)
	}
}

func (c *overlayChangeCollector) applyTombstoneTombstone(tombstoneID string) {
	tomb, ok := c.baseState.Ledger.Tombstones[tombstoneID]
	if !ok {
		tomb, ok = c.synthetic.Ledger.Tombstones[tombstoneID]
	}
	if !ok {
		return
	}
	switch tomb.TargetKind {
	case domain.TargetObservation:
		c.markObservationEntities(tomb.TargetID)
	case domain.TargetMentionLink:
		c.applyTombstoneMentionLink(tomb.TargetID)
	}
}

func (c *overlayChangeCollector) applyTombstoneMentionLink(linkID string) {
	link, ok := c.baseState.Ledger.MentionLinks[linkID]
	if !ok {
		link, ok = c.synthetic.Ledger.MentionLinks[linkID]
	}
	if !ok {
		return
	}
	c.markMentionReferenced(link.LeftMentionID)
	c.markMentionReferenced(link.RightMentionID)
}

func (c *overlayChangeCollector) markObservationEntities(obsID string) {
	for _, mentionID := range c.mentionsByObs[obsID] {
		c.markMentionReferenced(mentionID)
	}
	for _, claim := range c.claimsByObs[obsID] {
		for _, entityID := range c.claimEntityIDs(claim, c.synCanon) {
			c.markReferenced(entityID)
		}
	}
}

func (c *overlayChangeCollector) collectClaimDeltas() {
	claimIDs := make(map[string]bool, len(c.baseState.Ledger.Claims)+len(c.synthetic.Ledger.Claims))
	for id := range c.baseState.Ledger.Claims {
		claimIDs[id] = true
	}
	for id := range c.synthetic.Ledger.Claims {
		claimIDs[id] = true
	}
	for _, claimID := range slices.Sorted(maps.Keys(claimIDs)) {
		baseActive := c.baseActivity.IsClaimActive(claimID)
		synActive := c.synActivity.IsClaimActive(claimID)
		if baseActive == synActive {
			continue
		}
		claim, ok := c.synthetic.Ledger.Claims[claimID]
		canon := c.synCanon
		if !ok {
			claim, ok = c.baseState.Ledger.Claims[claimID]
			canon = c.baseCanon
		}
		if !ok {
			continue
		}
		for _, entityID := range c.claimEntityIDs(claim, canon) {
			c.markReferenced(entityID)
			change, ok := c.changes[entityID]
			if !ok {
				continue
			}
			if synActive && !baseActive {
				change.addedClaims++
			} else if baseActive && !synActive {
				change.retractedClaims++
			}
		}
	}
}

func (c *overlayChangeCollector) claimEntityIDs(
	claim domain.Claim,
	canon domain.MentionResolution,
) []string {
	seen := make(map[string]bool, len(claim.ArgMentionIDs))
	out := make([]string, 0, len(claim.ArgMentionIDs))
	for i, raw := range claim.ArgMentionIDs {
		if overlayClaimArgIsScalar(c.onto, claim, i) {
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
		out = append(out, entityID)
	}
	return out
}

func overlayEntityMetaEquivalent(base, reg domain.EntityMeta, overlaySpace string) bool {
	owner := reg.OwnerSpacePath
	if owner == "" {
		owner = overlaySpace
	}
	baseOwner := base.OwnerSpacePath
	if baseOwner == "" {
		baseOwner = overlaySpace
	}
	if base.EntityID != reg.EntityID || baseOwner != owner {
		return false
	}
	if reg.Visibility != "" && reg.Visibility != base.Visibility {
		return false
	}
	if base.AutoAcceptLinks != reg.AutoAcceptLinks {
		return false
	}
	if base.Archived != reg.Archived || base.ArchivedAtSeq != reg.ArchivedAtSeq ||
		base.ArchivedBy != reg.ArchivedBy || base.ArchiveBatchID != reg.ArchiveBatchID ||
		base.ArchiveMode != reg.ArchiveMode {
		return false
	}
	return base.EffectiveObjectKind() == reg.EffectiveObjectKind()
}

func (h *overlayHandlers) handleOverlayEntityRead(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	overlayID := resolveRouteParam(r, "overlayID")
	entityID := resolveRouteParam(r, "entityID")
	access, oerr := h.service.loadOverlay(r.Context(), authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	query, oerr := parseOverlayQuery(r)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	params, oerr := overlayReadParamsFromQuery(query)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	if oerr := validateOverlayReadRevision(params.rev, params.includeWorking, access.meta.CurrentRev); oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	items, err := h.service.store.LoadOverlayMaterializedItems(r.Context(), overlayID, params.rev, params.includeWorking)
	if err != nil {
		writeOverlayFailure(w, overlayStoreFailure(err))
		return
	}
	index := indexOverlayItems(items)
	scope := overlayReadScope{
		cat:          access.catalog,
		principal:    principal,
		overlaySpace: access.meta.SpacePath,
		index:        index,
	}
	if !scope.directEntityReadable(entityID) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "entity not found")
		return
	}
	baseState, ontos, oerr := h.overlayBaseState(r.Context(), access, principal)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	synthetic, err := domain.SynthesizeOverlaySpaceState(*baseState, ontos, items)
	if err != nil {
		if overlayCorrectableSynthesisError(err) {
			writeOverlayFailure(w, overlayErr(http.StatusBadRequest, "INVALID_INPUT", err.Error()))
			return
		}
		writeInternalError(w)
		return
	}
	scope.synthetic = &synthetic
	scope.baseState = baseState
	activity := domain.NewLedgerActivityIndex(synthetic.Ledger, 0)
	scope.activity = &activity
	baseView, err := h.loadOverlayWikiView(r.Context(), access, principal)
	if err != nil {
		writeInternalError(w)
		return
	}
	scope.baseView = baseView
	resp, err := h.overlayEntityReadResponse(r.Context(), access, scope, baseState, synthetic, items, entityID)
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (h *overlayHandlers) overlayEntityReadResponse(
	ctx context.Context,
	access overlayAccess,
	scope overlayReadScope,
	baseState *domain.SpaceState,
	synthetic domain.SpaceState,
	items map[string]domain.OverlayItem,
	entityID string,
) (overlayEntityReadResp, error) {
	baseMeta, baseExists := access.catalog.EntityRegistry[entityID]
	reg, regExists := scope.index.entityRegs[entityID]
	owner, visibility, objectKind := overlayEntityMetadata(access, baseExists, baseMeta, regExists, reg)
	inOverlaySpace := owner == access.meta.SpacePath
	baseDoc, err := h.loadOverlayBaseWikiDoc(ctx, entityID, baseExists)
	if err != nil {
		return overlayEntityReadResp{}, err
	}
	baseMarkdown, baseVersion := overlayBaseMarkdown(baseDoc, scope, entityID)
	if !inOverlaySpace {
		ownerState, stateErr := h.service.client.rawState(ctx, owner)
		if stateErr != nil || ownerState == nil {
			return overlayEntityReadResp{}, errors.New("read outside entity owner state")
		}
		ownerOntos, oerr := overlayCollectEffectiveOntology(ctx, h.service.client, access, scope.principal, owner, ownerState)
		if oerr != nil {
			return overlayEntityReadResp{}, errors.New("resolve outside entity ontology")
		}
		return overlayEntityReadResp{
			ObjectKind:     objectKind,
			EntityKind:     overlayEntityKindFromState(ownerOntos, ownerState, entityID),
			Owner:          owner,
			Visibility:     visibility,
			InOverlaySpace: &inOverlaySpace,
			Status:         overlayStatusBaseUnchanged,
			Content:        baseMarkdown,
			BaseMarkdown:   baseMarkdown,
			BaseVersion:    &baseVersion,
			Deleted:        false,
		}, nil
	}
	changes := collectOverlayChanges(access.catalog, baseState, nil, synthetic, items, scope.index.entityRegs)
	status := overlayStatusBaseUnchanged
	if change, ok := changes[entityID]; ok && change.status != "" {
		status = change.status
	}
	if doc, ok := scope.index.wikiDocs[entityID]; ok && doc.Deleted {
		status = overlayStatusRemoved
	}
	content, deleted := overlayEntityContent(scope.index.wikiDocs, entityID, baseDoc, scope)
	return overlayEntityReadResp{
		ObjectKind:     objectKind,
		EntityKind:     overlayEntityKind(synthetic, baseState, entityID),
		Owner:          owner,
		Visibility:     visibility,
		InOverlaySpace: &inOverlaySpace,
		Status:         status,
		Content:        content,
		BaseMarkdown:   baseMarkdown,
		BaseVersion:    &baseVersion,
		Deleted:        deleted,
	}, nil
}

func (h *overlayHandlers) loadOverlayBaseWikiDoc(
	ctx context.Context,
	entityID string,
	baseExists bool,
) (*collab.WikiDocument, error) {
	if !baseExists {
		return nil, nil
	}
	store := overlayReadOnlyWikiStore(h.service.client)
	if store == nil {
		return nil, nil
	}
	doc, err := store.GetWikiDocument(ctx, entityID, 0)
	if err == nil {
		return &doc, nil
	}
	if errors.Is(err, collab.ErrNotFound) {
		return nil, nil
	}
	return nil, err
}

func overlayReadOnlyWikiStore(client *ActorClient) collab.Store {
	store := wikiStoreForClient(client)
	for {
		wrapped, ok := store.(*wikiManifestCommitStore)
		if !ok {
			return store
		}
		store = wrapped.Store
	}
}

func (h *overlayHandlers) loadOverlayWikiView(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
) (*wikiReadView, error) {
	view := newWikiReadView(access.catalog, principal)
	paths := make([]string, 0, len(access.catalog.Spaces))
	for path := range access.catalog.Spaces {
		perm, err := domain.EffectivePermissions(access.catalog, principal, path)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		state, err := h.service.client.rawState(ctx, path)
		if err != nil || state == nil {
			continue
		}
		view.addLedger(path, state.Ledger)
	}
	return view, nil
}

func overlayBaseMarkdown(baseDoc *collab.WikiDocument, scope overlayReadScope, entityID string) (string, uint64) {
	if baseDoc == nil {
		return "", 0
	}
	basePolicy := overlayRedactionPolicy{scope: scope, baseView: scope.baseView}
	markdown, _ := collab.RedactWikiMarkdown(baseDoc.ContentMarkdown, collab.RedactionContext{
		EntityID: entityID,
		Policy:   basePolicy,
	})
	return markdown, baseDoc.Version
}

func overlayEntityContent(
	wikiDocs map[string]domain.OverlayWikiDoc,
	entityID string,
	baseDoc *collab.WikiDocument,
	scope overlayReadScope,
) (string, bool) {
	overlayPolicy := overlayRedactionPolicy{scope: scope, includeOverlay: true, baseView: scope.baseView}
	if doc, ok := wikiDocs[entityID]; ok {
		if doc.Deleted {
			return "", true
		}
		content, _ := collab.RedactWikiMarkdown(doc.ContentMarkdown, collab.RedactionContext{
			EntityID: entityID,
			Policy:   overlayPolicy,
		})
		return content, false
	}
	if baseDoc == nil {
		return "", false
	}
	content, _ := collab.RedactWikiMarkdown(baseDoc.ContentMarkdown, collab.RedactionContext{
		EntityID: entityID,
		Policy:   overlayPolicy,
	})
	return content, false
}

func overlayEntityMetadata(
	access overlayAccess,
	baseExists bool,
	baseMeta domain.EntityMeta,
	regExists bool,
	reg domain.EntityMeta,
) (string, domain.Visibility, domain.ObjectKind) {
	owner := access.meta.SpacePath
	visibility := domain.VisibilityInternal
	objectKind := domain.ObjectKindEntity
	if baseExists {
		owner = baseMeta.OwnerSpacePath
		visibility = baseMeta.Visibility
		objectKind = baseMeta.EffectiveObjectKind()
	} else if regExists {
		owner = reg.OwnerSpacePath
		if owner == "" {
			owner = access.meta.SpacePath
		}
		if reg.Visibility != "" {
			visibility = reg.Visibility
		}
		objectKind = reg.EffectiveObjectKind()
	}
	return owner, visibility, objectKind
}

func overlayEntityKind(synthetic domain.SpaceState, baseState *domain.SpaceState, entityID string) string {
	if kind := synthetic.Adjacency.EntityKinds[entityID]; kind != "" {
		return kind
	}
	if kind := baseState.Adjacency.EntityKinds[entityID]; kind != "" {
		return kind
	}
	if mention, ok := synthetic.Ledger.Mentions[entityID]; ok && mention.EntityKind != "" {
		return mention.EntityKind
	}
	if mention, ok := baseState.Ledger.Mentions[entityID]; ok {
		return mention.EntityKind
	}
	return ""
}

func overlayEntityKindFromState(
	ontos []domain.OntologyLayer,
	state *domain.SpaceState,
	entityID string,
) string {
	if state == nil {
		return ""
	}
	if synthetic, err := domain.SynthesizeOverlaySpaceState(*state, ontos, nil); err == nil {
		if kind := synthetic.Adjacency.EntityKinds[entityID]; kind != "" {
			return kind
		}
	} else {
		onto := domain.ResolveEffectiveOntology(ontos, state.Ontology, nil, "")
		adj := domain.RebuildSpaceAdjacency(onto, *state)
		if kind := adj.EntityKinds[entityID]; kind != "" {
			return kind
		}
	}
	if kind := state.Adjacency.EntityKinds[entityID]; kind != "" {
		return kind
	}
	if kind := state.Adjacency.EntityKinds[entityID]; kind != "" {
		return kind
	}
	canon := domain.ResolveCanonicalMentions(state.Ledger, 0)
	for _, id := range slices.Sorted(maps.Keys(state.Ledger.Mentions)) {
		mention := state.Ledger.Mentions[id]
		if id == entityID || canon.CanonicalByMention[id] == entityID {
			if mention.EntityKind != "" {
				return mention.EntityKind
			}
		}
	}
	return ""
}
