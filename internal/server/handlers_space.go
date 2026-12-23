package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type spaceServer struct {
	client *ActorClient
}

func newSpaceHandlers(client *ActorClient) *spaceServer {
	return &spaceServer{client: client}
}

type spaceMutationRequest struct {
	SpacePath string               `json:"space_path"`
	Summary   string               `json:"summary"`
	Mutation  domain.WriteMutation `json:"mutation"`
}

type reviewPendingRequest struct {
	SpacePath string `json:"space_path"`
	Approve   bool   `json:"approve"`
	Comment   string `json:"comment"`
}

type rollbackBotRequest struct {
	SpacePath string                `json:"space_path"`
	Req       domain.BotRollbackReq `json:"req"`
}

type spaceQueryRequest struct {
	SpacePath     string             `json:"space_path"`
	Kind          space.QueryKind    `json:"kind"`
	CaseID        string             `json:"case_id,omitempty"`
	EvalOpts      domain.EvalOptions `json:"eval_opts,omitempty"`
	FromRevID     uint64             `json:"from_rev_id,omitempty"`
	ToRevID       uint64             `json:"to_rev_id,omitempty"`
	CandidateRule *domain.RuleDef    `json:"candidate_rule,omitempty"`
	MaskAfterSeq  uint64             `json:"mask_after_seq,omitempty"`
	Offset        *int               `json:"offset,omitempty"`
	Limit         *int               `json:"limit,omitempty"`
}

func (s *spaceServer) handleApplyMutation(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req spaceMutationRequest
	if !decodeLegacyRejectingFields(
		w, r, &req, []string{"space_path", "summary", "mutation"},
		"via_symlink_link_id", "expected_symlink_epoch",
	) {
		return
	}
	if strings.TrimSpace(req.Summary) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "summary must not be blank")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	target, actorReq, ok := resolveMutationTarget(w, snap.Catalog, norm, principal, req)
	if !ok {
		return
	}
	ontos, err := s.collectOntologies(r.Context(), snap.Catalog, principal, target)
	if err != nil {
		writeInternalError(w)
		return
	}
	actorReq.Catalog = snap.Catalog
	actorReq.AncestorOntologies = ontos
	resp, err := s.client.ApplySpaceMutation(r.Context(), target, actorReq)
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	status := http.StatusOK
	if resp.Result.Outcome == domain.OutcomeQueuedForReview {
		status = http.StatusAccepted
	}
	if resp.Result.Outcome == domain.OutcomeCommitted {
		s.propagateDefaultObjectVisibility(r.Context(), snap.Catalog, target, principal, req.Mutation)
	}
	WriteJSON(w, status, resp)
}

type expectedEntity struct {
	id       string
	claimIDs map[string]bool
}

func (s *spaceServer) propagateDefaultObjectVisibility(
	ctx context.Context,
	before domain.CatalogState,
	spacePath string,
	actor protocol.CallerPrincipal,
	mutation domain.WriteMutation,
) {
	node, ok := before.Spaces[spacePath]
	if !ok || node.DefaultObjectVisibility == "" || node.DefaultObjectVisibility == domain.VisibilityInternal {
		return
	}
	state, err := s.client.rawState(ctx, spacePath)
	if err != nil {
		return
	}
	expected := expectedNewEntities(state, before.EntityRegistry, mutation)
	if len(expected) == 0 {
		return
	}
	snap, ok := s.waitForExpectedEntities(ctx, actor, spacePath, expected)
	if !ok {
		return
	}
	for _, want := range expected {
		meta, exists := snap.Catalog.EntityRegistry[want.id]
		if !exists || meta.OwnerSpacePath != spacePath || meta.Visibility != domain.VisibilityInternal {
			continue
		}
		_, _ = s.client.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind:  catalog.CmdUpdateEntitySettings,
			Actor: actor,
			EntitySettingsReq: &domain.UpdateEntitySettingsReq{
				EntityID:   want.id,
				Visibility: node.DefaultObjectVisibility,
			},
		})
	}
}

func expectedNewEntities(
	state *domain.SpaceState,
	existing map[string]domain.EntityMeta,
	mutation domain.WriteMutation,
) []expectedEntity {
	if state == nil {
		return nil
	}
	onto := serverFootprintOntology(state)
	canon := domain.ResolveCanonicalMentions(state.Ledger, 0)
	byID := make(map[string]*expectedEntity)
	add := func(id, claimID string) {
		if id == "" {
			return
		}
		if _, ok := existing[id]; ok {
			return
		}
		item := byID[id]
		if item == nil {
			item = &expectedEntity{id: id, claimIDs: make(map[string]bool)}
			byID[id] = item
		}
		if claimID != "" {
			item.claimIDs[claimID] = true
		}
	}
	for _, mc := range mutation.Claims {
		claim, ok := state.Ledger.Claims[mc.ID]
		if !ok || !domain.IsClaimActive(state.Ledger, mc.ID, 0) {
			continue
		}
		for _, id := range claimEntityIDs(claim, onto, canon) {
			add(id, mc.ID)
		}
	}
	mentionIDs := make([]string, 0, len(mutation.Mentions))
	for _, mention := range mutation.Mentions {
		if !isValidScopedMentionID(mention.ID) || !domain.IsObservationActive(state.Ledger, mention.ObsID, 0) {
			continue
		}
		mentionIDs = append(mentionIDs, canonicalMentionID(canon, mention.ID))
	}
	if len(mentionIDs) > 0 {
		adj := domain.RebuildSpaceAdjacency(onto, *state)
		claimRefs := activeClaimReferences(state, onto, canon)
		for _, id := range mentionIDs {
			if nativeFootprintDegree(adj, id) > 0 {
				add(id, "")
			}
			for _, claimID := range claimRefs[id] {
				add(id, claimID)
			}
		}
	}
	out := make([]expectedEntity, 0, len(byID))
	for _, item := range byID {
		out = append(out, *item)
	}
	slices.SortFunc(out, func(a, b expectedEntity) int { return strings.Compare(a.id, b.id) })
	return out
}

func activeClaimReferences(
	state *domain.SpaceState,
	onto domain.EffectiveOntology,
	canon domain.MentionResolution,
) map[string][]string {
	refs := make(map[string][]string)
	for claimID, claim := range state.Ledger.Claims {
		if !domain.IsClaimActive(state.Ledger, claimID, 0) {
			continue
		}
		for _, id := range claimEntityIDs(claim, onto, canon) {
			refs[id] = append(refs[id], claimID)
		}
	}
	return refs
}

func nativeFootprintDegree(adj domain.AdjacencyIndex, entityID string) int {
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

func serverFootprintOntology(state *domain.SpaceState) domain.EffectiveOntology {
	onto := domain.ResolveEffectiveOntology(nil, state.Ontology, nil, "")
	for i := len(state.Revisions) - 1; i >= 0; i-- {
		rev := state.Revisions[i]
		if rev.EffectiveOntology == nil {
			continue
		}
		onto = *rev.EffectiveOntology
		terms := make(map[string]domain.TermDef, len(onto.Terms)+len(state.Ontology.Terms))
		for name, term := range onto.Terms {
			terms[name] = term
		}
		for name, term := range state.Ontology.Terms {
			terms[name] = term
		}
		onto.Terms = terms
		break
	}
	return onto
}

func claimEntityIDs(claim domain.Claim, onto domain.EffectiveOntology, canon domain.MentionResolution) []string {
	indexes := claimEntityRoleIndexes(claim, onto)
	ids := make([]string, 0, len(indexes))
	for _, idx := range indexes {
		if idx < 0 || idx >= len(claim.ArgMentionIDs) {
			continue
		}
		raw := claim.ArgMentionIDs[idx]
		if !isValidScopedMentionID(raw) {
			continue
		}
		ids = append(ids, canonicalMentionID(canon, raw))
	}
	return ids
}

func claimEntityRoleIndexes(claim domain.Claim, onto domain.EffectiveOntology) []int {
	term, ok := onto.Terms[claim.Predicate]
	if ok && len(term.Roles) == len(claim.ArgMentionIDs) {
		indexes := make([]int, 0, len(term.Roles))
		for i, role := range term.Roles {
			if role.EntityKind == "" || role.EntityKind == "string" || slices.Contains(claim.ScalarArgIndexes, i) {
				continue
			}
			indexes = append(indexes, i)
		}
		return indexes
	}
	indexes := make([]int, 0, len(claim.ArgMentionIDs))
	for i := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		indexes = append(indexes, i)
	}
	return indexes
}

func isValidScopedMentionID(id string) bool {
	colon := strings.IndexByte(id, ':')
	if colon <= 0 || colon == len(id)-1 {
		return false
	}
	return strings.TrimSpace(id[:colon]) != "" && strings.TrimSpace(id[colon+1:]) != ""
}

func canonicalMentionID(canon domain.MentionResolution, id string) string {
	if canon.CanonicalByMention != nil {
		if canonical, ok := canon.CanonicalByMention[id]; ok && canonical != "" {
			return canonical
		}
	}
	return id
}

func (s *spaceServer) waitForExpectedEntities(
	ctx context.Context,
	actor protocol.CallerPrincipal,
	spacePath string,
	expected []expectedEntity,
) (*catalog.GetCatalogResp, bool) {
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		snap, err := s.client.GetCatalogSnapshot(waitCtx, catalog.GetCatalogReq{Caller: &actor})
		if err == nil && expectedEntitiesPresent(snap.Catalog, spacePath, expected) {
			return snap, true
		}
		select {
		case <-waitCtx.Done():
			return nil, false
		case <-ticker.C:
		}
	}
}

func expectedEntitiesPresent(after domain.CatalogState, spacePath string, expected []expectedEntity) bool {
	for _, want := range expected {
		meta, exists := after.EntityRegistry[want.id]
		if !exists || meta.OwnerSpacePath != spacePath {
			return false
		}
		if len(want.claimIDs) > 0 && !hasClaimLocator(after, spacePath, want) {
			return false
		}
	}
	return true
}

func hasClaimLocator(after domain.CatalogState, spacePath string, want expectedEntity) bool {
	for _, locator := range after.EntityFactIndex[want.id] {
		if locator.OriginSpacePath == spacePath && want.claimIDs[locator.ClaimID] {
			return true
		}
	}
	return false
}

func resolveMutationTarget(
	w http.ResponseWriter,
	cat domain.CatalogState,
	norm string,
	principal protocol.CallerPrincipal,
	req spaceMutationRequest,
) (string, space.ApplyMutationReq, bool) {
	actorReq := space.ApplyMutationReq{
		SpacePath: norm,
		Principal: principal,
		Summary:   req.Summary,
		Mutation:  req.Mutation,
	}
	return norm, actorReq, true
}

func (s *spaceServer) handleReviewPending(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req reviewPendingRequest
	if !decodeOrFail(w, r, &req, "space_path", "approve", "comment") {
		return
	}
	if !principal.IsHumanGovernanceAuthorized() {
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human reviewer required")
		return
	}
	if strings.TrimSpace(req.Comment) == "" {
		WriteError(w, http.StatusBadRequest, "REVIEW_COMMENT_REQUIRED", "review comment required")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	ontos, err := s.collectOntologies(r.Context(), snap.Catalog, principal, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	pendingID := chi.URLParam(r, "pendingID")
	state, err := s.client.rawState(r.Context(), norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.ReviewPending(r.Context(), norm, space.ReviewPendingReq{
		SpacePath:          norm,
		Catalog:            snap.Catalog,
		AncestorOntologies: ontos,
		Reviewer:           principal,
		PendingID:          pendingID,
		Approve:            req.Approve,
		Comment:            req.Comment,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	pending, hasPending := pendingRevisionState(state, pendingID)
	if req.Approve && hasPending && resp.Result.Outcome == domain.OutcomeCommitted {
		s.client.observations.recordCommittedMutation(norm, pending.Mutation, resp.Result.Revision)
		s.propagateDefaultObjectVisibility(r.Context(), snap.Catalog, norm, principal, pending.Mutation)
	}
	WriteJSON(w, http.StatusOK, resp)
}

func pendingRevisionState(state *domain.SpaceState, pendingID string) (domain.PendingRevision, bool) {
	if state == nil {
		return domain.PendingRevision{}, false
	}
	for _, pending := range state.PendingQueue {
		if pending.ID == pendingID && pending.Status == domain.PendingQueued {
			return pending, true
		}
	}
	return domain.PendingRevision{}, false
}

func (s *spaceServer) handleRollbackBot(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req rollbackBotRequest
	if !decodeOrFail(w, r, &req, "space_path", "req") {
		return
	}
	if !principal.IsHumanGovernanceAuthorized() {
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human administrator required")
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	ontos, err := s.collectOntologies(r.Context(), snap.Catalog, principal, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.RollbackBotBatch(r.Context(), norm, space.RollbackBotReq{
		SpacePath:          norm,
		Catalog:            snap.Catalog,
		AncestorOntologies: ontos,
		Admin:              principal,
		Req:                req.Req,
	})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}

func (s *spaceServer) handleQuerySpace(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req spaceQueryRequest
	if !decodeOrFail(w, r, &req, "space_path", "kind") {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	if !validQueryKind(req.Kind) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query kind")
		return
	}
	if err := normalizeQueryPaging(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid pagination")
		return
	}
	snap, err := s.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, norm)
	if err != nil || !perm.Has(domain.PermRead) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "read permission required")
		return
	}
	ontos, err := s.collectOntologies(r.Context(), snap.Catalog, principal, norm)
	if err != nil {
		writeInternalError(w)
		return
	}
	resp, err := s.client.QuerySpace(r.Context(), norm, space.QuerySpaceReq{
		SpacePath:          norm,
		Kind:               req.Kind,
		AncestorOntologies: ontos,
		CaseID:             req.CaseID,
		EvalOpts:           req.EvalOpts,
		FromRevID:          req.FromRevID,
		ToRevID:            req.ToRevID,
		CandidateRule:      req.CandidateRule,
		MaskAfterSeq:       req.MaskAfterSeq,
		Offset:             queryOffset(req.Offset),
		Limit:              queryLimit(req.Limit),
	})
	if err != nil {
		if errors.Is(err, domain.ErrInvalidInput) {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid query input")
			return
		}
		writeInternalError(w)
		return
	}
	if req.Kind == space.QueryActiveClaims {
		trimActiveClaimsProjection(&resp, snap.Catalog, principal, norm)
	}
	WriteJSON(w, http.StatusOK, resp)
}

func normalizeQueryPaging(req *spaceQueryRequest) error {
	if req.Offset != nil && *req.Offset < 0 {
		return errors.New("offset must be non-negative")
	}
	if req.Kind != space.QueryRevisions && req.Kind != space.QueryActiveClaims {
		return nil
	}
	if req.Limit != nil && *req.Limit <= 0 {
		return errors.New("limit must be positive")
	}
	if req.Limit == nil {
		defaultLimit := 50
		req.Limit = &defaultLimit
	}
	return nil
}

func queryOffset(offset *int) int {
	if offset == nil {
		return 0
	}
	return *offset
}

func queryLimit(limit *int) int {
	if limit == nil {
		return 0
	}
	return *limit
}

// trimActiveClaimsProjection removes claims whose entity references are no
// longer readable after a move. Offset/Limit/NextOffset/Total describe the
// actor's pre-trim active-claim sequence; trimming only drops entries in place,
// so callers continue paginating with resp.NextOffset without skipping rows.
func trimActiveClaimsProjection(
	resp **space.QuerySpaceResp,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	origin string,
) {
	if resp == nil || *resp == nil {
		return
	}
	kept := make([]domain.Claim, 0, len((*resp).Claims))
	for _, claim := range (*resp).Claims {
		if activeClaimProjectionReadable(cat, principal, origin, claim) {
			kept = append(kept, claim)
		}
	}
	(*resp).Claims = kept
}

func activeClaimProjectionReadable(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	origin string,
	claim domain.Claim,
) bool {
	foundLocator := false
	for _, locators := range cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != origin || loc.ClaimID != claim.ID {
				continue
			}
			foundLocator = true
			readable, err := domain.CanReadFactLocator(cat, principal, origin, loc)
			if err == nil && readable {
				return true
			}
		}
	}
	if foundLocator {
		return false
	}
	for i, arg := range claim.ArgMentionIDs {
		if slices.Contains(claim.ScalarArgIndexes, i) {
			continue
		}
		meta, ok := cat.EntityRegistry[arg]
		if !ok {
			return false
		}
		readable, err := domain.CanCallerReadObject(
			cat, principal, origin, meta.OwnerSpacePath, meta.Visibility,
		)
		if err != nil || !readable {
			return false
		}
	}
	return true
}

func validQueryKind(kind space.QueryKind) bool {
	switch kind {
	case space.QueryEvalSnapshot, space.QueryRevisionDiff, space.QueryReplayRule,
		space.QueryRawState, space.QueryRevisions, space.QueryActiveClaims:
		return true
	default:
		return false
	}
}

func (s *spaceServer) collectOntologies(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
) ([]domain.OntologyLayer, error) {
	return s.client.CollectImportedOntologies(ctx, cat, principal, spacePath)
}
