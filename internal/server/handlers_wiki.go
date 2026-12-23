package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type wikiHandlers struct {
	client          *ActorClient
	store           collab.Store
	locks           sync.Map
	abandonedLeases sync.Map
}

func newWikiHandlers(client *ActorClient, store collab.Store) *wikiHandlers {
	return &wikiHandlers{client: client, store: store}
}

func (h *wikiHandlers) lockFor(entityID string) *sync.Mutex {
	actual, _ := h.locks.LoadOrStore(entityID, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

var wikiProposalSeq atomic.Uint64

func nextWikiProposalID() string {
	return fmt.Sprintf("prop-wiki-%d", wikiProposalSeq.Add(1))
}

func (h *wikiHandlers) snapshot(ctx context.Context, principal protocol.CallerPrincipal) (*catalog.GetCatalogResp, *wikiError) {
	if h.client == nil {
		return nil, internalWikiError()
	}
	snap, err := h.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		return nil, internalWikiError()
	}
	return snap, nil
}

func wikiLiveMeta(cat domain.CatalogState, entityID string) (domain.EntityMeta, bool) {
	meta, ok := cat.EntityRegistry[entityID]
	if !ok || meta.EntityID == "" {
		return domain.EntityMeta{}, false
	}
	return meta, true
}

func wikiCanReadEntity(cat domain.CatalogState, principal protocol.CallerPrincipal, entityID string) bool {
	meta, ok := wikiLiveMeta(cat, entityID)
	if !ok {
		return false
	}
	readable, err := domain.CanCallerReadObject(cat, principal, meta.OwnerSpacePath, meta.OwnerSpacePath, meta.Visibility)
	return err == nil && readable
}

func wikiReadableMeta(cat domain.CatalogState, principal protocol.CallerPrincipal, entityID string) (domain.EntityMeta, bool) {
	meta, ok := wikiLiveMeta(cat, entityID)
	if !ok || !wikiCanReadEntity(cat, principal, entityID) {
		return domain.EntityMeta{}, false
	}
	return meta, true
}

const (
	// ErrCodeAgentModeReadOnly is returned when an agent edits a READ_ONLY space.
	ErrCodeAgentModeReadOnly = "AGENT_MODE_READ_ONLY"
	// ErrCodePermissionDenied is returned for unauthorized collaboration actions.
	ErrCodePermissionDenied = "PERMISSION_DENIED"
	// ErrCodeProposalNotPending is returned when a proposal is not PENDING.
	ErrCodeProposalNotPending = "PROPOSAL_NOT_PENDING"
)

type wikiReadView struct {
	cat         domain.CatalogState
	principal   protocol.CallerPrincipal
	obs         map[string]domain.Observation
	claims      map[string]domain.Claim
	claimSpaces map[string]string
	mentions    map[string]domain.ScopedMention
	ledgers     map[string]domain.SpaceLedger
}

func (h *wikiHandlers) loadView(ctx context.Context, cat domain.CatalogState, principal protocol.CallerPrincipal) (*wikiReadView, *wikiError) {
	view := &wikiReadView{
		cat:         cat,
		principal:   principal,
		obs:         map[string]domain.Observation{},
		claims:      map[string]domain.Claim{},
		claimSpaces: map[string]string{},
		mentions:    map[string]domain.ScopedMention{},
		ledgers:     map[string]domain.SpaceLedger{},
	}
	paths := make([]string, 0, len(cat.Spaces))
	for path := range cat.Spaces {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		state, err := h.client.rawState(ctx, path)
		if err != nil || state == nil {
			return nil, internalWikiError()
		}
		view.ledgers[path] = state.Ledger
		for id, obs := range state.Ledger.Observations {
			if _, exists := view.obs[id]; !exists {
				view.obs[id] = obs
			}
		}
		for id, claim := range state.Ledger.Claims {
			if _, exists := view.claims[id]; !exists {
				view.claims[id] = claim
				view.claimSpaces[id] = path
			}
		}
		for id, mention := range state.Ledger.Mentions {
			if _, exists := view.mentions[id]; !exists {
				view.mentions[id] = mention
			}
		}
	}
	return view, nil
}

func (v *wikiReadView) CanReadEntity(entityID string) bool {
	return wikiCanReadEntity(v.cat, v.principal, entityID)
}

func (v *wikiReadView) CanReadObservation(observationID string) bool {
	obs, ok := v.obs[observationID]
	if !ok {
		return false
	}
	ledger, ok := v.ledgers[obs.SpacePath]
	if !ok {
		return false
	}
	return domain.IsObservationActive(ledger, observationID, 0)
}

func (v *wikiReadView) CanSeeActiveLink(linkID string) bool {
	link, ok := v.cat.PeerLinks[linkID]
	if !ok || link.Status != domain.PeerLinkActive {
		return false
	}
	return v.CanReadEntity(link.SourceEntityID) && v.CanReadEntity(link.TargetEntityID)
}

func (v *wikiReadView) claimVisible(claimID string) bool {
	claim, ok := v.claims[claimID]
	if !ok {
		return false
	}
	spacePath, ok := v.claimSpaces[claimID]
	if !ok {
		return false
	}
	ledger, ok := v.ledgers[spacePath]
	if !ok || !domain.IsClaimActive(ledger, claimID, 0) {
		return false
	}
	for i, mentionID := range claim.ArgMentionIDs {
		if wikiScalarArgIndex(claim.ScalarArgIndexes, i) {
			continue
		}
		if !v.CanReadEntity(mentionID) {
			return false
		}
	}
	return true
}

func wikiScalarArgIndex(indexes []int, index int) bool {
	for _, candidate := range indexes {
		if candidate == index {
			return true
		}
	}
	return false
}

func (v *wikiReadView) entityName(entityID string) string {
	if mention, ok := v.mentions[entityID]; ok && strings.TrimSpace(mention.SurfaceText) != "" {
		return mention.SurfaceText
	}
	return entityID
}

//nolint:funlen,gocognit // Hydration assembles all redacted maps in one deterministic pass.
func hydrateWikiRead(view *wikiReadView, doc collab.WikiDocument, redacted string, changed bool, meta domain.EntityMeta, headings []collab.Heading, hasDraft bool) WikiReadResp {
	resp := WikiReadResp{
		EntityID:           doc.EntityID,
		OwnerSpacePath:     meta.OwnerSpacePath,
		Version:            doc.Version,
		ContentMarkdown:    redacted,
		Headings:           headings,
		HasRedactedContent: changed,
		HasUserDraft:       hasDraft,
		Entities:           map[string]WikiEntity{},
		Claims:             map[string]WikiClaim{},
		Links:              map[string]WikiLink{},
		Observations:       map[string]WikiObservation{},
	}
	if resp.Headings == nil {
		resp.Headings = []collab.Heading{}
	}
	addEntity := func(id string) {
		if id == "" || !view.CanReadEntity(id) {
			return
		}
		if _, exists := resp.Entities[id]; exists {
			return
		}
		m, ok := wikiLiveMeta(view.cat, id)
		if !ok {
			return
		}
		resp.Entities[id] = WikiEntity{Name: view.entityName(id), Visibility: m.Visibility, SpacePath: m.OwnerSpacePath}
	}
	addObs := func(obsID string) {
		if obsID == "" || !view.CanReadObservation(obsID) {
			return
		}
		if _, exists := resp.Observations[obsID]; exists {
			return
		}
		obs := view.obs[obsID]
		timestamps := make([]domain.MediaTimestamp, 0, len(obs.Timestamps))
		timestamps = append(timestamps, obs.Timestamps...)
		resp.Observations[obsID] = WikiObservation{
			Title:         obs.Title,
			MediaCategory: obs.MediaCategory,
			BlobID:        obs.BlobID,
			ExternalURL:   obs.ExternalURL,
			Timestamps:    timestamps,
		}
	}
	addClaim := func(claimID string) {
		if claimID == "" || !view.claimVisible(claimID) {
			return
		}
		if _, exists := resp.Claims[claimID]; exists {
			return
		}
		claim := view.claims[claimID]
		resp.Claims[claimID] = WikiClaim{Predicate: claim.Predicate, Polarity: claim.Polarity, Status: domain.StatusSupported}
	}
	addLink := func(linkID string) {
		if linkID == "" || !view.CanSeeActiveLink(linkID) {
			return
		}
		link := view.cat.PeerLinks[linkID]
		resp.Links[linkID] = WikiLink{Status: link.Status, Version: link.Version, Predicate: link.Predicate}
	}
	addEntity(doc.EntityID)
	parsed, _ := collab.ParseWikiMarkdown(doc.ContentMarkdown, nil)
	for _, p := range parsed {
		switch p.Kind {
		case collab.PrimitiveRelation:
			if !view.CanReadEntity(p.EntityID) {
				continue
			}
			addEntity(p.EntityID)
			addClaim(p.ClaimID)
			addLink(p.LinkID)
			addObs(p.ObservationID)
		case collab.PrimitiveClaim:
			if p.ClaimID == "" || !view.claimVisible(p.ClaimID) {
				continue
			}
			addClaim(p.ClaimID)
			for _, arg := range p.Args {
				switch arg.Kind {
				case collab.PrimitiveArgEntity:
					addEntity(arg.Value)
				case collab.PrimitiveArgSelf:
					addEntity(doc.EntityID)
				}
			}
			addObs(p.ObservationID)
		case collab.PrimitiveEntity:
			addEntity(p.EntityID)
		case collab.PrimitiveObservation:
			addObs(p.ObservationID)
		}
	}
	return resp
}

func (h *wikiHandlers) latestDocument(ctx context.Context, entityID string) (collab.WikiDocument, bool, *wikiError) {
	doc, err := h.store.GetWikiDocument(ctx, entityID, 0)
	if errors.Is(err, collab.ErrNotFound) {
		return collab.WikiDocument{}, false, nil
	}
	if err != nil {
		return collab.WikiDocument{}, false, internalWikiError()
	}
	return doc, true, nil
}

func (h *wikiHandlers) handleGetWiki(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	entityID := chi.URLParam(r, "entityID")
	var version uint64
	if raw := r.URL.Query().Get("version"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid version")
			return
		}
		version = parsed
	}
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, entityID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	doc, err := h.store.GetWikiDocument(ctx, entityID, version)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	redacted, changed := collab.RedactWikiMarkdown(doc.ContentMarkdown, collab.RedactionContext{EntityID: entityID, Policy: view})
	headings := collab.ExtractHeadings(redacted)
	if headings == nil {
		headings = []collab.Heading{}
	}
	hasDraft := false
	if _, derr := h.store.GetUserDraft(ctx, principal.IdentityID, entityID); derr == nil {
		hasDraft = true
	} else if !errors.Is(derr, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	resp := hydrateWikiRead(view, doc, redacted, changed, meta, headings, hasDraft)
	WriteJSON(w, http.StatusOK, resp)
}

func cloneRetractLinks(in []collab.RetractLinkSpec) []collab.RetractLinkSpec {
	out := make([]collab.RetractLinkSpec, len(in))
	copy(out, in)
	return out
}

func clonePendingAdds(in []collab.PendingLedgerAddSpec) []collab.PendingLedgerAddSpec {
	out := make([]collab.PendingLedgerAddSpec, 0, len(in))
	for _, spec := range in {
		copied := spec
		if spec.Args != nil {
			copied.Args = append([]collab.PrimitiveArg(nil), spec.Args...)
		}
		out = append(out, copied)
	}
	return out
}

//nolint:funlen // PUT follows the ordered redaction, gate, preflight, and commit phases.
func (h *wikiHandlers) handlePutWiki(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	entityID := chi.URLParam(r, "entityID")
	var req WikiPutReq
	if !decodeV2OrFail(w, r, &req, "base_version", "content_markdown") {
		return
	}
	ctx := r.Context()
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, entityID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	latest, exists, werr := h.latestDocument(ctx, entityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	var latestVersion uint64
	if exists {
		latestVersion = latest.Version
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if exists {
		_, changed := collab.RedactWikiMarkdown(latest.ContentMarkdown, collab.RedactionContext{EntityID: entityID, Policy: view})
		if changed {
			WriteError(w, http.StatusForbidden, ErrCodePartialVisibilityEditForbidden, "partial visibility edit forbidden")
			return
		}
	}
	if req.BaseVersion != latestVersion {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return
	}
	decision, err := domain.EvaluateV2WriteGate(snap.Catalog, principal, meta.OwnerSpacePath)
	if err != nil {
		writeInternalError(w)
		return
	}
	if decision.Outcome == domain.WriteGateReject {
		if decision.AgentMode == domain.AgentModeReadOnly {
			WriteError(w, http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent mode is read-only")
			return
		}
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	var baseDoc *collab.WikiDocument
	if exists {
		copied := latest
		baseDoc = &copied
	}
	plan, werr := buildWikiPlan(ctx, h.client, snap, meta, principal, req.ContentMarkdown, req.RetractLinks, req.BaseVersion, baseDoc)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if decision.Outcome == domain.WriteGatePending {
		proposal := collab.WikiProposal{
			ProposalID:        nextWikiProposalID(),
			EntityID:          entityID,
			BaseVersion:       req.BaseVersion,
			ProposedMarkdown:  req.ContentMarkdown,
			RetractLinks:      cloneRetractLinks(req.RetractLinks),
			PendingLedgerAdds: clonePendingAdds(plan.PendingAdds),
			Summary:           req.Summary,
			AuthorPrincipal:   principal,
			Status:            collab.ProposalPending,
		}
		stored, err := h.store.CreateWikiProposal(ctx, proposal)
		if err != nil {
			writeWikiFailure(w, wikiStoreError(err, "proposal not found"))
			return
		}
		WriteJSON(w, http.StatusAccepted, WikiPutResp{Proposal: &stored})
		return
	}
	mu := h.lockFor(entityID)
	mu.Lock()
	defer mu.Unlock()
	lockedLatest, lockedExists, werr := h.latestDocument(ctx, entityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	var lockedVersion uint64
	if lockedExists {
		lockedVersion = lockedLatest.Version
	}
	if lockedVersion != req.BaseVersion {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		summary = fmt.Sprintf("Wiki edit v%d", req.BaseVersion+1)
	}
	if werr := executeWikiPlan(ctx, h.client, principal, plan, summary); werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	doc := collab.WikiDocument{
		EntityID:        entityID,
		Version:         req.BaseVersion + 1,
		ContentMarkdown: plan.BackfilledMarkdown,
		AuthorPrincipal: principal,
		Summary:         req.Summary,
	}
	stored, err := h.store.PutWikiDocument(ctx, req.BaseVersion, doc)
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "wiki not found"))
		return
	}
	WriteJSON(w, http.StatusOK, WikiPutResp{Document: &stored})
}

//nolint:gocognit // Proposal redaction filters nested structured fields deterministically.
func (h *wikiHandlers) filterProposal(view *wikiReadView, row collab.WikiProposal) (collab.WikiProposal, bool) {
	if !view.CanReadEntity(row.EntityID) {
		return collab.WikiProposal{}, false
	}
	out := row
	redacted, _ := collab.RedactWikiMarkdown(row.ProposedMarkdown, collab.RedactionContext{EntityID: row.EntityID, Policy: view})
	out.ProposedMarkdown = redacted
	adds := make([]collab.PendingLedgerAddSpec, 0, len(row.PendingLedgerAdds))
	for _, spec := range row.PendingLedgerAdds {
		visible := true
		if spec.EntityID != "" && !view.CanReadEntity(spec.EntityID) {
			visible = false
		}
		if visible {
			for _, arg := range spec.Args {
				if arg.Kind == collab.PrimitiveArgEntity && !view.CanReadEntity(arg.Value) {
					visible = false
					break
				}
			}
		}
		if !visible {
			continue
		}
		copied := spec
		if spec.Args != nil {
			copied.Args = append([]collab.PrimitiveArg(nil), spec.Args...)
		}
		if copied.ObservationID != "" && !view.CanReadObservation(copied.ObservationID) {
			copied.ObservationID = ""
		}
		adds = append(adds, copied)
	}
	out.PendingLedgerAdds = adds
	retracts := make([]collab.RetractLinkSpec, 0, len(row.RetractLinks))
	for _, spec := range row.RetractLinks {
		switch spec.Kind {
		case collab.RetractClaim:
			if !view.claimVisible(spec.ClaimID) {
				continue
			}
		case collab.RetractPeerLink:
			if !view.CanSeeActiveLink(spec.LinkID) {
				continue
			}
			link := view.cat.PeerLinks[spec.LinkID]
			if link.EvidenceClaimID != "" && !view.claimVisible(link.EvidenceClaimID) {
				continue
			}
		default:
			continue
		}
		retracts = append(retracts, spec)
	}
	out.RetractLinks = retracts
	return out, true
}

func (h *wikiHandlers) handleListProposals(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	query := r.URL.Query()
	entityID := query.Get("entity_id")
	space := query.Get("space")
	status := collab.ProposalStatus(query.Get("status"))
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if entityID != "" && !wikiCanReadEntity(snap.Catalog, principal, entityID) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return
	}
	if space != "" {
		perm, err := domain.EffectivePermissions(snap.Catalog, principal, space)
		if err != nil || !perm.Has(domain.PermRead) {
			WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
			return
		}
	}
	filter := collab.WikiProposalFilter{Status: status}
	switch {
	case entityID != "":
		filter.EntityIDs = []string{entityID}
	case space != "":
		ids := make([]string, 0)
		for id, meta := range snap.Catalog.EntityRegistry {
			if meta.OwnerSpacePath == space {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		filter.EntityIDs = ids
	}
	rows, err := h.store.ListWikiProposals(ctx, filter)
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	out := make([]collab.WikiProposal, 0, len(rows))
	for _, row := range rows {
		visible, ok := h.filterProposal(view, row)
		if !ok {
			continue
		}
		out = append(out, visible)
	}
	WriteJSON(w, http.StatusOK, WikiProposalsResp{Proposals: out})
}

const (
	proposalReleaseAttempts = 3
	proposalReleaseTimeout  = 5 * time.Second
)

// releaseProposalApproval retries transient store failures with a bounded
// context detached from the request so a canceled review can still roll back.
func releaseProposalApproval(store collab.Store, lease collab.ProposalApprovalLease) error {
	releaseCtx, cancel := context.WithTimeout(context.Background(), proposalReleaseTimeout)
	defer cancel()
	backoff := 10 * time.Millisecond
	var lastErr error
	for attempt := range proposalReleaseAttempts {
		err := store.ReleaseProposalApproval(releaseCtx, lease)
		if err == nil || errors.Is(err, collab.ErrProposalNotPending) {
			return nil
		}
		lastErr = err
		if attempt == proposalReleaseAttempts-1 {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-releaseCtx.Done():
			timer.Stop()
			return lastErr
		}
		backoff *= 2
	}
	return lastErr
}

// recoverAbandonedApproval releases a previously failed cleanup lease using its
// original token. ReleaseProposalApproval is token-fenced, so this can never
// reset a committed approval or a newer lease.
func (h *wikiHandlers) recoverAbandonedApproval(proposalID string) (bool, *wikiError) {
	value, ok := h.abandonedLeases.Load(proposalID)
	if !ok {
		return false, nil
	}
	lease, ok := value.(collab.ProposalApprovalLease)
	if !ok {
		h.abandonedLeases.Delete(proposalID)
		return false, nil
	}
	if err := releaseProposalApproval(h.store, lease); err != nil {
		return false, internalWikiError()
	}
	h.abandonedLeases.Delete(proposalID)
	return true, nil
}

func (h *wikiHandlers) handleReviewProposal(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	proposalID := chi.URLParam(r, "proposalID")
	var req WikiReviewReq
	if !decodeV2OrFail(w, r, &req, "approve") {
		return
	}
	ctx := r.Context()
	proposal, err := h.store.GetWikiProposal(ctx, proposalID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "proposal not found")
		return
	}
	if err != nil {
		writeInternalError(w)
		return
	}
	snap, meta, ok := h.authorizeWikiReview(w, ctx, principal, proposal, req.Approve)
	if !ok {
		return
	}
	if req.Approve && proposal.Status == collab.ProposalApproving {
		if _, abandoned := h.abandonedLeases.Load(proposalID); abandoned {
			if _, werr := h.recoverAbandonedApproval(proposalID); werr != nil {
				writeWikiFailure(w, werr)
				return
			}
			proposal, err = h.store.GetWikiProposal(ctx, proposalID)
			if errors.Is(err, collab.ErrNotFound) {
				WriteError(w, http.StatusNotFound, "NOT_FOUND", "proposal not found")
				return
			}
			if err != nil {
				writeInternalError(w)
				return
			}
		}
	}
	if proposal.Status != collab.ProposalPending {
		WriteError(w, http.StatusConflict, ErrCodeProposalNotPending, "proposal is not pending")
		return
	}
	if !req.Approve {
		h.rejectWikiProposal(w, ctx, principal, proposalID, req.Comment)
		return
	}
	latest, exists, werr := h.latestDocument(ctx, proposal.EntityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	var latestVersion uint64
	if exists {
		latestVersion = latest.Version
	}
	if latestVersion != proposal.BaseVersion {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if exists {
		_, changed := collab.RedactWikiMarkdown(latest.ContentMarkdown, collab.RedactionContext{EntityID: proposal.EntityID, Policy: view})
		if changed {
			WriteError(w, http.StatusForbidden, ErrCodePartialVisibilityEditForbidden, "partial visibility edit forbidden")
			return
		}
	}
	var baseDoc *collab.WikiDocument
	if exists {
		copied := latest
		baseDoc = &copied
	}
	plan, werr := buildWikiPlan(ctx, h.client, snap, meta, principal, proposal.ProposedMarkdown, proposal.RetractLinks, proposal.BaseVersion, baseDoc)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	h.executeApprovedProposal(w, ctx, principal, proposal, plan, req.Comment)
}

func (h *wikiHandlers) authorizeWikiReview(
	w http.ResponseWriter,
	ctx context.Context,
	principal protocol.CallerPrincipal,
	proposal collab.WikiProposal,
	approve bool,
) (*catalog.GetCatalogResp, domain.EntityMeta, bool) {
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return nil, domain.EntityMeta{}, false
	}
	meta, readable := wikiReadableMeta(snap.Catalog, principal, proposal.EntityID)
	if !readable {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return nil, domain.EntityMeta{}, false
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, meta.OwnerSpacePath)
	if err != nil || principal.Kind != protocol.PrincipalUser || !perm.Has(domain.PermGovern) {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return nil, domain.EntityMeta{}, false
	}
	if approve && principal.Kind == proposal.AuthorPrincipal.Kind && principal.IdentityID == proposal.AuthorPrincipal.IdentityID {
		WriteError(w, http.StatusForbidden, ErrCodePermissionDenied, "permission denied")
		return nil, domain.EntityMeta{}, false
	}
	return snap, meta, true
}

func (h *wikiHandlers) rejectWikiProposal(
	w http.ResponseWriter,
	ctx context.Context,
	principal protocol.CallerPrincipal,
	proposalID, comment string,
) {
	rejected, err := h.store.RejectWikiProposal(ctx, proposalID, principal, comment)
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "proposal not found"))
		return
	}
	WriteJSON(w, http.StatusOK, WikiReviewResp{Proposal: rejected})
}

func (h *wikiHandlers) executeApprovedProposal(
	w http.ResponseWriter,
	ctx context.Context,
	principal protocol.CallerPrincipal,
	proposal collab.WikiProposal,
	plan *wikiPlan,
	comment string,
) {
	acquired, lease, err := h.store.AcquireProposalApproval(ctx, proposal.ProposalID)
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "proposal not found"))
		return
	}
	summary := fmt.Sprintf("Approve wiki proposal %s submitted by %s", acquired.ProposalID, acquired.AuthorPrincipal.IdentityID)
	if werr := executeWikiPlan(ctx, h.client, principal, plan, summary); werr != nil {
		h.failApprovedProposal(w, lease, werr)
		return
	}
	doc := collab.WikiDocument{
		EntityID:        proposal.EntityID,
		Version:         proposal.BaseVersion + 1,
		ContentMarkdown: plan.BackfilledMarkdown,
		AuthorPrincipal: principal,
		Summary:         summary,
	}
	storedDoc, committed, err := h.store.CommitProposalApproval(ctx, lease, doc, principal, comment)
	if err != nil {
		h.failApprovedProposal(w, lease, wikiStoreError(err, "proposal not found"))
		return
	}
	WriteJSON(w, http.StatusOK, WikiReviewResp{Proposal: committed, Document: &storedDoc})
}

func (h *wikiHandlers) failApprovedProposal(w http.ResponseWriter, lease collab.ProposalApprovalLease, cause *wikiError) {
	if releaseErr := releaseProposalApproval(h.store, lease); releaseErr != nil {
		h.abandonedLeases.Store(lease.ProposalID, lease)
		writeWikiFailure(w, internalWikiError())
		return
	}
	h.abandonedLeases.Delete(lease.ProposalID)
	writeWikiFailure(w, cause)
}

func (h *wikiHandlers) handlePutDraft(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	entityID := r.URL.Query().Get("entity_id")
	if strings.TrimSpace(entityID) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "entity_id is required")
		return
	}
	var req DraftPutReq
	if !decodeV2OrFail(w, r, &req, "content_markdown") {
		return
	}
	ctx := r.Context()
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if !wikiCanReadEntity(snap.Catalog, principal, entityID) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	draft, err := h.store.PutUserDraft(ctx, collab.UserDraft{
		OwnerUserID:     principal.IdentityID,
		EntityID:        entityID,
		ContentMarkdown: req.ContentMarkdown,
		Summary:         req.Summary,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	WriteJSON(w, http.StatusOK, draft)
}

func (h *wikiHandlers) handleGetDrafts(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	ctx := r.Context()
	entityID := r.URL.Query().Get("entity_id")
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if strings.TrimSpace(entityID) != "" {
		if !wikiCanReadEntity(snap.Catalog, principal, entityID) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
		draft, err := h.store.GetUserDraft(ctx, principal.IdentityID, entityID)
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
		if err != nil {
			writeInternalError(w)
			return
		}
		WriteJSON(w, http.StatusOK, draft)
		return
	}
	rows, err := h.store.ListUserDrafts(ctx, principal.IdentityID)
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	filtered := make([]collab.UserDraft, 0, len(rows))
	for _, draft := range rows {
		if wikiCanReadEntity(snap.Catalog, principal, draft.EntityID) {
			filtered = append(filtered, draft)
		}
	}
	WriteJSON(w, http.StatusOK, DraftsResp{Drafts: filtered})
}

func (h *wikiHandlers) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeInternalError(w)
		return
	}
	entityID := r.URL.Query().Get("entity_id")
	if strings.TrimSpace(entityID) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "entity_id is required")
		return
	}
	ctx := r.Context()
	snap, werr := h.snapshot(ctx, principal)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if !wikiCanReadEntity(snap.Catalog, principal, entityID) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return
	}
	if err := h.store.DeleteUserDraft(ctx, principal.IdentityID, entityID); err != nil {
		if errors.Is(err, collab.ErrNotFound) {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
			return
		}
		writeInternalError(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
