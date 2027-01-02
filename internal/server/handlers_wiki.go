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
	draftAuthz      *draftAuthzHandlers
	spawnGov        *SpawnGovernance
	workspaceID     domain.WorkspaceID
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
	cat                    domain.CatalogState
	principal              protocol.CallerPrincipal
	obs                    map[string]domain.Observation
	claims                 map[string]domain.Claim
	claimSpaces            map[string]string
	mentions               map[string]domain.ScopedMention
	ledgers                map[string]domain.SpaceLedger
	aliasToCanonical       map[string]string
	delegationScoped       bool
	delegationReadPrefixes []string
}

type wikiViewRefs struct {
	spaces       map[string]struct{}
	claims       map[string]struct{}
	observations map[string]struct{}
}

func newWikiViewRefs() wikiViewRefs {
	return wikiViewRefs{
		spaces:       map[string]struct{}{},
		claims:       map[string]struct{}{},
		observations: map[string]struct{}{},
	}
}

func (r wikiViewRefs) addEntity(cat domain.CatalogState, entityID string) {
	if meta, ok := wikiLiveMeta(cat, entityID); ok && meta.OwnerSpacePath != "" {
		r.spaces[meta.OwnerSpacePath] = struct{}{}
	}
}

func (r wikiViewRefs) addMarkdown(cat domain.CatalogState, markdown string) {
	parsed, _ := collab.ParseWikiMarkdown(markdown, nil)
	for _, p := range parsed {
		r.addEntity(cat, p.EntityID)
		if p.ClaimID != "" {
			r.claims[p.ClaimID] = struct{}{}
		}
		if p.ObservationID != "" {
			r.observations[p.ObservationID] = struct{}{}
		}
		for _, arg := range p.Args {
			if arg.Kind == collab.PrimitiveArgEntity {
				r.addEntity(cat, arg.Value)
			}
		}
	}
}

func newWikiReadView(cat domain.CatalogState, principal protocol.CallerPrincipal) *wikiReadView {
	return &wikiReadView{
		cat:              cat,
		principal:        principal,
		obs:              map[string]domain.Observation{},
		claims:           map[string]domain.Claim{},
		claimSpaces:      map[string]string{},
		mentions:         map[string]domain.ScopedMention{},
		ledgers:          map[string]domain.SpaceLedger{},
		aliasToCanonical: map[string]string{},
	}
}

func (v *wikiReadView) spaceInReadScope(spacePath string) bool {
	if v == nil || !v.delegationScoped {
		return true
	}
	return spacePathCoveredByAnyDelegationPrefix(v.delegationReadPrefixes, spacePath)
}

func (v *wikiReadView) addLedger(path string, ledger domain.SpaceLedger) {
	v.ledgers[path] = ledger
	for id, obs := range ledger.Observations {
		if _, exists := v.obs[id]; !exists {
			v.obs[id] = obs
		}
	}
	for id, claim := range ledger.Claims {
		if _, exists := v.claims[id]; !exists {
			v.claims[id] = claim
			v.claimSpaces[id] = path
		}
	}
	for id, mention := range ledger.Mentions {
		if _, exists := v.mentions[id]; !exists {
			v.mentions[id] = mention
		}
	}
	canon := domain.ResolveCanonicalMentions(ledger, 0)
	for mentionID, canonID := range canon.CanonicalByMention {
		if canonID == "" || canonID == mentionID {
			continue
		}
		if _, exists := v.aliasToCanonical[mentionID]; !exists {
			v.aliasToCanonical[mentionID] = canonID
		}
	}
}

func (v *wikiReadView) needsMore(refs wikiViewRefs) bool {
	for id := range refs.claims {
		if _, ok := v.claims[id]; !ok {
			return true
		}
	}
	for id := range refs.observations {
		if _, ok := v.obs[id]; !ok {
			return true
		}
	}
	return false
}

// loadView reads only spaces referenced by the page first, then falls back to
// scanning remaining readable spaces only while a referenced claim or
// observation is still unresolved.
func (h *wikiHandlers) loadView(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	refs wikiViewRefs,
) (*wikiReadView, *wikiError) {
	view := newWikiReadView(cat, principal)
	if authCtx, ok := AuthContextFromContext(ctx); ok && authCtx.Delegation != nil {
		view.delegationScoped = true
		view.delegationReadPrefixes = authCtx.Delegation.EffectiveReadSpacePrefixes()
	}
	readable := make([]string, 0, len(cat.Spaces))
	readableSet := make(map[string]bool, len(cat.Spaces))
	for path := range cat.Spaces {
		if !view.spaceInReadScope(path) {
			continue
		}
		perm, err := domain.EffectivePermissions(cat, principal, path)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		readable = append(readable, path)
		readableSet[path] = true
	}
	sort.Strings(readable)
	targets := make([]string, 0, len(refs.spaces))
	for path := range refs.spaces {
		if readableSet[path] {
			targets = append(targets, path)
		}
	}
	sort.Strings(targets)
	loaded := make(map[string]bool, len(targets))
	for _, path := range targets {
		state, err := h.client.rawState(ctx, path)
		if err != nil || state == nil {
			return nil, internalWikiError()
		}
		view.addLedger(path, state.Ledger)
		loaded[path] = true
	}
	if !view.needsMore(refs) {
		return view, nil
	}
	for _, path := range readable {
		if loaded[path] || !view.needsMore(refs) {
			continue
		}
		state, err := h.client.rawState(ctx, path)
		if err != nil || state == nil {
			continue
		}
		view.addLedger(path, state.Ledger)
		loaded[path] = true
	}
	return view, nil
}

func (v *wikiReadView) canonicalEntityID(entityID string) string {
	if _, registered := wikiLiveMeta(v.cat, entityID); registered {
		return entityID
	}
	if canonID, ok := v.aliasToCanonical[entityID]; ok && canonID != "" {
		return canonID
	}
	return entityID
}

func (v *wikiReadView) CanReadEntity(entityID string) bool {
	if meta, registered := wikiLiveMeta(v.cat, entityID); registered {
		return v.spaceInReadScope(meta.OwnerSpacePath) && wikiCanReadEntity(v.cat, v.principal, entityID)
	}
	canonID, ok := v.aliasToCanonical[entityID]
	if !ok {
		return false
	}
	meta, registered := wikiLiveMeta(v.cat, canonID)
	return registered && v.spaceInReadScope(meta.OwnerSpacePath) && wikiCanReadEntity(v.cat, v.principal, canonID)
}

func (v *wikiReadView) CanReadObservation(observationID string) bool {
	obs, ok := v.obs[observationID]
	if !ok {
		return false
	}
	if !v.spaceInReadScope(obs.SpacePath) {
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
	if !v.spaceInReadScope(spacePath) {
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
		canonID := view.canonicalEntityID(id)
		m, ok := wikiLiveMeta(view.cat, canonID)
		if !ok {
			return
		}
		canonicalRef := ""
		if canonID != id {
			canonicalRef = canonID
		}
		resp.Entities[id] = WikiEntity{
			Name:              view.entityName(id),
			Visibility:        m.Visibility,
			SpacePath:         m.OwnerSpacePath,
			CanonicalEntityID: canonicalRef,
		}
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
	entityID, err := extractExportEntityIDParam(r)
	if err != nil {
		WriteURIResolveError(w, err)
		return
	}
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	var version uint64
	if raw := query.Get("version"); raw != "" {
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
	refs := newWikiViewRefs()
	refs.addEntity(snap.Catalog, entityID)
	refs.addMarkdown(snap.Catalog, doc.ContentMarkdown)
	view, werr := h.loadView(ctx, snap.Catalog, principal, refs)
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
	h.writeWikiReadWithURIs(w, resp, version)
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
	entityID, err := extractExportEntityIDParam(r)
	if err != nil {
		WriteURIResolveError(w, err)
		return
	}
	var req wikiPutWithSpawnReq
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
	refs := newWikiViewRefs()
	refs.addEntity(snap.Catalog, entityID)
	if exists {
		refs.addMarkdown(snap.Catalog, latest.ContentMarkdown)
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal, refs)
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
	if werr := h.spawnGov.validateAgentEvidence(ctx, meta, view, req.ContentMarkdown, nil); werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	plan, werr := buildWikiPlan(ctx, h.client, snap, meta, principal, req.ContentMarkdown, req.RetractLinks, req.BaseVersion, baseDoc)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	if decision.Outcome == domain.WriteGatePending {
		h.createGovernedProposal(w, ctx, snap.Catalog, meta, req.BaseVersion, req.ContentMarkdown, req.Summary, req.RetractLinks, plan, principal, req.StrictNoAutoSpawn)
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
	if werr := h.spawnGov.persistStrictBeforeCommit(ctx, meta, req.StrictNoAutoSpawn); werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		summary = fmt.Sprintf("Wiki edit v%d", req.BaseVersion+1)
	}
	operation := wikiOperationRef{
		store:       h.store,
		operationID: directWikiOperationID(entityID, req.BaseVersion+1, principal),
	}
	if werr := executeWikiPlan(ctx, h.client, operation, principal, plan, summary); werr != nil {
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
	stored, err := h.store.PutWikiDocument(ctx, req.BaseVersion, doc) //nolint:tmgocheck // per-entity mu serializes version check and wiki commit
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "wiki not found"))
		return
	}
	h.spawnGov.writeDirectCommitResponse(w, ctx, principal, meta, stored, req.StrictNoAutoSpawn)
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
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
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
		filter.EntityIDs = proposalEntityIDs(snap.Catalog, space)
	}
	rows, err := h.store.ListWikiProposals(ctx, filter)
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		writeInternalError(w)
		return
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal, collectProposalViewRefs(snap.Catalog, rows))
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	WriteJSON(w, http.StatusOK, WikiProposalsResp{Proposals: h.visibleWikiProposals(view, rows)})
}

func proposalEntityIDs(cat domain.CatalogState, space string) []string {
	ids := make([]string, 0)
	for id, meta := range cat.EntityRegistry {
		if meta.OwnerSpacePath == space {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func collectProposalViewRefs(cat domain.CatalogState, rows []collab.WikiProposal) wikiViewRefs {
	refs := newWikiViewRefs()
	for _, row := range rows {
		refs.addEntity(cat, row.EntityID)
		refs.addMarkdown(cat, row.ProposedMarkdown)
		for _, spec := range row.PendingLedgerAdds {
			refs.addEntity(cat, spec.EntityID)
			if spec.ObservationID != "" {
				refs.observations[spec.ObservationID] = struct{}{}
			}
			for _, arg := range spec.Args {
				if arg.Kind == collab.PrimitiveArgEntity {
					refs.addEntity(cat, arg.Value)
				}
			}
		}
		for _, spec := range row.RetractLinks {
			if spec.Kind == collab.RetractClaim && spec.ClaimID != "" {
				refs.claims[spec.ClaimID] = struct{}{}
			}
			if spec.Kind == collab.RetractPeerLink {
				if link, ok := cat.PeerLinks[spec.LinkID]; ok && link.EvidenceClaimID != "" {
					refs.claims[link.EvidenceClaimID] = struct{}{}
				}
			}
		}
	}
	return refs
}

func (h *wikiHandlers) visibleWikiProposals(view *wikiReadView, rows []collab.WikiProposal) []collab.WikiProposal {
	out := make([]collab.WikiProposal, 0, len(rows))
	for _, row := range rows {
		visible, ok := h.filterProposal(view, row)
		if !ok {
			continue
		}
		out = append(out, visible)
	}
	return out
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

func (h *wikiHandlers) recoverApprovingProposal(ctx context.Context, proposalID string) (*collab.WikiProposal, *wikiError) {
	if _, abandoned := h.abandonedLeases.Load(proposalID); abandoned {
		if _, werr := h.recoverAbandonedApproval(proposalID); werr != nil {
			return nil, werr
		}
	} else {
		reclaimed, err := h.store.ReclaimStaleProposalApproval(ctx, proposalID)
		if err != nil {
			return nil, internalWikiError()
		}
		if !reclaimed {
			return nil, nil
		}
	}
	proposal, err := h.store.GetWikiProposal(ctx, proposalID)
	if errors.Is(err, collab.ErrNotFound) {
		return nil, &wikiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "proposal not found"}
	}
	if err != nil {
		return nil, internalWikiError()
	}
	return &proposal, nil
}

func directWikiOperationID(entityID string, targetVersion uint64, acting protocol.CallerPrincipal) string {
	return fmt.Sprintf("direct:%s:v%d:%s:%s", entityID, targetVersion, acting.Kind, acting.IdentityID)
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
	var req wikiReviewWithSpawnReq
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
		recovered, werr := h.recoverApprovingProposal(ctx, proposalID)
		if werr != nil {
			writeWikiFailure(w, werr)
			return
		}
		if recovered != nil {
			proposal = *recovered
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
	plan, ok := h.prepareReviewPlan(w, ctx, snap, meta, principal, proposal)
	if !ok {
		return
	}
	h.executeApprovedProposal(w, ctx, snap.Catalog, principal, meta, proposal, plan, req)
}

func (h *wikiHandlers) prepareReviewPlan(
	w http.ResponseWriter,
	ctx context.Context,
	snap *catalog.GetCatalogResp,
	meta domain.EntityMeta,
	principal protocol.CallerPrincipal,
	proposal collab.WikiProposal,
) (*wikiPlan, bool) {
	latest, exists, werr := h.latestDocument(ctx, proposal.EntityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return nil, false
	}
	if (exists && latest.Version != proposal.BaseVersion) || (!exists && proposal.BaseVersion != 0) {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return nil, false
	}
	refs := newWikiViewRefs()
	refs.addEntity(snap.Catalog, proposal.EntityID)
	if exists {
		refs.addMarkdown(snap.Catalog, latest.ContentMarkdown)
	}
	view, werr := h.loadView(ctx, snap.Catalog, principal, refs)
	if werr != nil {
		writeWikiFailure(w, werr)
		return nil, false
	}
	if exists {
		_, changed := collab.RedactWikiMarkdown(latest.ContentMarkdown, collab.RedactionContext{EntityID: proposal.EntityID, Policy: view})
		if changed {
			WriteError(w, http.StatusForbidden, ErrCodePartialVisibilityEditForbidden, "partial visibility edit forbidden")
			return nil, false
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
		return nil, false
	}
	return plan, true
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
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	meta domain.EntityMeta,
	proposal collab.WikiProposal,
	plan *wikiPlan,
	req wikiReviewWithSpawnReq,
) {
	mu := h.lockFor(proposal.EntityID)
	mu.Lock()
	defer mu.Unlock()
	acquired, lease, err := h.store.AcquireProposalApproval(ctx, proposal.ProposalID) //nolint:tmgocheck // per-entity mu serializes proposal approval lease and commit
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "proposal not found"))
		return
	}
	if werr := h.spawnGov.checkApprovalDriftError(ctx, cat, meta, acquired, plan, req); werr != nil {
		h.failApprovedProposal(w, lease, werr)
		return
	}
	preserveProposalClaimProvenance(meta, acquired, plan)
	summary := fmt.Sprintf("Approve wiki proposal %s submitted by %s", acquired.ProposalID, acquired.AuthorPrincipal.IdentityID)
	operation := wikiOperationRef{
		store:       h.store,
		operationID: "proposal:" + acquired.ProposalID,
		proposalID:  acquired.ProposalID,
	}
	if werr := executeWikiPlan(ctx, h.client, operation, principal, plan, summary); werr != nil {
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
	storedDoc, committed, err := h.store.CommitProposalApproval(ctx, lease, doc, principal, req.Comment) //nolint:tmgocheck // per-entity mu serializes proposal approval lease and commit
	if err != nil {
		h.failApprovedProposal(w, lease, wikiStoreError(err, "proposal not found"))
		return
	}
	spawnResults, spawnErr := h.spawnGov.onProposalCommitted(ctx, committed, meta, principal)
	if spawnErr != nil {
		WriteErrorWithDetails(w, http.StatusServiceUnavailable, ErrCodeSpawnExecutionIncomplete,
			"proposal approved but spawn execution failed; retry recompute to recover",
			SpawnExecutionIncompleteDetails{
				ProposalID:  committed.ProposalID,
				EntityID:    committed.EntityID,
				Approved:    true,
				Recoverable: true,
				Error:       spawnErr.Error(),
				Completed:   spawnResults,
			},
		)
		return
	}
	WriteJSON(w, http.StatusOK, wikiReviewSpawnResp{Proposal: committed, Document: &storedDoc, SpawnResults: spawnResults})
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
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	entityID := query.Get("entity_id")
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
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	entityID := query.Get("entity_id")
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
	query, ok := parseRequestQuery(w, r)
	if !ok {
		return
	}
	entityID := query.Get("entity_id")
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

func (h *wikiHandlers) handlePublishDraft(w http.ResponseWriter, r *http.Request) {
	if h.store == nil || h.draftAuthz == nil || h.draftAuthz.lookup == nil {
		writeInternalError(w)
		return
	}
	authCtx, ok := h.draftAuthz.authContext(w, r)
	if !ok || h.draftAuthz.rejectUnbondedAgent(w, authCtx) {
		return
	}
	entityID := strings.TrimSpace(chi.URLParam(r, "entityID"))
	var req wikiPublishDraftWithSpawnReq
	if !decodeV2OrFail(w, r, &req, "draft_id", "expected_draft_rev", "expected_document_version") {
		return
	}
	ctx := r.Context()
	acting := authCtx.EffectiveActorPrincipal()
	snap, werr := h.snapshot(ctx, acting)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	draft, ok := h.authorizeDraftPublish(w, ctx, authCtx, snap.Catalog, entityID, strings.TrimSpace(req.DraftID))
	if !ok {
		return
	}
	meta, readable := wikiReadableMeta(snap.Catalog, acting, entityID)
	if !readable {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "wiki not found")
		return
	}
	h.executeDualCASPublish(w, ctx, snap, meta, acting, draft.DraftID, req)
}

func (h *wikiHandlers) authorizeDraftPublish(
	w http.ResponseWriter,
	ctx context.Context,
	authCtx AuthContext,
	cat domain.CatalogState,
	entityID, draftID string,
) (collab.UserDraft, bool) {
	if draftID == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "draft_id is required")
		return collab.UserDraft{}, false
	}
	draft, err := h.draftAuthz.lookup.GetUserDraftByID(ctx, draftID)
	if errors.Is(err, collab.ErrNotFound) || (err == nil && draft.EntityID != entityID) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return collab.UserDraft{}, false
	}
	if err != nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	if err := AuthorizeDraftAccess(authCtx, cat, draft, DraftActionPublish); err != nil {
		writeDraftAuthzError(w, err, "draft not found")
		return collab.UserDraft{}, false
	}
	return draft, true
}

func (h *wikiHandlers) checkLockedDraftRev(
	w http.ResponseWriter,
	ctx context.Context,
	draftID string,
	expectedRev uint64,
) (collab.UserDraft, bool) {
	current, err := h.draftAuthz.lookup.GetUserDraftByID(ctx, draftID)
	if errors.Is(err, collab.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "draft not found")
		return collab.UserDraft{}, false
	}
	if err != nil {
		writeInternalError(w)
		return collab.UserDraft{}, false
	}
	if expectedRev == 0 || current.DraftRev != expectedRev {
		WriteErrorWithDetails(w, http.StatusConflict, ErrCodeStaleDraftRevision, "stale draft revision", DraftStaleRevisionDetails{
			CurrentRev: current.DraftRev,
		})
		return collab.UserDraft{}, false
	}
	return current, true
}

func (h *wikiHandlers) executeDualCASPublish(
	w http.ResponseWriter,
	ctx context.Context,
	snap *catalog.GetCatalogResp,
	meta domain.EntityMeta,
	acting protocol.CallerPrincipal,
	draftID string,
	req wikiPublishDraftWithSpawnReq,
) {
	draft, ok := h.checkLockedDraftRev(w, ctx, draftID, req.ExpectedDraftRev)
	if !ok {
		return
	}
	frozenMarkdown := draft.ContentMarkdown
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		summary = strings.TrimSpace(draft.Summary)
	}
	latest, exists, werr := h.latestDocument(ctx, meta.EntityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	var latestVersion uint64
	if exists {
		latestVersion = latest.Version
	}
	if !h.checkPartialVisibilityForPublish(w, ctx, snap.Catalog, acting, meta.EntityID, latest, exists) {
		return
	}
	if req.ExpectedDocumentVersion != latestVersion {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return
	}
	decision, err := domain.EvaluateV2WriteGate(snap.Catalog, acting, meta.OwnerSpacePath)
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
	if !h.checkAgentEvidenceForPublish(w, ctx, snap.Catalog, acting, meta, frozenMarkdown) {
		return
	}
	plan, werr := buildWikiPlan(ctx, h.client, snap, meta, acting, frozenMarkdown, req.RetractLinks, req.ExpectedDocumentVersion, baseDoc)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	mu := h.lockFor(meta.EntityID)
	mu.Lock()
	defer mu.Unlock()
	if _, ok := h.checkLockedDraftRev(w, ctx, draftID, req.ExpectedDraftRev); !ok {
		return
	}
	lockedLatest, lockedExists, werr := h.latestDocument(ctx, meta.EntityID)
	if werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	var lockedVersion uint64
	if lockedExists {
		lockedVersion = lockedLatest.Version
	}
	if lockedVersion != req.ExpectedDocumentVersion {
		WriteError(w, http.StatusConflict, ErrCodeStaleWikiVersion, "stale wiki version")
		return
	}
	h.commitDualCASPublish(w, ctx, snap.Catalog, decision.Outcome, meta, acting, frozenMarkdown, summary, req, plan)
}

func (h *wikiHandlers) checkAgentEvidenceForPublish(
	w http.ResponseWriter,
	ctx context.Context,
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	meta domain.EntityMeta,
	markdown string,
) bool {
	if h.spawnGov == nil || wikiObjectKind(meta) != domain.ObjectKindEvent {
		return true
	}
	refs := newWikiViewRefs()
	refs.addEntity(cat, meta.EntityID)
	refs.addMarkdown(cat, markdown)
	view, werr := h.loadView(ctx, cat, acting, refs)
	if werr != nil {
		writeWikiFailure(w, werr)
		return false
	}
	if werr := h.spawnGov.validateAgentEvidence(ctx, meta, view, markdown, nil); werr != nil {
		writeWikiFailure(w, werr)
		return false
	}
	return true
}

func (h *wikiHandlers) checkPartialVisibilityForPublish(
	w http.ResponseWriter,
	ctx context.Context,
	cat domain.CatalogState,
	acting protocol.CallerPrincipal,
	entityID string,
	latest collab.WikiDocument,
	exists bool,
) bool {
	if !exists {
		return true
	}
	refs := newWikiViewRefs()
	refs.addEntity(cat, entityID)
	refs.addMarkdown(cat, latest.ContentMarkdown)
	view, werr := h.loadView(ctx, cat, acting, refs)
	if werr != nil {
		writeWikiFailure(w, werr)
		return false
	}
	_, changed := collab.RedactWikiMarkdown(latest.ContentMarkdown, collab.RedactionContext{EntityID: entityID, Policy: view})
	if changed {
		WriteError(w, http.StatusForbidden, ErrCodePartialVisibilityEditForbidden, "partial visibility edit forbidden")
		return false
	}
	return true
}

func (h *wikiHandlers) commitDualCASPublish(
	w http.ResponseWriter,
	ctx context.Context,
	cat domain.CatalogState,
	outcome domain.WriteGateOutcome,
	meta domain.EntityMeta,
	acting protocol.CallerPrincipal,
	frozenMarkdown, summary string,
	req wikiPublishDraftWithSpawnReq,
	plan *wikiPlan,
) {
	entityID := meta.EntityID
	if outcome == domain.WriteGatePending {
		h.createGovernedProposal(w, ctx, cat, meta, req.ExpectedDocumentVersion, frozenMarkdown, summary, req.RetractLinks, plan, acting, req.StrictNoAutoSpawn)
		return
	}
	if werr := h.spawnGov.persistStrictBeforeCommit(ctx, meta, req.StrictNoAutoSpawn); werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	commitSummary := summary
	if commitSummary == "" {
		commitSummary = fmt.Sprintf("Wiki edit v%d", req.ExpectedDocumentVersion+1)
	}
	operation := wikiOperationRef{
		store:       h.store,
		operationID: directWikiOperationID(entityID, req.ExpectedDocumentVersion+1, acting),
	}
	if werr := executeWikiPlan(ctx, h.client, operation, acting, plan, commitSummary); werr != nil {
		writeWikiFailure(w, werr)
		return
	}
	doc := collab.WikiDocument{
		EntityID:        entityID,
		Version:         req.ExpectedDocumentVersion + 1,
		ContentMarkdown: plan.BackfilledMarkdown,
		AuthorPrincipal: acting,
		Summary:         summary,
	}
	stored, err := h.store.PutWikiDocument(ctx, req.ExpectedDocumentVersion, doc)
	if err != nil {
		writeWikiFailure(w, wikiStoreError(err, "wiki not found"))
		return
	}
	h.spawnGov.writeDirectCommitResponse(w, ctx, acting, meta, stored, req.StrictNoAutoSpawn)
}
