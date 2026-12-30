package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

type v2Handlers struct {
	client      *ActorClient
	coordinator *EvalCoordinator
}

func newV2Handlers(client *ActorClient, coordinator *EvalCoordinator) *v2Handlers {
	return &v2Handlers{client: client, coordinator: coordinator}
}

type v2SetVisibilityRequest struct {
	SpacePath               string            `json:"space_path"`
	PackageVisibility       domain.Visibility `json:"package_visibility"`
	DefaultObjectVisibility domain.Visibility `json:"default_object_visibility"`
}

type v2SetImportsRequest struct {
	SpacePath string                 `json:"space_path"`
	Imports   []domain.PackageImport `json:"imports"`
}

type v2ModifyLinkRequest struct {
	Predicate           string `json:"predicate"`
	EvidenceOriginSpace string `json:"evidence_origin_space"`
	EvidenceClaimID     string `json:"evidence_claim_id"`
}

type v2ReviewLinkRequest struct {
	Side            domain.PeerReviewSide `json:"side"`
	ExpectedVersion uint64                `json:"expected_version"`
	Approve         bool                  `json:"approve"`
	Comment         string                `json:"comment"`
}

type v2RevokeLinkRequest struct {
	Reason string `json:"reason"`
}

type v2UpdateSettingsRequest struct {
	SpacePath       string            `json:"space_path"`
	Visibility      domain.Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks *bool             `json:"auto_accept_links,omitempty"`
}

type v2EvalResponse struct {
	domain.UnionEvalResult
	CostMetrics EvalCostMetrics `json:"cost_metrics"`
}

type v2RevalidateRequest struct {
	CurrentRequest domain.ScopeRequest    `json:"current_request"`
	AsyncResult    domain.AsyncEvalResult `json:"async_result"`
}

type v2RevalidateResponse struct {
	Verdict domain.RevalidationVerdict `json:"verdict"`
	Valid   bool                       `json:"valid"`
}

func (h *v2Handlers) handleSetVisibility(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2SetVisibilityRequest
	if !decodeV2OrFail(w, r, &req,
		"space_path", "package_visibility", "default_object_visibility") {
		return
	}
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:                    catalog.CmdSetVisibility,
		SpacePath:               req.SpacePath,
		PackageVisibility:       req.PackageVisibility,
		DefaultObjectVisibility: req.DefaultObjectVisibility,
	}, http.StatusOK)
}

func (h *v2Handlers) handleSetImports(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2SetImportsRequest
	if !decodeV2OrFail(w, r, &req, "space_path", "imports") {
		return
	}
	snap, err := h.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !h.preValidateImports(w, r, snap.Catalog, principal, req) {
		return
	}
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:      catalog.CmdSetImports,
		SpacePath: req.SpacePath,
		Imports:   req.Imports,
	}, http.StatusOK)
}

func (h *v2Handlers) preValidateImports(
	w http.ResponseWriter,
	r *http.Request,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	req v2SetImportsRequest,
) bool {
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return false
	}
	if _, exists := cat.Spaces[norm]; !exists {
		return true
	}
	if principal.Kind != protocol.PrincipalUser {
		return true
	}
	perm, permErr := domain.EffectivePermissions(cat, principal, norm)
	if permErr != nil || !perm.Has(domain.PermGovern) {
		return true
	}
	state, err := h.client.rawState(r.Context(), norm)
	if err != nil {
		writeInternalError(w)
		return false
	}
	var local domain.OntologyLayer
	if state != nil {
		local = state.Ontology
	}
	if _, err := h.client.mergeSpaceImports(
		r.Context(), cat, principal, norm, local, req.Imports,
	); err != nil {
		writeV2DomainError(w, err)
		return false
	}
	return true
}

func (h *v2Handlers) handleProposePeerLink(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req domain.ProposePeerLinkReq
	if !decodeV2OrFail(w, r, &req,
		"link_id", "source_space_path", "source_entity_id",
		"target_space_path", "target_entity_id", "predicate",
		"evidence_origin_space", "evidence_claim_id",
	) {
		return
	}
	snap, err := h.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	if !h.requireActiveEvidence(w, r, snap.Catalog, principal,
		req.EvidenceOriginSpace, req.EvidenceClaimID) {
		return
	}
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:               catalog.CmdProposePeerLink,
		SpacePath:          req.SourceSpacePath,
		ProposePeerLinkReq: &req,
	}, http.StatusCreated)
}

func (h *v2Handlers) handleModifyPeerLink(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2ModifyLinkRequest
	if !decodeV2OrFail(w, r, &req,
		"predicate", "evidence_origin_space", "evidence_claim_id") {
		return
	}
	cat, link, ok := h.resolveReadableLink(w, r, principal)
	if !ok {
		return
	}
	if !h.requireActiveEvidence(w, r, cat, principal,
		req.EvidenceOriginSpace, req.EvidenceClaimID) {
		return
	}
	linkID := resolveRouteLinkID(r)
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:      catalog.CmdModifyPeerLink,
		SpacePath: link.SourceSpacePath,
		ModifyPeerLinkReq: &domain.ModifyPeerLinkReq{
			LinkID:              linkID,
			Predicate:           req.Predicate,
			EvidenceOriginSpace: req.EvidenceOriginSpace,
			EvidenceClaimID:     req.EvidenceClaimID,
		},
	}, http.StatusOK)
}

func (h *v2Handlers) handleReviewPeerLink(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2ReviewLinkRequest
	if !decodeV2OrFail(w, r, &req,
		"side", "expected_version", "approve", "comment") {
		return
	}
	_, link, ok := h.resolveReadableLink(w, r, principal)
	if !ok {
		return
	}
	linkID := resolveRouteLinkID(r)
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:      catalog.CmdReviewPeerLink,
		SpacePath: link.SourceSpacePath,
		ReviewPeerLinkReq: &domain.ReviewPeerLinkReq{
			LinkID:          linkID,
			Side:            req.Side,
			ExpectedVersion: req.ExpectedVersion,
			Approve:         req.Approve,
			Comment:         req.Comment,
		},
	}, http.StatusOK)
}

func (h *v2Handlers) handleRevokePeerLink(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2RevokeLinkRequest
	if !decodeV2OrFail(w, r, &req, "reason") {
		return
	}
	spacePath, ok := h.resolveRevocableLinkSpace(w, r, principal)
	if !ok {
		return
	}
	linkID := resolveRouteLinkID(r)
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:      catalog.CmdRevokePeerLink,
		SpacePath: spacePath,
		RevokePeerLinkReq: &domain.RevokePeerLinkReq{
			LinkID: linkID,
			Reason: req.Reason,
		},
	}, http.StatusOK)
}

func (h *v2Handlers) resolveRevocableLinkSpace(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
) (string, bool) {
	snap, err := h.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return "", false
	}
	link, ok := snap.Catalog.PeerLinks[resolveRouteLinkID(r)]
	if !ok {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "link not found")
		return "", false
	}
	if linkReadableBy(snap.Catalog, principal, link) {
		return link.SourceSpacePath, true
	}
	for _, path := range []string{link.SourceSpacePath, link.TargetSpacePath} {
		perm, permErr := domain.EffectivePermissions(snap.Catalog, principal, path)
		if permErr == nil && perm.Has(domain.PermGovern) {
			return path, true
		}
	}
	WriteError(w, http.StatusNotFound, "NOT_FOUND", "link not found")
	return "", false
}

func (h *v2Handlers) handleRegisterEntity(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	req, ownerPath, kind, ok := decodeRegisterEntityReq(w, r)
	if !ok {
		return
	}
	snap, ownerNode, ok := h.loadRegisterEntityOwner(w, r, principal, ownerPath)
	if !ok {
		return
	}
	if !authorizeRegisterEntity(w, snap.Catalog, principal, ownerPath) {
		return
	}
	if !checkExistingRegisterEntity(w, snap.Catalog, principal, req.EntityID, ownerPath, kind) {
		return
	}
	applyRegisterEntityDefaults(&req, ownerNode, ownerPath, kind)
	resp, err := h.client.RegisterEntity(r.Context(), req)
	if err != nil {
		writeV2DomainError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, resp)
}

func decodeRegisterEntityReq(
	w http.ResponseWriter,
	r *http.Request,
) (catalog.RegisterEntityReq, string, domain.ObjectKind, bool) {
	var req catalog.RegisterEntityReq
	if !decodeV2OrFail(w, r, &req, "entity_id", "owner_space_path") {
		return req, "", "", false
	}
	if strings.TrimSpace(req.EntityID) == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "entity_id is required")
		return req, "", "", false
	}
	ownerPath, err := domain.NormalizeSpacePath(req.OwnerSpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return req, "", "", false
	}
	kind, err := domain.NormalizeObjectKind(req.ObjectKind)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid object kind")
		return req, "", "", false
	}
	if req.Visibility != "" && !req.Visibility.Valid() {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid visibility")
		return req, "", "", false
	}
	return req, ownerPath, kind, true
}

func (h *v2Handlers) loadRegisterEntityOwner(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
	ownerPath string,
) (*catalog.GetCatalogResp, domain.SpaceNode, bool) {
	snap, err := h.client.GetCatalogSnapshotPreservingArchived(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return nil, domain.SpaceNode{}, false
	}
	ownerNode, exists := snap.Catalog.Spaces[ownerPath]
	if !exists || ownerNode.Archived {
		WriteError(w, http.StatusNotFound, "SPACE_NOT_FOUND", "space not found")
		return nil, domain.SpaceNode{}, false
	}
	return snap, ownerNode, true
}

func authorizeRegisterEntity(
	w http.ResponseWriter,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	ownerPath string,
) bool {
	perm, permErr := domain.EffectivePermissions(cat, principal, ownerPath)
	if permErr != nil || !perm.Has(domain.PermWrite) {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
		return false
	}
	if principal.Kind == protocol.PrincipalAgent {
		mode, modeErr := domain.EffectiveAgentMode(cat, ownerPath)
		if modeErr != nil || mode == domain.AgentModeReadOnly {
			WriteError(w, http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent writes are forbidden in read-only spaces")
			return false
		}
	}
	return true
}

func checkExistingRegisterEntity(
	w http.ResponseWriter,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	entityID, ownerPath string,
	kind domain.ObjectKind,
) bool {
	if existing, exists := cat.EntityRegistry[entityID]; exists {
		if existingOwner := existing.OwnerSpacePath; existingOwner != "" && existingOwner != ownerPath {
			ownerPerm, ownerPermErr := domain.EffectivePermissions(cat, principal, existingOwner)
			if ownerPermErr != nil || !ownerPerm.Has(domain.PermWrite) {
				WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
				return false
			}
		}
		if existing.Archived {
			WriteError(w, http.StatusConflict, "ENTITY_ARCHIVED", "entity is archived")
			return false
		}
		if existing.EffectiveObjectKind() != kind {
			WriteError(w, http.StatusConflict, "OBJECT_KIND_IMMUTABLE", "entity object_kind is immutable")
			return false
		}
	}
	return true
}

func applyRegisterEntityDefaults(
	req *catalog.RegisterEntityReq,
	ownerNode domain.SpaceNode,
	ownerPath string,
	kind domain.ObjectKind,
) {
	if req.Visibility == "" && ownerNode.DefaultObjectVisibility != "" {
		req.Visibility = ownerNode.DefaultObjectVisibility
	}
	req.OwnerSpacePath = ownerPath
	req.ObjectKind = kind
}

func (h *v2Handlers) handleMoveEntity(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req domain.MoveEntityReq
	if !decodeV2OrFail(w, r, &req,
		"entity_id", "from_space_path", "to_space_path") {
		return
	}
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind:          catalog.CmdMoveEntity,
		SpacePath:     req.ToSpacePath,
		MoveEntityReq: &req,
	}, http.StatusOK)
}

func (h *v2Handlers) handleUpdateEntitySettings(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2UpdateSettingsRequest
	if !decodeV2OrFail(w, r, &req, "space_path") {
		return
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
		return
	}
	snap, err := h.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return
	}
	entityID := resolveRouteParam(r, "entityID")
	if principal.Kind == protocol.PrincipalUser {
		meta, exists := snap.Catalog.EntityRegistry[entityID]
		if !exists {
			WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found")
			return
		}
		owner := meta.OwnerSpacePath
		perm, permErr := domain.EffectivePermissions(snap.Catalog, principal, owner)
		readable := permErr == nil && perm.Has(domain.PermRead)
		authorized := permErr == nil && perm.Has(domain.PermGovern)
		if !readable && !authorized {
			// Mask unreadable entities identically to missing ones.
			WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found")
			return
		}
		if authorized && owner != "" && owner != norm {
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "space_path does not match owning directory")
			return
		}
	}
	// Leave SpacePath empty so event routing always uses the actor's authoritative owner.
	h.dispatchCatalog(w, r, principal, catalog.CatalogCommandReq{
		Kind: catalog.CmdUpdateEntitySettings,
		EntitySettingsReq: &domain.UpdateEntitySettingsReq{
			EntityID:        entityID,
			Visibility:      req.Visibility,
			AutoAcceptLinks: req.AutoAcceptLinks,
		},
	}, http.StatusOK)
}

func (h *v2Handlers) handleEval(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req domain.ScopeRequest
	if !decodeV2OrFail(w, r, &req,
		"mode", "viewer_space_path", "root_entity_ids") {
		return
	}
	if strings.TrimSpace(req.CaseID) != "" {
		w.Header().Set("Deprecation", "true")
	}
	if err := validateScopeRequest(req); err != nil {
		writeV2DomainError(w, err)
		return
	}
	result, cost, err := h.coordinator.Evaluate(r.Context(), principal, req)
	if err != nil {
		writeEvalError(w, r, err)
		return
	}
	normalizeEvalSnapshot(result.Snapshot)
	if result.Manifest.SpaceEpochs == nil {
		result.Manifest.SpaceEpochs = map[string]uint64{}
	}
	WriteJSON(w, http.StatusOK, v2EvalResponse{
		UnionEvalResult: result,
		CostMetrics:     cost,
	})
}

func normalizeEvalSnapshot(snapshot *domain.EvalSnapshot) {
	if snapshot == nil {
		return
	}
	if snapshot.Mentions.CanonicalByMention == nil {
		snapshot.Mentions.CanonicalByMention = map[string]string{}
	}
	if snapshot.Mentions.ClusterMembers == nil {
		snapshot.Mentions.ClusterMembers = map[string][]string{}
	}
	if snapshot.Facts == nil {
		snapshot.Facts = map[string]domain.GroundedFact{}
	}
	for key, fact := range snapshot.Facts {
		if fact.Args == nil {
			fact.Args = []string{}
		}
		snapshot.Facts[key] = fact
	}
	if snapshot.OrderedFacts == nil {
		snapshot.OrderedFacts = []domain.GroundedFact{}
	}
	for i := range snapshot.OrderedFacts {
		if snapshot.OrderedFacts[i].Args == nil {
			snapshot.OrderedFacts[i].Args = []string{}
		}
	}
}

func (h *v2Handlers) handleRevalidate(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	var req v2RevalidateRequest
	if !decodeV2OrFail(w, r, &req, "current_request", "async_result") {
		return
	}
	if err := validateScopeRequest(req.CurrentRequest); err != nil {
		writeV2DomainError(w, err)
		return
	}
	verdict, err := h.coordinator.Revalidate(
		r.Context(), principal, req.CurrentRequest, req.AsyncResult,
	)
	if err != nil {
		h.writeRevalidateError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, v2RevalidateResponse{
		Verdict: verdict,
		Valid:   verdict == domain.VerdictValid,
	})
}

func (h *v2Handlers) writeRevalidateError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		return
	case errors.Is(err, domain.ErrPermissionDenied),
		errors.Is(err, domain.ErrEntityNotFound),
		errors.Is(err, domain.ErrSpaceNotFound):
		WriteJSON(w, http.StatusOK, v2RevalidateResponse{
			Verdict: domain.VerdictPermissionDenied,
			Valid:   false,
		})
	case errors.Is(err, context.DeadlineExceeded):
		WriteJSON(w, http.StatusOK, v2RevalidateResponse{
			Verdict: domain.VerdictStaleMustReeval,
			Valid:   false,
		})
	default:
		writeV2DomainError(w, err)
	}
	_ = r
}

func (h *v2Handlers) dispatchCatalog(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
	req catalog.CatalogCommandReq,
	successStatus int,
) {
	req.Actor = principal
	resp, err := h.client.ApplyCatalogCommand(r.Context(), req)
	if err != nil {
		writeInternalError(w)
		return
	}
	if !resp.Accepted {
		writeCommandRejected(w, resp.ErrorCode)
		return
	}
	WriteJSON(w, successStatus, resp)
}

func (h *v2Handlers) resolveReadableLink(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
) (domain.CatalogState, domain.PeerLink, bool) {
	snap, err := h.client.GetCatalogSnapshot(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return domain.CatalogState{}, domain.PeerLink{}, false
	}
	linkID := resolveRouteLinkID(r)
	link, ok := snap.Catalog.PeerLinks[linkID]
	if !ok || !linkReadableBy(snap.Catalog, principal, link) {
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "link not found")
		return domain.CatalogState{}, domain.PeerLink{}, false
	}
	return snap.Catalog, link, true
}

func (h *v2Handlers) requireActiveEvidence(
	w http.ResponseWriter,
	r *http.Request,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	originRaw, claimID string,
) bool {
	if !h.activeEvidence(r.Context(), cat, principal, originRaw, claimID) {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "evidence claim is not active")
		return false
	}
	return true
}

func (h *v2Handlers) activeEvidence(
	ctx context.Context,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	originRaw, claimID string,
) bool {
	origin, err := domain.NormalizeSpacePath(originRaw)
	if err != nil {
		return false
	}
	claim := strings.TrimSpace(claimID)
	if claim == "" {
		return false
	}
	perm, err := domain.EffectivePermissions(cat, principal, origin)
	if err != nil || !perm.Has(domain.PermRead) {
		return false
	}
	entityIDs := evidenceEntityIDs(cat, principal, origin, claim)
	if len(entityIDs) == 0 {
		return false
	}
	resp, err := h.client.QuerySpace(ctx, origin, space.QuerySpaceReq{
		SpacePath:       origin,
		Kind:            space.QueryEntitySlice,
		EntityIDs:       entityIDs,
		AllowedClaimIDs: []string{claim},
		MaxRows:         1,
	})
	if err != nil || resp == nil {
		return false
	}
	return len(resp.Claims) > 0
}

func evidenceEntityIDs(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	origin, claimID string,
) []string {
	ids := make([]string, 0)
	for entityID, locators := range cat.EntityFactIndex {
		for _, loc := range locators {
			if loc.OriginSpacePath != origin || loc.ClaimID != claimID {
				continue
			}
			readable, err := domain.CanReadFactLocator(cat, principal, origin, loc)
			if err == nil && readable {
				ids = append(ids, entityID)
			}
			break
		}
	}
	sort.Strings(ids)
	return ids
}

func validateScopeRequest(req domain.ScopeRequest) error {
	if req.Mode != domain.ScopeModeRoots && req.Mode != domain.ScopeModeDirectory {
		return fmt.Errorf("%w: invalid scope mode", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(req.ViewerSpacePath) == "" {
		return fmt.Errorf("%w: viewer_space_path is required", domain.ErrInvalidInput)
	}
	for _, root := range req.RootEntityIDs {
		if strings.TrimSpace(root) == "" {
			return fmt.Errorf("%w: blank root entity id", domain.ErrInvalidInput)
		}
	}
	if req.Mode == domain.ScopeModeRoots && len(req.RootEntityIDs) == 0 {
		return fmt.Errorf("%w: root_entity_ids must not be empty for ROOTS", domain.ErrInvalidInput)
	}
	return nil
}

func writeEvalError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeV2DomainError(w, err)
		return
	}
	writeV2DomainError(w, err)
	_ = r
}

func writeV2DomainError(w http.ResponseWriter, err error) {
	if conflicts, ok := predicateConflicts(err); ok {
		WriteErrorWithDetails(
			w, http.StatusConflict, "PREDICATE_CONFLICT",
			"predicate conflict between imported ontologies",
			map[string]any{"conflicts": conflicts},
		)
		return
	}
	switch {
	case errors.Is(err, domain.ErrInvalidInput):
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid input")
	case errors.Is(err, domain.ErrInvalidSpacePath):
		WriteError(w, http.StatusBadRequest, "INVALID_SPACE_PATH", "invalid space path")
	case errors.Is(err, domain.ErrGovernanceHumanOnly):
		WriteError(w, http.StatusForbidden, "GOVERNANCE_HUMAN_ONLY", "human governance required")
	case errors.Is(err, domain.ErrPermissionDenied):
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
	case errors.Is(err, domain.ErrPeerLinkNotFound):
		WriteError(w, http.StatusNotFound, "NOT_FOUND", "link not found")
	case errors.Is(err, domain.ErrEntityNotFound):
		WriteError(w, http.StatusNotFound, "ENTITY_NOT_FOUND", "entity not found")
	case errors.Is(err, domain.ErrSpaceNotFound):
		WriteError(w, http.StatusNotFound, "SPACE_NOT_FOUND", "space not found")
	case errors.Is(err, domain.ErrSnapshotConflict):
		WriteErrorWithDetails(
			w, http.StatusConflict, "SNAPSHOT_CONFLICT",
			"snapshot changed during evaluation",
			map[string]any{"retryable": true},
		)
	case errors.Is(err, domain.ErrStaleLinkVersion):
		WriteError(w, http.StatusConflict, "STALE_LINK_VERSION", "stale link version")
	case errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "TIMEOUT", "evaluation timed out")
	default:
		writeInternalError(w)
	}
}

func predicateConflicts(err error) ([]domain.PredicateConflict, bool) {
	var ptr *domain.PredicateConflictError
	if errors.As(err, &ptr) && ptr != nil {
		return ptr.Conflicts, true
	}
	var val domain.PredicateConflictError
	if errors.As(err, &val) {
		return val.Conflicts, true
	}
	return nil, false
}
