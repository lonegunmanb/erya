package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	overlayItemsDefaultLimit     = 200
	overlayItemsHardMaxLimit     = 500
	overlayItemsSnapshotAttempts = 4
	overlayItemsRedacted         = "[REDACTED]"
	overlayItemsBindingRedacted  = "redacted"
)

type overlayItemsRow struct {
	ItemKey  string             `json:"item_key"`
	Redacted bool               `json:"redacted"`
	Item     domain.OverlayItem `json:"item"`
}

type overlayItemsPage struct {
	Items          []overlayItemsRow `json:"items"`
	Total          int               `json:"total"`
	Limit          int               `json:"limit"`
	Offset         int               `json:"offset"`
	Rev            uint64            `json:"rev"`
	IncludeWorking bool              `json:"include_working"`
}

type overlayItemsSnapshot struct {
	meta  domain.OverlayMeta
	items map[string]domain.OverlayItem
	rev   uint64
}

type overlayItemsIndex struct {
	entityRegs   map[string]domain.EntityMeta
	observations map[string]domain.Observation
	mentions     map[string]domain.ScopedMention
	claims       map[string]domain.Claim
	mentionLinks map[string]domain.MentionLink
	tombstones   map[string]domain.Tombstone
	peerProposes map[string]domain.ProposePeerLinkReq
	peerRevokes  map[string]domain.RevokePeerLinkReq
}

type overlayItemsMentionResolution struct {
	canonical map[string]string
	members   map[string][]string
}

type overlayItemsVisibility struct {
	cat          domain.CatalogState
	principal    protocol.CallerPrincipal
	overlaySpace string
	scope        overlayReadScope
	items        overlayItemsIndex
	baseView     *wikiReadView
	baseState    *domain.SpaceState
	canonical    overlayItemsMentionResolution
}

type overlayItemsRedactionPolicy struct {
	vis overlayItemsVisibility
}

func (h *overlayHandlers) handleListOverlayItems(w http.ResponseWriter, r *http.Request) {
	authCtx, principal, ok := overlayCaller(r, w)
	if !ok {
		return
	}
	overlayID := resolveRouteParam(r, "overlayID")
	access, oerr := h.service.loadOverlayForItems(r.Context(), authCtx, principal, overlayID)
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
	itemsQuery, oerr := parseOverlayItemsQuery(query)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	snapshot, oerr := h.loadOverlayItemsSnapshot(r.Context(), access, overlayID, params)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	access.meta = snapshot.meta
	visibility, oerr := h.overlayItemsReadVisibility(r, access, principal, snapshot.items)
	if oerr != nil {
		writeOverlayFailure(w, oerr)
		return
	}
	visible := make([]overlayItemsRow, 0, len(snapshot.items))
	for _, key := range slices.Sorted(maps.Keys(snapshot.items)) {
		item := snapshot.items[key]
		if itemsQuery.kind != "" && item.Kind != itemsQuery.kind {
			continue
		}
		redactedItem, redacted, keep := redactOverlayItem(item, access, visibility)
		if !keep {
			continue
		}
		redactedItem = overlayItemSelectedPayload(redactedItem)
		visible = append(visible, overlayItemsRow{ItemKey: key, Redacted: redacted, Item: redactedItem})
	}
	total := len(visible)
	start := min(itemsQuery.offset, total)
	end := min(start+itemsQuery.limit, total)
	WriteJSON(w, http.StatusOK, overlayItemsPage{
		Items:          visible[start:end],
		Total:          total,
		Limit:          itemsQuery.limit,
		Offset:         itemsQuery.offset,
		Rev:            snapshot.rev,
		IncludeWorking: params.includeWorking,
	})
}

type overlayItemsQuery struct {
	kind   domain.OverlayItemKind
	limit  int
	offset int
}

func parseOverlayItemsQuery(query url.Values) (overlayItemsQuery, *overlayError) {
	out := overlayItemsQuery{limit: overlayItemsDefaultLimit}
	var oerr *overlayError
	if query.Has("kind") {
		out.kind, oerr = parseOverlayItemKindFilter(query.Get("kind"))
		if oerr != nil {
			return overlayItemsQuery{}, oerr
		}
	}
	if query.Has("limit") {
		out.limit, oerr = parseOverlayItemsLimit(query.Get("limit"))
		if oerr != nil {
			return overlayItemsQuery{}, oerr
		}
	}
	if query.Has("offset") {
		out.offset, oerr = parseOverlayItemsOffset(query.Get("offset"))
		if oerr != nil {
			return overlayItemsQuery{}, oerr
		}
	}
	return out, nil
}

func (s *OverlayService) loadOverlayForItems(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) (overlayAccess, *overlayError) {
	meta, oerr := s.getOverlayMeta(ctx, overlayID)
	if oerr != nil {
		return overlayAccess{}, oerr
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return overlayAccess{}, cerr
	}
	perm, err := domain.EffectivePermissions(cat, principal, meta.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return overlayAccess{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	}
	if derr := authorizeOverlayDelegation(authCtx, meta.SpacePath, collab.DelegationScopeDraftRead); derr != nil {
		return overlayAccess{}, derr
	}
	return overlayAccess{meta: meta, catalog: cat, perm: perm}, nil
}

func (h *overlayHandlers) loadOverlayItemsSnapshot(
	ctx context.Context,
	access overlayAccess,
	overlayID string,
	params overlayReadParams,
) (overlayItemsSnapshot, *overlayError) {
	if err := h.service.requireStore(); err != nil {
		return overlayItemsSnapshot{}, err
	}
	if params.rev > 0 {
		items, err := h.service.store.LoadOverlayMaterializedItems(ctx, overlayID, params.rev, params.includeWorking)
		if err != nil {
			return overlayItemsSnapshot{}, overlayStoreFailure(err)
		}
		return overlayItemsSnapshot{meta: access.meta, items: items, rev: params.rev}, nil
	}
	for range overlayItemsSnapshotAttempts {
		meta, oerr := h.service.getOverlayMeta(ctx, overlayID)
		if oerr != nil {
			return overlayItemsSnapshot{}, oerr
		}
		if oerr := validateOverlayReadRevision(params.rev, params.includeWorking, meta.CurrentRev); oerr != nil {
			return overlayItemsSnapshot{}, oerr
		}
		items, err := h.service.store.LoadOverlayMaterializedItems(ctx, overlayID, meta.CurrentRev, params.includeWorking)
		if err != nil {
			if params.includeWorking && errors.Is(err, domain.ErrInvalidInput) {
				continue
			}
			return overlayItemsSnapshot{}, overlayStoreFailure(err)
		}
		after, oerr := h.service.getOverlayMeta(ctx, overlayID)
		if oerr != nil {
			return overlayItemsSnapshot{}, oerr
		}
		if after.CurrentRev != meta.CurrentRev {
			continue
		}
		return overlayItemsSnapshot{meta: after, items: items, rev: after.CurrentRev}, nil
	}
	return overlayItemsSnapshot{}, overlayErr(http.StatusConflict, ErrCodeStaleOverlayRevision, "overlay revision changed during items read")
}

func parseOverlayItemKindFilter(raw string) (domain.OverlayItemKind, *overlayError) {
	if raw == "" {
		return "", overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid kind")
	}
	kind := domain.OverlayItemKind(raw)
	switch kind {
	case domain.ItemEntityReg, domain.ItemWikiDoc, domain.ItemObservation, domain.ItemClaim,
		domain.ItemMention, domain.ItemMentionLink, domain.ItemTombstone, domain.ItemPeerLinkPropose,
		domain.ItemPeerLinkRevoke, domain.ItemTermDef, domain.ItemRuleDef, domain.ItemPrincipleCard:
		return kind, nil
	default:
		return "", overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid kind")
	}
}

func parseOverlayItemsLimit(raw string) (int, *overlayError) {
	if raw == "" {
		return 0, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid limit")
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit <= 0 {
		return 0, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid limit")
	}
	if limit > overlayItemsHardMaxLimit {
		limit = overlayItemsHardMaxLimit
	}
	return limit, nil
}

func parseOverlayItemsOffset(raw string) (int, *overlayError) {
	if raw == "" {
		return 0, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid offset")
	}
	offset, err := strconv.Atoi(raw)
	if err != nil || offset < 0 {
		return 0, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid offset")
	}
	return offset, nil
}

func (h *overlayHandlers) overlayItemsReadVisibility(
	r *http.Request,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	items map[string]domain.OverlayItem,
) (overlayItemsVisibility, *overlayError) {
	baseView, err := h.loadOverlayWikiView(r.Context(), access, principal)
	if err != nil {
		return overlayItemsVisibility{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	indexed := indexOverlayItemsForList(items)
	scope := overlayReadScope{
		cat:          access.catalog,
		principal:    principal,
		overlaySpace: access.meta.SpacePath,
		index:        indexOverlayItems(items),
		baseView:     baseView,
	}
	var baseState *domain.SpaceState
	if h.service.client != nil {
		state, _, oerr := h.overlayBaseState(r.Context(), access, principal)
		if oerr != nil {
			return overlayItemsVisibility{}, oerr
		}
		baseState = state
		scope.baseState = state
	}
	return overlayItemsVisibility{
		cat:          access.catalog,
		principal:    principal,
		overlaySpace: access.meta.SpacePath,
		scope:        scope,
		items:        indexed,
		baseView:     baseView,
		baseState:    baseState,
		canonical:    buildOverlayItemsMentionResolution(baseState, indexed),
	}, nil
}

func indexOverlayItemsForList(items map[string]domain.OverlayItem) overlayItemsIndex {
	index := overlayItemsIndex{
		entityRegs:   make(map[string]domain.EntityMeta),
		observations: make(map[string]domain.Observation),
		mentions:     make(map[string]domain.ScopedMention),
		claims:       make(map[string]domain.Claim),
		mentionLinks: make(map[string]domain.MentionLink),
		tombstones:   make(map[string]domain.Tombstone),
		peerProposes: make(map[string]domain.ProposePeerLinkReq),
		peerRevokes:  make(map[string]domain.RevokePeerLinkReq),
	}
	for _, key := range slices.Sorted(maps.Keys(items)) {
		item := items[key]
		switch item.Kind {
		case domain.ItemEntityReg:
			if item.EntityReg != nil {
				index.entityRegs[item.EntityReg.EntityID] = *item.EntityReg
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
				index.claims[item.Claim.ID] = *item.Claim
			}
		case domain.ItemMentionLink:
			if item.MentionLink != nil {
				index.mentionLinks[item.MentionLink.ID] = *item.MentionLink
			}
		case domain.ItemTombstone:
			if item.Tombstone != nil {
				index.tombstones[item.Tombstone.ID] = *item.Tombstone
			}
		case domain.ItemPeerLinkPropose:
			if item.PeerLinkPropose != nil {
				index.peerProposes[item.PeerLinkPropose.LinkID] = *item.PeerLinkPropose
			}
		case domain.ItemPeerLinkRevoke:
			if item.PeerLinkRevoke != nil {
				index.peerRevokes[item.PeerLinkRevoke.LinkID] = *item.PeerLinkRevoke
			}
		}
	}
	return index
}

func buildOverlayItemsMentionResolution(
	baseState *domain.SpaceState,
	items overlayItemsIndex,
) overlayItemsMentionResolution {
	ledger := domain.NewSpaceLedger()
	if baseState != nil {
		ledger = baseState.Ledger.Clone()
	}
	seq := uint64(1)
	if baseState != nil && baseState.NextSeq > 0 {
		seq = baseState.NextSeq
	}
	for id, obs := range items.observations {
		obs.Seq = seq
		ledger.Observations[id] = obs
	}
	for id, mention := range items.mentions {
		mention.Seq = seq
		ledger.Mentions[id] = mention
	}
	for id, claim := range items.claims {
		claim.Seq = seq
		ledger.Claims[id] = claim
	}
	for id, link := range items.mentionLinks {
		link.Seq = seq
		ledger.MentionLinks[id] = link
	}
	for id, tombstone := range items.tombstones {
		tombstone.Seq = seq
		ledger.Tombstones[id] = tombstone
	}
	resolved := domain.ResolveCanonicalMentions(ledger, 0)
	members := make(map[string][]string, len(resolved.ClusterMembers))
	for canonical, cluster := range resolved.ClusterMembers {
		members[canonical] = slices.Clone(cluster)
	}
	return overlayItemsMentionResolution{
		canonical: maps.Clone(resolved.CanonicalByMention),
		members:   members,
	}
}

func (v overlayItemsVisibility) canonicalReadable(id string) (bool, bool) {
	if len(v.canonical.canonical) == 0 {
		return false, false
	}
	canonical, ok := v.canonical.canonical[id]
	if !ok {
		return false, false
	}
	members := v.canonical.members[canonical]
	if len(members) == 0 {
		members = []string{canonical}
	}
	registered := false
	for _, member := range members {
		if _, exists := v.cat.EntityRegistry[member]; !exists {
			continue
		}
		registered = true
		if !v.scope.graphEntityReadable(member) {
			return true, false
		}
	}
	if registered {
		return true, true
	}
	return false, false
}

func (v overlayItemsVisibility) CanReadEntity(entityID string) bool {
	if entityID == "" {
		return false
	}
	if _, registered := v.cat.EntityRegistry[entityID]; registered {
		return v.scope.graphEntityReadable(entityID)
	}
	if handled, readable := v.canonicalReadable(entityID); handled {
		return readable
	}
	if v.scope.graphEntityReadable(entityID) {
		return true
	}
	if _, ok := v.items.mentions[entityID]; ok {
		return true
	}
	if v.baseView != nil {
		if _, ok := v.baseView.mentions[entityID]; ok {
			return true
		}
		return v.baseView.CanReadEntity(entityID)
	}
	return false
}

func (v overlayItemsVisibility) CanReadObservation(observationID string) bool {
	if observationID == "" {
		return false
	}
	if obs, ok := v.items.observations[observationID]; ok {
		space := obs.SpacePath
		if space == "" {
			space = v.overlaySpace
		}
		return overlaySpaceReadable(v.cat, v.principal, space)
	}
	if v.baseView != nil {
		return v.baseView.CanReadObservation(observationID)
	}
	if v.baseState != nil {
		if _, ok := v.baseState.Ledger.Observations[observationID]; ok {
			return domain.IsObservationActive(v.baseState.Ledger, observationID, 0)
		}
	}
	return false
}

func (v overlayItemsVisibility) CanReadClaim(claimID string) bool {
	if claimID == "" {
		return false
	}
	if claim, ok := v.items.claims[claimID]; ok {
		return v.overlayClaimVisible(claim)
	}
	if v.baseView != nil && v.baseView.claimVisible(claimID) {
		return true
	}
	if v.baseState != nil {
		if claim, ok := v.baseState.Ledger.Claims[claimID]; ok &&
			domain.IsClaimActive(v.baseState.Ledger, claimID, 0) {
			return v.overlayClaimVisible(claim)
		}
	}
	return false
}

func (v overlayItemsVisibility) overlayClaimVisible(claim domain.Claim) bool {
	if !v.CanReadObservation(claim.ObsID) {
		return false
	}
	for i, arg := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		if v.mentionRequiresRedaction(arg) {
			return false
		}
	}
	return true
}

func (v overlayItemsVisibility) CanSeeActiveLink(linkID string) bool {
	if linkID == "" {
		return false
	}
	if _, revoked := v.items.peerRevokes[linkID]; revoked {
		return false
	}
	if req, ok := v.items.peerProposes[linkID]; ok {
		return v.peerProposeReadable(req)
	}
	link, ok := v.cat.PeerLinks[linkID]
	if !ok || link.Status != domain.PeerLinkActive {
		return false
	}
	return v.peerLinkReadable(link)
}

func (v overlayItemsVisibility) peerProposeReadable(req domain.ProposePeerLinkReq) bool {
	if !v.scope.edgeReadable(req.SourceEntityID, req.TargetEntityID) {
		return false
	}
	if req.SourceSpacePath != "" && !overlaySpaceReadable(v.cat, v.principal, req.SourceSpacePath) {
		return false
	}
	if req.TargetSpacePath != "" && !overlaySpaceReadable(v.cat, v.principal, req.TargetSpacePath) {
		return false
	}
	if req.EvidenceOriginSpace != "" && !overlaySpaceReadable(v.cat, v.principal, req.EvidenceOriginSpace) {
		return false
	}
	return true
}

func (v overlayItemsVisibility) peerLinkReadable(link domain.PeerLink) bool {
	if !v.scope.edgeReadable(link.SourceEntityID, link.TargetEntityID) {
		return false
	}
	if link.SourceSpacePath != "" && !overlaySpaceReadable(v.cat, v.principal, link.SourceSpacePath) {
		return false
	}
	if link.TargetSpacePath != "" && !overlaySpaceReadable(v.cat, v.principal, link.TargetSpacePath) {
		return false
	}
	if link.EvidenceOriginSpace != "" && !overlaySpaceReadable(v.cat, v.principal, link.EvidenceOriginSpace) {
		return false
	}
	return true
}

func (p overlayItemsRedactionPolicy) CanReadEntity(entityID string) bool {
	return p.vis.CanReadEntity(entityID)
}

func (p overlayItemsRedactionPolicy) CanReadObservation(observationID string) bool {
	return p.vis.CanReadObservation(observationID)
}

func (p overlayItemsRedactionPolicy) CanSeeActiveLink(linkID string) bool {
	return p.vis.CanSeeActiveLink(linkID)
}

func (p overlayItemsRedactionPolicy) CanReadClaim(claimID string) bool {
	return p.vis.CanReadClaim(claimID)
}

func (v overlayItemsVisibility) mentionRequiresRedaction(id string) bool {
	if id == "" || id == overlayItemsRedacted {
		return false
	}
	if _, registered := v.cat.EntityRegistry[id]; registered {
		return !v.scope.graphEntityReadable(id)
	}
	handled, readable := v.canonicalReadable(id)
	return handled && !readable
}

func (v overlayItemsVisibility) endpointReadable(id string) bool {
	if id == "" || id == overlayItemsRedacted {
		return false
	}
	if _, registered := v.cat.EntityRegistry[id]; registered {
		return v.scope.graphEntityReadable(id)
	}
	if handled, readable := v.canonicalReadable(id); handled {
		return readable
	}
	if _, ok := v.items.mentions[id]; ok {
		return true
	}
	if v.baseView != nil {
		if _, ok := v.baseView.mentions[id]; ok {
			return true
		}
	}
	return false
}

func (v overlayItemsVisibility) mentionLinkReadable(id string) bool {
	if id == "" {
		return false
	}
	if link, ok := v.items.mentionLinks[id]; ok {
		return v.mentionLinkAccessible(link)
	}
	if v.baseView != nil {
		for _, ledger := range v.baseView.ledgers {
			link, ok := ledger.MentionLinks[id]
			if !ok {
				continue
			}
			return v.mentionLinkAccessible(link)
		}
	}
	if v.baseState != nil {
		if link, ok := v.baseState.Ledger.MentionLinks[id]; ok {
			return v.mentionLinkAccessible(link)
		}
	}
	return false
}

func (v overlayItemsVisibility) mentionLinkAccessible(link domain.MentionLink) bool {
	if !v.targetObservationReadable(link.ObsID) {
		return false
	}
	return v.endpointReadable(link.LeftMentionID) && v.endpointReadable(link.RightMentionID)
}

func (v overlayItemsVisibility) tombstoneTargetReadable(tomb domain.Tombstone, seen map[string]bool) bool {
	if tomb.TargetID == "" || tomb.TargetID == overlayItemsRedacted {
		return false
	}
	switch tomb.TargetKind {
	case domain.TargetObservation:
		return v.targetObservationReadable(tomb.TargetID)
	case domain.TargetClaim:
		return v.targetClaimReadable(tomb.TargetID)
	case domain.TargetMentionLink:
		return v.mentionLinkReadable(tomb.TargetID)
	case domain.TargetTombstone:
		return v.targetTombstoneReadable(tomb.TargetID, seen)
	default:
		return false
	}
}

func (v overlayItemsVisibility) targetObservationReadable(id string) bool {
	if id == "" || id == overlayItemsRedacted {
		return false
	}
	if obs, ok := v.items.observations[id]; ok {
		space := obs.SpacePath
		if space == "" {
			space = v.overlaySpace
		}
		return overlaySpaceReadable(v.cat, v.principal, space)
	}
	if v.baseView != nil {
		if obs, ok := v.baseView.obs[id]; ok {
			if obs.SpacePath == "" {
				return true
			}
			return overlaySpaceReadable(v.cat, v.principal, obs.SpacePath)
		}
	}
	if v.baseState != nil {
		if _, ok := v.baseState.Ledger.Observations[id]; ok {
			return overlaySpaceReadable(v.cat, v.principal, v.overlaySpace)
		}
	}
	return false
}

func (v overlayItemsVisibility) targetClaimReadable(id string) bool {
	if id == "" || id == overlayItemsRedacted {
		return false
	}
	if claim, ok := v.items.claims[id]; ok {
		return v.targetClaimAccessible(claim)
	}
	if v.baseView != nil {
		if claim, ok := v.baseView.claims[id]; ok {
			return v.targetClaimAccessible(claim)
		}
	}
	if v.baseState != nil {
		if claim, ok := v.baseState.Ledger.Claims[id]; ok {
			return v.targetClaimAccessible(claim)
		}
	}
	return false
}

func (v overlayItemsVisibility) targetClaimAccessible(claim domain.Claim) bool {
	if !v.targetObservationReadable(claim.ObsID) {
		return false
	}
	for i, arg := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		if v.mentionRequiresRedaction(arg) {
			return false
		}
	}
	return true
}

func (v overlayItemsVisibility) targetTombstoneReadable(id string, seen map[string]bool) bool {
	if id == "" || seen[id] {
		return false
	}
	seen[id] = true
	if tomb, ok := v.items.tombstones[id]; ok {
		return v.tombstoneTargetReadable(tomb, seen)
	}
	if v.baseView != nil {
		for _, ledger := range v.baseView.ledgers {
			if tomb, ok := ledger.Tombstones[id]; ok {
				return v.tombstoneTargetReadable(tomb, seen)
			}
		}
	}
	if v.baseState != nil {
		if tomb, ok := v.baseState.Ledger.Tombstones[id]; ok {
			return v.tombstoneTargetReadable(tomb, seen)
		}
	}
	return false
}

func redactOverlayItem(
	item domain.OverlayItem,
	access overlayAccess,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	switch item.Kind {
	case domain.ItemPeerLinkPropose:
		req := item.PeerLinkPropose
		if req == nil || !visibility.peerProposeReadable(*req) {
			return domain.OverlayItem{}, false, false
		}
		return item, false, true
	case domain.ItemPeerLinkRevoke:
		req := item.PeerLinkRevoke
		if req == nil {
			return domain.OverlayItem{}, false, false
		}
		link, ok := access.catalog.PeerLinks[req.LinkID]
		if !ok || !visibility.scope.edgeReadable(link.SourceEntityID, link.TargetEntityID) {
			return domain.OverlayItem{}, false, false
		}
		return item, false, true
	case domain.ItemEntityReg:
		if item.EntityReg != nil && !visibility.scope.graphEntityReadable(item.EntityReg.EntityID) {
			return domain.OverlayItem{}, false, false
		}
		return item, false, true
	case domain.ItemWikiDoc:
		return redactOverlayWikiDoc(item, visibility)
	case domain.ItemObservation:
		return redactOverlayObservation(item, visibility)
	case domain.ItemClaim:
		return redactOverlayClaim(item, visibility)
	case domain.ItemMentionLink:
		return redactOverlayMentionLink(item, visibility)
	case domain.ItemTombstone:
		return redactOverlayTombstone(item, visibility)
	default:
		return item, false, true
	}
}

func overlayItemSelectedPayload(item domain.OverlayItem) domain.OverlayItem {
	cloned := domain.CloneOverlayItem(item)
	out := domain.OverlayItem{Kind: cloned.Kind}
	switch cloned.Kind {
	case domain.ItemEntityReg:
		out.EntityReg = cloned.EntityReg
	case domain.ItemWikiDoc:
		out.WikiDoc = cloned.WikiDoc
	case domain.ItemObservation:
		out.Observation = cloned.Observation
	case domain.ItemClaim:
		out.Claim = cloned.Claim
	case domain.ItemMention:
		out.Mention = cloned.Mention
	case domain.ItemMentionLink:
		out.MentionLink = cloned.MentionLink
	case domain.ItemTombstone:
		out.Tombstone = cloned.Tombstone
	case domain.ItemPeerLinkPropose:
		out.PeerLinkPropose = cloned.PeerLinkPropose
	case domain.ItemPeerLinkRevoke:
		out.PeerLinkRevoke = cloned.PeerLinkRevoke
	case domain.ItemTermDef:
		out.TermDef = cloned.TermDef
	case domain.ItemRuleDef:
		out.RuleDef = cloned.RuleDef
	case domain.ItemPrincipleCard:
		out.PrincipleCard = cloned.PrincipleCard
	}
	return out
}

func redactOverlayWikiDoc(
	item domain.OverlayItem,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	doc := item.WikiDoc
	if doc == nil {
		return item, false, true
	}
	if !visibility.scope.graphEntityReadable(doc.EntityID) {
		return domain.OverlayItem{}, false, false
	}
	markdown, markdownRedacted := collab.RedactWikiMarkdown(doc.ContentMarkdown, collab.RedactionContext{
		EntityID: doc.EntityID,
		Policy:   overlayItemsRedactionPolicy{vis: visibility},
	})
	markdown, bindingsRedacted := redactOverlayWikiBindings(markdown, visibility)
	markdownRedacted = markdownRedacted || bindingsRedacted
	var filtered []domain.OverlayRetractLink
	retractsRedacted := false
	if len(doc.RetractLinks) > 0 {
		for _, rl := range doc.RetractLinks {
			if rl.LinkID != "" && !visibility.CanSeeActiveLink(rl.LinkID) {
				retractsRedacted = true
				continue
			}
			if rl.ClaimID != "" && !visibility.CanReadClaim(rl.ClaimID) {
				retractsRedacted = true
				continue
			}
			filtered = append(filtered, rl)
		}
	}
	if !markdownRedacted && !retractsRedacted {
		return item, false, true
	}
	cloned := domain.CloneOverlayItem(item)
	cloned.WikiDoc.ContentMarkdown = markdown
	if retractsRedacted {
		if filtered == nil {
			filtered = []domain.OverlayRetractLink{}
		}
		cloned.WikiDoc.RetractLinks = filtered
	}
	return cloned, true, true
}

func redactOverlayWikiBindings(markdown string, visibility overlayItemsVisibility) (string, bool) {
	var out strings.Builder
	last := 0
	changed := false
	for i := 0; i+1 < len(markdown); {
		if markdown[i] != '[' || markdown[i+1] != '[' {
			i++
			continue
		}
		end := overlayPrimitiveSpanEnd(markdown, i)
		if end < 0 {
			i += 2
			continue
		}
		segment, segmentChanged := redactOverlayWikiBindingSpan(markdown[i:end], visibility)
		if segmentChanged {
			out.WriteString(markdown[last:i])
			out.WriteString(segment)
			last = end
			changed = true
		}
		i = end
	}
	if !changed {
		return markdown, false
	}
	out.WriteString(markdown[last:])
	return out.String(), true
}

func overlayPrimitiveSpanEnd(markdown string, start int) int {
	for i := start + 2; i+1 < len(markdown); i++ {
		if markdown[i] == '\\' {
			i++
			continue
		}
		if markdown[i] == '[' && markdown[i+1] == '[' {
			return -1
		}
		if markdown[i] == ']' && markdown[i+1] == ']' {
			return i + 2
		}
	}
	return -1
}

func redactOverlayWikiBindingSpan(span string, visibility overlayItemsVisibility) (string, bool) {
	var out strings.Builder
	out.Grow(len(span))
	changed := false
	for i := 0; i < len(span); {
		prefix := ""
		switch {
		case strings.HasPrefix(span[i:], "#clm:"):
			prefix = "#clm:"
		case strings.HasPrefix(span[i:], "#lnk:"):
			prefix = "#lnk:"
		}
		if prefix == "" {
			out.WriteByte(span[i])
			i++
			continue
		}
		valueStart := i + len(prefix)
		valueEnd := valueStart
		for valueEnd < len(span) && !overlayBindingDelimiter(span[valueEnd]) {
			valueEnd++
		}
		value := span[valueStart:valueEnd]
		readable := true
		if value != "" && value != overlayItemsBindingRedacted {
			if prefix == "#clm:" {
				readable = visibility.CanReadClaim(value)
			} else {
				readable = visibility.CanSeeActiveLink(value)
			}
		}
		out.WriteString(prefix)
		if readable {
			out.WriteString(value)
		} else {
			out.WriteString(overlayItemsBindingRedacted)
			changed = true
		}
		i = valueEnd
	}
	if !changed {
		return span, false
	}
	return out.String(), true
}

func overlayBindingDelimiter(b byte) bool {
	switch b {
	case '#', '@', '|', ']', '\\', ' ', '\t', '\r', '\n':
		return true
	default:
		return false
	}
}

func redactOverlayObservation(
	item domain.OverlayItem,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	obs := item.Observation
	if obs == nil {
		return item, false, true
	}
	if obs.SpacePath != "" && !overlaySpaceReadable(visibility.cat, visibility.principal, obs.SpacePath) {
		return domain.OverlayItem{}, false, false
	}
	if len(obs.CitesObsIDs) == 0 {
		return item, false, true
	}
	var cites []string
	for i, id := range obs.CitesObsIDs {
		if visibility.CanReadObservation(id) {
			continue
		}
		if cites == nil {
			cites = slices.Clone(obs.CitesObsIDs)
		}
		cites[i] = overlayItemsRedacted
	}
	if cites == nil {
		return item, false, true
	}
	cloned := domain.CloneOverlayItem(item)
	cloned.Observation.CitesObsIDs = cites
	return cloned, true, true
}

func redactOverlayClaim(
	item domain.OverlayItem,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	claim := item.Claim
	if claim == nil || len(claim.ArgMentionIDs) == 0 {
		return item, false, true
	}
	scalars := make(map[int]bool, len(claim.ScalarArgIndexes))
	for _, idx := range claim.ScalarArgIndexes {
		scalars[idx] = true
	}
	var args []string
	for i, arg := range claim.ArgMentionIDs {
		if scalars[i] || !visibility.mentionRequiresRedaction(arg) {
			continue
		}
		if args == nil {
			args = slices.Clone(claim.ArgMentionIDs)
		}
		args[i] = overlayItemsRedacted
	}
	if args == nil {
		return item, false, true
	}
	cloned := domain.CloneOverlayItem(item)
	cloned.Claim.ArgMentionIDs = args
	return cloned, true, true
}

func redactOverlayMentionLink(
	item domain.OverlayItem,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	link := item.MentionLink
	if link == nil {
		return item, false, true
	}
	left := visibility.mentionRequiresRedaction(link.LeftMentionID)
	right := visibility.mentionRequiresRedaction(link.RightMentionID)
	if !left && !right {
		return item, false, true
	}
	cloned := domain.CloneOverlayItem(item)
	if left {
		cloned.MentionLink.LeftMentionID = overlayItemsRedacted
	}
	if right {
		cloned.MentionLink.RightMentionID = overlayItemsRedacted
	}
	return cloned, true, true
}

func redactOverlayTombstone(
	item domain.OverlayItem,
	visibility overlayItemsVisibility,
) (domain.OverlayItem, bool, bool) {
	tomb := item.Tombstone
	if tomb == nil || visibility.tombstoneTargetReadable(*tomb, make(map[string]bool)) {
		return item, false, true
	}
	cloned := domain.CloneOverlayItem(item)
	cloned.Tombstone.TargetID = overlayItemsRedacted
	cloned.Tombstone.Reason = overlayItemsRedacted
	return cloned, true, true
}

func overlaySpaceReadable(cat domain.CatalogState, principal protocol.CallerPrincipal, spacePath string) bool {
	if spacePath == "" {
		return true
	}
	perm, err := domain.EffectivePermissions(cat, principal, spacePath)
	return err == nil && perm.Has(domain.PermRead)
}
