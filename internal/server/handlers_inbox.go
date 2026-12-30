package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	defaultInboxLimit = 50
	maxInboxLimit     = 200
)

type inboxHandlers struct {
	client       *ActorClient
	store        collab.Store
	wiki         *wikiHandlers
	overlayStore collab.OverlayStore
}

func newInboxHandlers(client *ActorClient, store collab.Store, wiki *wikiHandlers, overlayStore collab.OverlayStore) *inboxHandlers {
	return &inboxHandlers{client: client, store: store, wiki: wiki, overlayStore: overlayStore}
}

func parseCommentTargetKind(raw string) (collab.CommentTargetKind, bool) {
	switch collab.CommentTargetKind(strings.TrimSpace(raw)) {
	case "", collab.CommentTargetSpacePending:
		return collab.CommentTargetSpacePending, true
	case collab.CommentTargetWikiProposal:
		return collab.CommentTargetWikiProposal, true
	default:
		return "", false
	}
}

func (h *inboxHandlers) resolveCommentTarget(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	targetID, spaceRaw string,
	kind collab.CommentTargetKind,
) (collab.CommentTarget, *wikiError) {
	norm, err := domain.NormalizeSpacePath(spaceRaw)
	if err != nil {
		return collab.CommentTarget{}, &wikiError{Status: http.StatusBadRequest, Code: "INVALID_INPUT", Message: "invalid space path"}
	}
	snap, werr := h.wiki.snapshot(ctx, principal)
	if werr != nil {
		return collab.CommentTarget{}, werr
	}
	cat := snap.Catalog
	if kind == collab.CommentTargetWikiProposal {
		return h.resolveWikiCommentTarget(ctx, cat, principal, targetID)
	}
	node, ok := cat.Spaces[norm]
	if !ok || node.Archived {
		return collab.CommentTarget{}, &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "pending revision not found"}
	}
	perm, err := domain.EffectivePermissions(cat, principal, norm)
	if err != nil || !perm.Has(domain.PermRead) {
		return collab.CommentTarget{}, wikiPermissionError()
	}
	state, err := h.client.rawState(ctx, norm)
	if err != nil {
		return collab.CommentTarget{}, internalWikiError()
	}
	found := false
	if state != nil {
		for _, pending := range state.PendingQueue {
			if pending.ID == targetID {
				found = true
				break
			}
		}
	}
	if !found {
		return collab.CommentTarget{}, &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "pending revision not found"}
	}
	return collab.CommentTarget{Kind: kind, ID: targetID, SpacePath: norm}, nil
}

func (h *inboxHandlers) resolveWikiCommentTarget(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	proposalID string,
) (collab.CommentTarget, *wikiError) {
	proposal, err := h.store.GetWikiProposal(ctx, proposalID)
	if errors.Is(err, collab.ErrNotFound) {
		return collab.CommentTarget{}, &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "proposal not found"}
	}
	if err != nil {
		return collab.CommentTarget{}, internalWikiError()
	}
	meta, ok := wikiLiveMeta(cat, proposal.EntityID)
	if !ok || meta.OwnerSpacePath == "" {
		return collab.CommentTarget{}, &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "proposal not found"}
	}
	if !wikiCanReadEntity(cat, principal, proposal.EntityID) {
		return collab.CommentTarget{}, wikiPermissionError()
	}
	return collab.CommentTarget{
		Kind:      collab.CommentTargetWikiProposal,
		ID:        proposalID,
		SpacePath: meta.OwnerSpacePath,
	}, nil
}

func (h *inboxHandlers) handleListComments(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil || h.wiki == nil {
		writeInternalError(w)
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	spaceRaw := strings.TrimSpace(query.Get("space"))
	if spaceRaw == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "space is required")
		return
	}
	kind, valid := parseCommentTargetKind(query.Get("target_kind"))
	if !valid {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid target_kind")
		return
	}
	ctx := r.Context()
	target, werr := h.resolveCommentTarget(ctx, principal, resolveRouteParam(r, "pendingID"), spaceRaw, kind)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	comments, err := h.store.ListReviewComments(ctx, target)
	if err != nil {
		writeInternalError(w)
		return
	}
	if comments == nil {
		comments = []collab.ReviewComment{}
	}
	if target.Kind == collab.CommentTargetWikiProposal {
		for i := range comments {
			comments[i].SpacePath = target.SpacePath
		}
	}
	WriteJSON(w, http.StatusOK, CommentsResp{Comments: comments})
}

func (h *inboxHandlers) handleAddComment(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil || h.wiki == nil {
		writeInternalError(w)
		return
	}
	var req CommentAddReq
	if !decodeV2OrFail(w, r, &req, "space_path", "body") {
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "body must not be blank")
		return
	}
	kind, valid := parseCommentTargetKind(string(req.TargetKind))
	if !valid {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid target_kind")
		return
	}
	ctx := r.Context()
	target, werr := h.resolveCommentTarget(ctx, principal, resolveRouteParam(r, "pendingID"), req.SpacePath, kind)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	created, err := h.store.CreateReviewComment(ctx, collab.ReviewComment{
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		ParentCommentID: req.ParentCommentID,
		AnchorRef:       req.AnchorRef,
		Body:            req.Body,
		AuthorPrincipal: principal,
	})
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "parent comment not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

func (h *inboxHandlers) handleResolveComment(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil || h.wiki == nil {
		writeInternalError(w)
		return
	}
	var req CommentResolveReq
	if !decodeV2OrFail(w, r, &req, "space_path", "resolved") {
		return
	}
	kind, valid := parseCommentTargetKind(string(req.TargetKind))
	if !valid {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid target_kind")
		return
	}
	ctx := r.Context()
	target, werr := h.resolveCommentTarget(ctx, principal, resolveRouteParam(r, "pendingID"), req.SpacePath, kind)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	updated, err := h.store.SetReviewCommentResolved(ctx, target, resolveRouteParam(r, "commentID"), req.Resolved, principal)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "comment not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	if target.Kind == collab.CommentTargetWikiProposal {
		updated.SpacePath = target.SpacePath
	}
	WriteJSON(w, http.StatusOK, updated)
}

type inboxFilter struct {
	space  string
	entity string
	kind   InboxKind
	limit  int
}

func parseInboxLimit(raw string) (int, bool) {
	if raw == "" {
		return defaultInboxLimit, true
	}
	if raw[0] == '-' {
		return 0, false
	}
	digits := strings.TrimLeft(raw, "0")
	if digits == "" {
		return defaultInboxLimit, true
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	if len(digits) > 3 {
		return maxInboxLimit, true
	}
	parsed, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	if parsed > maxInboxLimit {
		return maxInboxLimit, true
	}
	return parsed, true
}

func validInboxKind(kind InboxKind) bool {
	switch kind {
	case InboxPeerLinkSource, InboxPeerLinkTarget, InboxSpacePending, InboxWikiProposal, InboxOverlay:
		return true
	default:
		return false
	}
}

func (h *inboxHandlers) handleInbox(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil || h.wiki == nil {
		writeInternalError(w)
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	filter := inboxFilter{
		space:  query.Get("space"),
		entity: query.Get("entity_id"),
		kind:   InboxKind(query.Get("kind")),
	}
	if filter.kind != "" && !validInboxKind(filter.kind) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid kind")
		return
	}
	limit, valid := parseInboxLimit(query.Get("limit"))
	if !valid {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid limit")
		return
	}
	filter.limit = limit
	ctx := r.Context()
	snap, werr := h.wiki.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	cat := snap.Catalog
	governed := governedActiveSpaces(cat, principal)
	items := make([]InboxItem, 0)
	if len(governed) == 0 || (filter.space != "" && !governed[filter.space]) {
		WriteJSON(w, http.StatusOK, InboxResp{Items: items})
		return
	}
	candidates := h.peerLinkCandidates(cat, principal, governed, filter)
	spaceCandidates, err := h.spacePendingCandidates(ctx, cat, principal, governed, filter)
	if err != nil {
		writeInternalError(w)
		return
	}
	candidates = append(candidates, spaceCandidates...)
	wikiCandidates, err := h.wikiProposalCandidates(ctx, cat, principal, governed, filter)
	if err != nil {
		writeInternalError(w)
		return
	}
	candidates = append(candidates, wikiCandidates...)
	overlayCandidates, err := h.overlayCandidates(ctx, cat, principal, governed, filter)
	if err != nil {
		writeInternalError(w)
		return
	}
	candidates = append(candidates, overlayCandidates...)
	items, err = h.selectAndHydrateInbox(ctx, cat, principal, candidates, filter.limit)
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, InboxResp{Items: items})
}

func governedActiveSpaces(cat domain.CatalogState, principal protocol.CallerPrincipal) map[string]bool {
	governed := make(map[string]bool)
	for path, node := range cat.Spaces {
		if node.Archived {
			continue
		}
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err != nil || !perm.Has(domain.PermGovern) {
			continue
		}
		governed[path] = true
	}
	return governed
}

func (h *inboxHandlers) peerLinkCandidates(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	governed map[string]bool,
	filter inboxFilter,
) []inboxCandidate {
	candidates := make([]inboxCandidate, 0)
	for _, link := range cat.PeerLinks {
		var kind InboxKind
		var reviewSpace string
		switch link.Status {
		case domain.PeerLinkPendingSource:
			kind, reviewSpace = InboxPeerLinkSource, link.SourceSpacePath
		case domain.PeerLinkPendingTarget:
			kind, reviewSpace = InboxPeerLinkTarget, link.TargetSpacePath
		default:
			continue
		}
		if !governed[reviewSpace] {
			continue
		}
		if filter.kind != "" && filter.kind != kind {
			continue
		}
		if filter.space != "" && reviewSpace != filter.space {
			continue
		}
		source := inboxPeerEndpoint(cat, principal, link.SourceSpacePath, link.SourceEntityID)
		target := inboxPeerEndpoint(cat, principal, link.TargetSpacePath, link.TargetEntityID)
		if filter.entity != "" && !inboxEndpointMatches(source, filter.entity) && !inboxEndpointMatches(target, filter.entity) {
			continue
		}
		reviewEntity := target.EntityID
		if kind == InboxPeerLinkSource {
			reviewEntity = source.EntityID
		}
		item := InboxItem{
			Kind:                 kind,
			SpacePath:            reviewSpace,
			EntityID:             reviewEntity,
			LinkID:               link.LinkID,
			Version:              link.Version,
			Predicate:            link.Predicate,
			Source:               source,
			Target:               target,
			IsModificationReview: kind == InboxPeerLinkTarget && link.Version > 1,
		}
		if !source.Opaque && link.ProposedByPrincipal.IdentityID != "" {
			author := link.ProposedByPrincipal
			item.AuthorPrincipal = &author
		}
		candidates = insertInboxCandidateTopN(candidates, inboxCandidate{item: item}, filter.limit)
	}
	return candidates
}

// insertInboxCandidateTopN keeps candidates sorted by inboxItemLess and bounded
// to limit, so scanning a large queue never materializes more than limit rows.
func insertInboxCandidateTopN(candidates []inboxCandidate, candidate inboxCandidate, limit int) []inboxCandidate {
	if limit <= 0 {
		return candidates
	}
	idx := sort.Search(len(candidates), func(i int) bool {
		return !inboxItemLess(candidates[i].item, candidate.item)
	})
	if idx >= limit {
		return candidates
	}
	if len(candidates) < limit {
		candidates = append(candidates, inboxCandidate{})
	}
	copy(candidates[idx+1:], candidates[idx:])
	candidates[idx] = candidate
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates
}

func inboxEndpointMatches(endpoint *InboxPeerEndpoint, entityID string) bool {
	return endpoint != nil && !endpoint.Opaque && endpoint.EntityID == entityID
}

func inboxPeerEndpoint(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath, entityID string,
) *InboxPeerEndpoint {
	if !wikiCanReadEntity(cat, principal, entityID) {
		return &InboxPeerEndpoint{Opaque: true}
	}
	return &InboxPeerEndpoint{EntityID: entityID, SpacePath: spacePath, Name: entityID}
}

func (h *inboxHandlers) spacePendingCandidates(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	governed map[string]bool,
	filter inboxFilter,
) ([]inboxCandidate, error) {
	if filter.kind != "" && filter.kind != InboxSpacePending {
		return nil, nil
	}
	paths := make([]string, 0, len(governed))
	for path := range governed {
		if filter.space != "" && path != filter.space {
			continue
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	candidates := make([]inboxCandidate, 0)
	for _, path := range paths {
		state, err := h.client.rawState(ctx, path)
		if err != nil {
			return nil, err
		}
		if state == nil {
			continue
		}
		for _, pending := range state.PendingQueue {
			if pending.Status != domain.PendingQueued {
				continue
			}
			targets := visiblePendingTargets(cat, principal, pending.TargetEntityIDs)
			if filter.entity != "" && !slices.Contains(targets, filter.entity) {
				continue
			}
			author := pending.Author
			item := InboxItem{
				Kind:            InboxSpacePending,
				SpacePath:       path,
				TargetEntityIDs: targets,
				Summary:         pending.Summary,
				AuthorPrincipal: &author,
				PendingID:       pending.ID,
			}
			target := collab.CommentTarget{Kind: collab.CommentTargetSpacePending, ID: pending.ID, SpacePath: path}
			candidates = insertInboxCandidateTopN(candidates, inboxCandidate{item: item, commentTarget: &target}, filter.limit)
		}
		if len(candidates) >= filter.limit {
			break
		}
	}
	return candidates, nil
}

func visiblePendingTargets(cat domain.CatalogState, principal protocol.CallerPrincipal, targets []string) []string {
	out := make([]string, 0, len(targets))
	for _, id := range targets {
		if _, known := wikiLiveMeta(cat, id); !known || wikiCanReadEntity(cat, principal, id) {
			out = append(out, id)
		}
	}
	return out
}

type wikiInboxSpaceScope struct {
	path      string
	entityIDs []string
}

func (h *inboxHandlers) wikiProposalCandidates(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	governed map[string]bool,
	filter inboxFilter,
) ([]inboxCandidate, error) {
	spaces := wikiInboxSpaceScopes(cat, principal, governed, filter)
	if len(spaces) == 0 {
		return nil, nil
	}
	// Candidate rows are ordered by proposal_id within each owner space, and
	// spaces are visited in ascending path order, matching inboxItemLess. This
	// keeps selection-order prefixes identical across limits and bounds SQL work
	// to the remaining slots (each statement still carries an unconditional
	// indexed entity_id predicate).
	remaining := filter.limit
	const maxInboxCandidatePrealloc = 1000
	candidates := make([]inboxCandidate, 0, min(max(filter.limit, 0), maxInboxCandidatePrealloc))
	for _, scope := range spaces {
		if remaining <= 0 {
			break
		}
		rows, err := h.store.ListWikiProposalCandidates(ctx, scope.entityIDs, remaining)
		if err != nil && !errors.Is(err, collab.ErrNotFound) {
			return nil, err
		}
		for _, row := range rows {
			meta, ok := wikiLiveMeta(cat, row.EntityID)
			if !ok || meta.Archived || meta.OwnerSpacePath != scope.path {
				continue
			}
			item := InboxItem{
				Kind:       InboxWikiProposal,
				SpacePath:  scope.path,
				EntityID:   row.EntityID,
				ProposalID: row.ProposalID,
			}
			candidates = append(candidates, inboxCandidate{
				item: item,
				wiki: &inboxWikiCandidate{proposalID: row.ProposalID, status: row.Status},
			})
			remaining--
			if remaining <= 0 {
				break
			}
		}
	}
	return candidates, nil
}

func (h *inboxHandlers) overlayCandidates(
	ctx context.Context,
	_ domain.CatalogState,
	_ protocol.CallerPrincipal,
	governed map[string]bool,
	filter inboxFilter,
) ([]inboxCandidate, error) {
	if h.overlayStore == nil {
		return nil, nil
	}
	if filter.kind != "" && filter.kind != InboxOverlay {
		return nil, nil
	}
	spaces := overlayCandidateSpaces(governed, filter)
	candidates := make([]inboxCandidate, 0)
	for _, spacePath := range spaces {
		metas, err := h.overlayStore.ListOverlays(ctx, spacePath, []domain.OverlayStatus{domain.OverlayPendingReview})
		if err != nil {
			if errors.Is(err, collab.ErrNotFound) {
				continue
			}
			return nil, err
		}
		for _, meta := range metas {
			ok, matchErr := h.overlayMetaMatchesFilter(ctx, meta, spacePath, filter)
			if matchErr != nil {
				return nil, matchErr
			}
			if !ok {
				continue
			}
			candidates = append(candidates, h.overlayInboxCandidate(ctx, meta, spacePath))
		}
	}
	return candidates, nil
}

func overlayCandidateSpaces(governed map[string]bool, filter inboxFilter) []string {
	spaces := make([]string, 0, len(governed))
	for path := range governed {
		if filter.space != "" && path != filter.space {
			continue
		}
		spaces = append(spaces, path)
	}
	sort.Strings(spaces)
	return spaces
}

func (h *inboxHandlers) overlayMetaMatchesFilter(
	ctx context.Context,
	meta domain.OverlayMeta,
	spacePath string,
	filter inboxFilter,
) (bool, error) {
	if meta.Status != domain.OverlayPendingReview {
		return false, nil
	}
	if meta.SpacePath != "" && meta.SpacePath != spacePath {
		return false, nil
	}
	if filter.entity == "" {
		return true, nil
	}
	items, err := h.overlayStore.LoadOverlayMaterializedItems(ctx, meta.OverlayID, 0, false)
	if errors.Is(err, collab.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return overlayItemsReferenceEntity(items, filter.entity), nil
}

func (h *inboxHandlers) overlayInboxCandidate(
	ctx context.Context,
	meta domain.OverlayMeta,
	spacePath string,
) inboxCandidate {
	item := InboxItem{
		Kind:               InboxOverlay,
		SpacePath:          spacePath,
		OverlayID:          meta.OverlayID,
		Title:              meta.Title,
		CurrentRev:         meta.CurrentRev,
		DescriptionExcerpt: overlayDescriptionExcerpt(meta.DescriptionMarkdown),
		ChangeSummary:      h.overlayChangeSummary(ctx, meta),
	}
	target := collab.CommentTarget{
		Kind:      collab.CommentTargetOverlay,
		ID:        meta.OverlayID,
		SpacePath: spacePath,
	}
	return inboxCandidate{item: item, commentTarget: &target}
}

func (h *inboxHandlers) overlayChangeSummary(ctx context.Context, meta domain.OverlayMeta) string {
	revisions, err := h.overlayStore.ListOverlayRevisions(ctx, meta.OverlayID)
	if err == nil && len(revisions) > 0 {
		if summary := strings.TrimSpace(revisions[len(revisions)-1].Summary); summary != "" {
			return summary
		}
	}
	return "rev " + strconv.FormatUint(meta.CurrentRev, 10)
}

func overlayDescriptionExcerpt(markdown string) string {
	excerpt := strings.Join(strings.Fields(markdown), " ")
	runes := []rune(excerpt)
	const maxExcerptRunes = 120
	if len(runes) <= maxExcerptRunes {
		return excerpt
	}
	return string(runes[:maxExcerptRunes]) + "…"
}

func overlayItemsReferenceEntity(items map[string]domain.OverlayItem, entityID string) bool {
	for _, item := range items {
		switch item.Kind {
		case domain.ItemEntityReg:
			if item.EntityReg != nil && item.EntityReg.EntityID == entityID {
				return true
			}
		case domain.ItemWikiDoc:
			if item.WikiDoc != nil && item.WikiDoc.EntityID == entityID {
				return true
			}
		case domain.ItemPeerLinkPropose:
			if item.PeerLinkPropose != nil &&
				(item.PeerLinkPropose.SourceEntityID == entityID || item.PeerLinkPropose.TargetEntityID == entityID) {
				return true
			}
		}
	}
	return false
}

func wikiInboxSpaceScopes(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	governed map[string]bool,
	filter inboxFilter,
) []wikiInboxSpaceScope {
	if filter.kind != "" && filter.kind != InboxWikiProposal {
		return nil
	}
	if filter.entity != "" {
		meta, ok := wikiLiveMeta(cat, filter.entity)
		if !ok || meta.Archived || !governed[meta.OwnerSpacePath] {
			return nil
		}
		if filter.space != "" && meta.OwnerSpacePath != filter.space {
			return nil
		}
		if !wikiCanReadEntity(cat, principal, filter.entity) {
			return nil
		}
		return []wikiInboxSpaceScope{{path: meta.OwnerSpacePath, entityIDs: []string{filter.entity}}}
	}
	bySpace := make(map[string][]string)
	for id, meta := range cat.EntityRegistry {
		if meta.EntityID == "" || meta.Archived || !governed[meta.OwnerSpacePath] {
			continue
		}
		if filter.space != "" && meta.OwnerSpacePath != filter.space {
			continue
		}
		if !wikiCanReadEntity(cat, principal, id) {
			continue
		}
		bySpace[meta.OwnerSpacePath] = append(bySpace[meta.OwnerSpacePath], id)
	}
	paths := make([]string, 0, len(bySpace))
	for path := range bySpace {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	scopes := make([]wikiInboxSpaceScope, 0, len(paths))
	for _, path := range paths {
		ids := bySpace[path]
		sort.Strings(ids)
		scopes = append(scopes, wikiInboxSpaceScope{path: path, entityIDs: ids})
	}
	return scopes
}

type inboxWikiCandidate struct {
	proposalID string
	status     collab.ProposalStatus
}

type inboxCandidate struct {
	item          InboxItem
	commentTarget *collab.CommentTarget
	wiki          *inboxWikiCandidate
}

type hydratedWikiItem struct {
	item   InboxItem
	target collab.CommentTarget
}

// selectAndHydrateInbox truncates the ordered candidate list to limit before
// reading any Wiki body or reference projection, so pages filled by peer/space
// items perform zero GetWikiProposal/loadView work. Unresolved comment counts
// are likewise issued only for the final selected items.
func (h *inboxHandlers) selectAndHydrateInbox(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	candidates []inboxCandidate,
	limit int,
) ([]InboxItem, error) {
	sort.Slice(candidates, func(i, j int) bool {
		return inboxItemLess(candidates[i].item, candidates[j].item)
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	hydrated, err := h.hydrateWikiCandidates(ctx, cat, principal, candidates)
	if err != nil {
		return nil, err
	}
	items := make([]InboxItem, 0, len(candidates))
	for _, candidate := range candidates {
		item := candidate.item
		target := candidate.commentTarget
		if candidate.wiki != nil {
			wikiItem, ok := hydrated[candidate.wiki.proposalID]
			if !ok {
				continue
			}
			item = wikiItem.item
			targetCopy := wikiItem.target
			target = &targetCopy
		}
		if target != nil {
			count, err := h.store.CountUnresolvedReviewComments(ctx, *target)
			if err != nil {
				return nil, err
			}
			item.UnresolvedCommentCount = intPtr(count)
		}
		items = append(items, item)
	}
	return items, nil
}

func (h *inboxHandlers) hydrateWikiCandidates(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	candidates []inboxCandidate,
) (map[string]hydratedWikiItem, error) {
	hydrated := make(map[string]hydratedWikiItem)
	proposalIDs := make([]string, 0)
	for _, candidate := range candidates {
		if candidate.wiki == nil {
			continue
		}
		proposalIDs = append(proposalIDs, candidate.wiki.proposalID)
	}
	if len(proposalIDs) == 0 {
		return hydrated, nil
	}
	proposals := make([]collab.WikiProposal, 0, len(proposalIDs))
	for _, candidate := range candidates {
		if candidate.wiki == nil {
			continue
		}
		if candidate.wiki.status == collab.ProposalApproving {
			reclaimed, err := h.store.ReclaimStaleProposalApproval(ctx, candidate.wiki.proposalID)
			if err != nil {
				return nil, err
			}
			if !reclaimed {
				continue
			}
		}
		proposal, err := h.store.GetWikiProposal(ctx, candidate.wiki.proposalID)
		if errors.Is(err, collab.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if proposal.Status != collab.ProposalPending {
			continue
		}
		proposals = append(proposals, proposal)
	}
	if len(proposals) == 0 {
		return hydrated, nil
	}
	view, werr := h.wiki.loadView(ctx, cat, principal, collectProposalViewRefs(cat, proposals))
	if werr != nil {
		return nil, errors.New(werr.Message)
	}
	for _, row := range proposals {
		filtered, visible := h.wiki.filterProposal(view, row)
		if !visible {
			continue
		}
		meta, ok := wikiLiveMeta(cat, row.EntityID)
		if !ok {
			continue
		}
		author := row.AuthorPrincipal
		item := InboxItem{
			Kind:              InboxWikiProposal,
			SpacePath:         meta.OwnerSpacePath,
			EntityID:          row.EntityID,
			Summary:           row.Summary,
			AuthorPrincipal:   &author,
			ProposalID:        row.ProposalID,
			PendingLedgerAdds: filtered.PendingLedgerAdds,
			RetractLinks:      filtered.RetractLinks,
		}
		hydrated[row.ProposalID] = hydratedWikiItem{
			item: item,
			target: collab.CommentTarget{
				Kind:      collab.CommentTargetWikiProposal,
				ID:        row.ProposalID,
				SpacePath: meta.OwnerSpacePath,
			},
		}
	}
	return hydrated, nil
}

func intPtr(value int) *int {
	return &value
}

func inboxItemSortID(item InboxItem) string {
	switch item.Kind {
	case InboxPeerLinkSource, InboxPeerLinkTarget:
		return item.LinkID
	case InboxSpacePending:
		return item.SpacePath + "\x00" + item.PendingID
	case InboxOverlay:
		return item.OverlayID
	default:
		return item.ProposalID
	}
}

func inboxItemLess(a, b InboxItem) bool {
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.SpacePath != b.SpacePath {
		return a.SpacePath < b.SpacePath
	}
	return inboxItemSortID(a) < inboxItemSortID(b)
}
