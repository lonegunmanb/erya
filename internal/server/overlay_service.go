package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	overlayIDRandomBytes = 6

	ErrCodeOverlayStoreUnavailable = "OVERLAY_STORE_UNAVAILABLE"
	ErrCodeStaleOverlayRevision    = "STALE_OVERLAY_REVISION"
	ErrCodeOverlayTerminal         = "OVERLAY_TERMINAL"
	ErrCodeOverlayReviewRequired   = "OVERLAY_REVIEW_REQUIRED"
	ErrCodePayloadTooLarge         = "PAYLOAD_TOO_LARGE"
	ErrCodeDelegationDraftPinned   = "DELEGATION_DRAFT_PINNED"
	ErrCodeForbidden               = "FORBIDDEN"
	ErrCodeSpaceArchived           = "SPACE_ARCHIVED"
	ErrCodeSpaceNotFound           = "SPACE_NOT_FOUND"
)

// overlayError carries the structured HTTP failure produced by OverlayService.
type overlayError struct {
	Status  int
	Code    string
	Message string
	Details any
}

func overlayErr(status int, code, message string) *overlayError {
	return &overlayError{Status: status, Code: code, Message: message}
}

// OverlayDetail is the REST representation of an overlay with derived state.
type OverlayDetail struct {
	domain.OverlayMeta
	RevisionCount     int  `json:"revision_count"`
	HasWorkingChanges bool `json:"has_working_changes"`
	WorkingItemCount  int  `json:"working_item_count"`
	ItemCount         int  `json:"item_count"`
}

// OverlayService orchestrates overlay metadata, lifecycle, descriptions,
// comments, and the delegation/404 authorization gates.
type OverlayService struct {
	client   *ActorClient
	store    collab.OverlayStore
	comments collab.ReviewCommentStore
	now      func() time.Time
}

func newOverlayService(
	client *ActorClient,
	store collab.OverlayStore,
	comments collab.ReviewCommentStore,
	nowFn func() time.Time,
) *OverlayService {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &OverlayService{client: client, store: store, comments: comments, now: nowFn}
}

type overlayAccess struct {
	meta    domain.OverlayMeta
	catalog domain.CatalogState
	perm    domain.PermissionMask
}

type overlayCreateRequest struct {
	IdempotencyKey      string
	SpacePath           string
	Title               string
	DescriptionMarkdown string
}

func (s *OverlayService) requireStore() *overlayError {
	if s == nil || s.store == nil {
		return overlayErr(http.StatusServiceUnavailable, ErrCodeOverlayStoreUnavailable, "overlay store unavailable")
	}
	return nil
}

func overlayCaller(r *http.Request, w http.ResponseWriter) (AuthContext, protocol.CallerPrincipal, bool) {
	if authCtx, ok := AuthContextFromContext(r.Context()); ok {
		return authCtx, authCtx.EffectiveActorPrincipal(), true
	}
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return AuthContext{}, protocol.CallerPrincipal{}, false
	}
	return baselineAuthContext(principal, time.Now().UTC()), principal, true
}

func (s *OverlayService) catalogFor(ctx context.Context, principal protocol.CallerPrincipal) (domain.CatalogState, *overlayError) {
	if s.client == nil {
		return domain.CatalogState{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	snap, err := s.client.GetCatalogSnapshotPreservingArchived(ctx, catalog.GetCatalogReq{Caller: &principal})
	if err != nil || snap == nil {
		return domain.CatalogState{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	return snap.Catalog, nil
}

func authorizeOverlayDelegation(authCtx AuthContext, spacePath string, scope collab.DelegationScope) *overlayError {
	cred := authCtx.Delegation
	if cred == nil {
		return nil
	}
	if cred.DraftID != "" {
		return overlayErr(http.StatusForbidden, ErrCodeDelegationDraftPinned, "draft-pinned delegation cannot access overlays")
	}
	writeOperation := scope == collab.DelegationScopeDraftWrite ||
		scope == collab.DelegationScopeWikiPublish ||
		scope == collab.DelegationScopeObservationWrite
	if writeOperation {
		if !cred.CoversWriteSpace(spacePath) {
			return overlayErr(http.StatusForbidden, ErrCodeDelegationScopeDenied, "delegation scope does not cover overlay space")
		}
	} else if !cred.CoversReadSpace(spacePath) {
		return overlayErr(http.StatusForbidden, ErrCodeDelegationScopeDenied, "delegation scope does not cover overlay space")
	}
	if !cred.HasScope(scope) {
		return overlayErr(http.StatusForbidden, ErrCodeDelegationScopeDenied, "delegation scope does not permit overlay action")
	}
	return nil
}

func rejectReadOnlyAgent(cat domain.CatalogState, principal protocol.CallerPrincipal, spacePath string) *overlayError {
	if principal.Kind != protocol.PrincipalAgent {
		return nil
	}
	mode, err := domain.EffectiveAgentMode(cat, spacePath)
	if err != nil {
		return overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	if mode == domain.AgentModeReadOnly {
		return overlayErr(http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent mode is READ_ONLY")
	}
	return nil
}

func overlayIsCreator(principal protocol.CallerPrincipal, meta domain.OverlayMeta) bool {
	return principal == meta.AuthorPrincipal
}

func (s *OverlayService) getOverlayMeta(ctx context.Context, overlayID string) (domain.OverlayMeta, *overlayError) {
	if err := s.requireStore(); err != nil {
		return domain.OverlayMeta{}, err
	}
	meta, err := s.store.GetOverlay(ctx, overlayID)
	if errors.Is(err, collab.ErrNotFound) || errors.Is(err, domain.ErrInvalidOverlayID) {
		return domain.OverlayMeta{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	}
	if err != nil {
		return domain.OverlayMeta{}, overlayStoreFailure(err)
	}
	return meta, nil
}

func (s *OverlayService) loadOverlay(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	scope collab.DelegationScope,
	requireWrite bool,
) (overlayAccess, *overlayError) {
	meta, oerr := s.getOverlayMeta(ctx, overlayID)
	if oerr != nil {
		return overlayAccess{}, oerr
	}
	if derr := authorizeOverlayDelegation(authCtx, meta.SpacePath, scope); derr != nil {
		return overlayAccess{}, derr
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return overlayAccess{}, cerr
	}
	perm, err := domain.EffectivePermissions(cat, principal, meta.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return overlayAccess{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	}
	if requireWrite {
		if aerr := rejectReadOnlyAgent(cat, principal, meta.SpacePath); aerr != nil {
			return overlayAccess{}, aerr
		}
		if !perm.Has(domain.PermWrite) && !perm.Has(domain.PermGovern) {
			return overlayAccess{}, overlayErr(http.StatusForbidden, ErrCodeForbidden, "write permission required")
		}
		if meta.Status == domain.OverlayApplied || meta.Status == domain.OverlayDiscarded {
			return overlayAccess{}, overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
		}
	}
	return overlayAccess{meta: meta, catalog: cat, perm: perm}, nil
}

func (s *OverlayService) loadOverlayForDescription(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) (overlayAccess, *overlayError) {
	meta, oerr := s.getOverlayMeta(ctx, overlayID)
	if oerr != nil {
		return overlayAccess{}, oerr
	}
	if derr := authorizeOverlayDelegation(authCtx, meta.SpacePath, collab.DelegationScopeDraftWrite); derr != nil {
		return overlayAccess{}, derr
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return overlayAccess{}, cerr
	}
	perm, err := domain.EffectivePermissions(cat, principal, meta.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return overlayAccess{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	}
	if aerr := rejectReadOnlyAgent(cat, principal, meta.SpacePath); aerr != nil {
		return overlayAccess{}, aerr
	}
	allowed := false
	if authCtx.Delegation != nil && principal.Kind == protocol.PrincipalAgent {
		allowed = perm.Has(domain.PermWrite) && overlayDelegatedDescriptionOwnerAllowed(cat, authCtx.Delegation.OwnerUserID, meta)
	} else {
		allowed = overlayIsCreator(principal, meta) || perm.Has(domain.PermGovern)
	}
	if !allowed {
		return overlayAccess{}, overlayErr(http.StatusForbidden, ErrCodeForbidden, "only overlay author or space governor may edit description")
	}
	if meta.Status == domain.OverlayApplied || meta.Status == domain.OverlayDiscarded {
		return overlayAccess{}, overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
	}
	return overlayAccess{meta: meta, catalog: cat, perm: perm}, nil
}

func overlayDelegatedDescriptionOwnerAllowed(cat domain.CatalogState, ownerUserID string, meta domain.OverlayMeta) bool {
	owner := protocol.CallerPrincipal{Kind: protocol.PrincipalUser, IdentityID: ownerUserID}
	if overlayIsCreator(owner, meta) || meta.AuthorPrincipal.OnBehalfOfUser == owner.IdentityID {
		return true
	}
	perm, err := domain.EffectivePermissions(cat, owner, meta.SpacePath)
	return err == nil && perm.Has(domain.PermGovern)
}

func (s *OverlayService) detailFor(ctx context.Context, meta domain.OverlayMeta) (OverlayDetail, *overlayError) {
	revisions, err := s.store.ListOverlayRevisions(ctx, meta.OverlayID)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	working, err := s.store.GetWorkingOps(ctx, meta.OverlayID)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	items, err := s.store.LoadOverlayMaterializedItems(ctx, meta.OverlayID, 0, len(working) > 0)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	return OverlayDetail{
		OverlayMeta:       meta,
		RevisionCount:     len(revisions),
		HasWorkingChanges: len(working) > 0,
		WorkingItemCount:  len(working),
		ItemCount:         len(items),
	}, nil
}

func newOverlayID() (string, error) {
	buf := make([]byte, overlayIDRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("server: generate overlay id: %w", err)
	}
	return "ov_" + hex.EncodeToString(buf), nil
}

func (s *OverlayService) CreateOverlay(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	req overlayCreateRequest,
) (OverlayDetail, bool, *overlayError) {
	if err := s.requireStore(); err != nil {
		return OverlayDetail{}, false, err
	}
	norm, err := domain.NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return OverlayDetail{}, false, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid space path")
	}
	if err := domain.ValidateOverlayIdempotencyKey(req.IdempotencyKey); err != nil {
		return OverlayDetail{}, false, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid idempotency key")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return OverlayDetail{}, false, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "title is required")
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return OverlayDetail{}, false, cerr
	}
	node, exists := cat.Spaces[norm]
	if !exists {
		return OverlayDetail{}, false, overlayErr(http.StatusNotFound, ErrCodeSpaceNotFound, "space not found")
	}
	if node.Archived {
		return OverlayDetail{}, false, overlayErr(http.StatusConflict, ErrCodeSpaceArchived, "space is archived")
	}
	if derr := authorizeOverlayDelegation(authCtx, norm, collab.DelegationScopeDraftWrite); derr != nil {
		return OverlayDetail{}, false, derr
	}
	if aerr := rejectReadOnlyAgent(cat, principal, norm); aerr != nil {
		return OverlayDetail{}, false, aerr
	}
	decision, err := domain.EvaluateV2WriteGate(cat, principal, norm)
	if err != nil {
		return OverlayDetail{}, false, overlayStoreFailure(err)
	}
	if decision.Outcome == domain.WriteGateReject {
		if decision.AgentMode == domain.AgentModeReadOnly {
			return OverlayDetail{}, false, overlayErr(http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent mode is READ_ONLY")
		}
		return OverlayDetail{}, false, overlayErr(http.StatusForbidden, ErrCodeForbidden, "write permission required")
	}
	baseRevID := uint64(0)
	if state, stateErr := s.client.rawState(ctx, norm); stateErr == nil && state != nil && state.NextRevID > 0 {
		baseRevID = state.NextRevID - 1
	}
	overlayID, err := newOverlayID()
	if err != nil {
		return OverlayDetail{}, false, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	meta, created, err := s.store.CreateOverlay(ctx, domain.OverlayMeta{
		OverlayID:           overlayID,
		IdempotencyKey:      req.IdempotencyKey,
		SpacePath:           norm,
		Title:               title,
		DescriptionMarkdown: req.DescriptionMarkdown,
		AuthorPrincipal:     principal,
		BaseRevID:           baseRevID,
		UpdatedBy:           principal.IdentityID,
	})
	if err != nil {
		return OverlayDetail{}, false, overlayStoreFailure(err)
	}
	if !created {
		detail, derr := s.detailFor(ctx, meta)
		if derr != nil {
			return OverlayDetail{}, false, derr
		}
		return detail, false, nil
	}
	return OverlayDetail{OverlayMeta: meta}, created, nil
}

func (s *OverlayService) ListOverlays(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	spaceFilter string,
	statusFilter []domain.OverlayStatus,
) ([]OverlayDetail, *overlayError) {
	if err := s.requireStore(); err != nil {
		return nil, err
	}
	if authCtx.Delegation != nil {
		if authCtx.Delegation.DraftID != "" {
			return nil, overlayErr(http.StatusForbidden, ErrCodeDelegationDraftPinned, "draft-pinned delegation cannot access overlays")
		}
		if !authCtx.Delegation.HasScope(collab.DelegationScopeDraftRead) {
			return nil, overlayErr(http.StatusForbidden, ErrCodeDelegationScopeDenied, "delegation scope does not permit overlay reads")
		}
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return nil, cerr
	}
	spaces := make([]string, 0, len(cat.Spaces))
	if strings.TrimSpace(spaceFilter) != "" {
		norm, err := domain.NormalizeSpacePath(spaceFilter)
		if err != nil {
			return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid space path")
		}
		if _, exists := cat.Spaces[norm]; exists {
			spaces = append(spaces, norm)
		}
	} else {
		for path := range cat.Spaces {
			spaces = append(spaces, path)
		}
	}
	details := make([]OverlayDetail, 0)
	for _, spacePath := range spaces {
		perm, err := domain.EffectivePermissions(cat, principal, spacePath)
		if err != nil || !perm.Has(domain.PermRead) {
			continue
		}
		if authCtx.Delegation != nil && !authCtx.Delegation.CoversReadSpace(spacePath) {
			continue
		}
		metas, err := s.store.ListOverlays(ctx, spacePath, statusFilter)
		if err != nil {
			return nil, overlayStoreFailure(err)
		}
		for _, meta := range metas {
			detail, derr := s.detailFor(ctx, meta)
			if derr != nil {
				return nil, derr
			}
			details = append(details, detail)
		}
	}
	return details, nil
}

func (s *OverlayService) GetOverlay(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) (OverlayDetail, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false)
	if oerr != nil {
		return OverlayDetail{}, oerr
	}
	return s.detailFor(ctx, access.meta)
}

func (s *OverlayService) UpdateDescription(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedVersion uint64,
	markdown string,
) (OverlayDetail, *overlayError) {
	_, oerr := s.loadOverlayForDescription(ctx, authCtx, principal, overlayID)
	if oerr != nil {
		return OverlayDetail{}, oerr
	}
	updated, err := s.store.UpdateOverlayDescription(ctx, overlayID, expectedVersion, markdown, principal.IdentityID)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	return s.detailFor(ctx, updated)
}

func (s *OverlayService) SubmitReview(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
) (OverlayDetail, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true)
	if oerr != nil {
		return OverlayDetail{}, oerr
	}
	if err := domain.ValidateOverlaySubmitReview(access.meta); err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	updated, err := s.store.TransitionOverlayStatus(
		ctx, overlayID, expectedRev,
		[]domain.OverlayStatus{domain.OverlayDraft},
		domain.OverlayPendingReview, 0,
	)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	return s.detailFor(ctx, updated)
}

func (s *OverlayService) Discard(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) (OverlayDetail, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, false)
	if oerr != nil {
		return OverlayDetail{}, oerr
	}
	if access.meta.Status == domain.OverlayApplied || access.meta.Status == domain.OverlayDiscarded {
		return OverlayDetail{}, overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
	}
	if aerr := rejectReadOnlyAgent(access.catalog, principal, access.meta.SpacePath); aerr != nil {
		return OverlayDetail{}, aerr
	}
	if !overlayIsCreator(principal, access.meta) && !access.perm.Has(domain.PermGovern) {
		return OverlayDetail{}, overlayErr(http.StatusForbidden, ErrCodeForbidden, "only overlay author or space governor may discard")
	}
	updated, err := s.store.TransitionOverlayStatus(
		ctx, overlayID, 0,
		[]domain.OverlayStatus{domain.OverlayDraft, domain.OverlayPendingReview},
		domain.OverlayDiscarded, 0,
	)
	if err != nil {
		return OverlayDetail{}, overlayStoreFailure(err)
	}
	return s.detailFor(ctx, updated)
}

func (s *OverlayService) ListRevisions(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) ([]domain.OverlayRevision, *overlayError) {
	if _, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false); oerr != nil {
		return nil, oerr
	}
	revisions, err := s.store.ListOverlayRevisions(ctx, overlayID)
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	if revisions == nil {
		revisions = []domain.OverlayRevision{}
	}
	return revisions, nil
}

func (s *OverlayService) DiffRevisions(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	fromRev, toRev uint64,
) (domain.OverlayItemDiff, *overlayError) {
	if _, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false); oerr != nil {
		return domain.OverlayItemDiff{}, oerr
	}
	diff, err := s.store.DiffOverlayRevisions(ctx, overlayID, fromRev, toRev)
	if err != nil {
		return domain.OverlayItemDiff{}, overlayStoreFailure(err)
	}
	return diff, nil
}

func (s *OverlayService) overlayCommentTarget(meta domain.OverlayMeta) collab.CommentTarget {
	return collab.CommentTarget{Kind: collab.CommentTargetOverlay, ID: meta.OverlayID, SpacePath: meta.SpacePath}
}

func (s *OverlayService) ListComments(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) ([]collab.ReviewComment, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftRead, false)
	if oerr != nil {
		return nil, oerr
	}
	if s.comments == nil {
		return nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	comments, err := s.comments.ListReviewComments(ctx, s.overlayCommentTarget(access.meta))
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	if comments == nil {
		comments = []collab.ReviewComment{}
	}
	return comments, nil
}

func (s *OverlayService) AddComment(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID, body, parentID, anchorRef string,
) (collab.ReviewComment, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, false)
	if oerr != nil {
		return collab.ReviewComment{}, oerr
	}
	if access.meta.Status == domain.OverlayApplied || access.meta.Status == domain.OverlayDiscarded {
		return collab.ReviewComment{}, overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
	}
	if aerr := rejectReadOnlyAgent(access.catalog, principal, access.meta.SpacePath); aerr != nil {
		return collab.ReviewComment{}, aerr
	}
	if s.comments == nil {
		return collab.ReviewComment{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	if strings.TrimSpace(body) == "" {
		return collab.ReviewComment{}, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "body must not be blank")
	}
	target := s.overlayCommentTarget(access.meta)
	created, err := s.comments.CreateReviewComment(ctx, collab.ReviewComment{
		SpacePath:       target.SpacePath,
		TargetKind:      target.Kind,
		TargetID:        target.ID,
		ParentCommentID: parentID,
		AnchorRef:       anchorRef,
		Body:            body,
		AuthorPrincipal: principal,
	})
	if errors.Is(err, collab.ErrNotFound) {
		return collab.ReviewComment{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "parent comment not found")
	}
	if err != nil {
		return collab.ReviewComment{}, overlayStoreFailure(err)
	}
	return created, nil
}

func (s *OverlayService) ResolveComment(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID, commentID string,
	resolved bool,
) (collab.ReviewComment, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, false)
	if oerr != nil {
		return collab.ReviewComment{}, oerr
	}
	if access.meta.Status == domain.OverlayApplied || access.meta.Status == domain.OverlayDiscarded {
		return collab.ReviewComment{}, overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
	}
	if aerr := rejectReadOnlyAgent(access.catalog, principal, access.meta.SpacePath); aerr != nil {
		return collab.ReviewComment{}, aerr
	}
	if s.comments == nil {
		return collab.ReviewComment{}, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	updated, err := s.comments.SetReviewCommentResolved(ctx, s.overlayCommentTarget(access.meta), commentID, resolved, principal)
	if errors.Is(err, collab.ErrNotFound) {
		return collab.ReviewComment{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "comment not found")
	}
	if err != nil {
		return collab.ReviewComment{}, overlayStoreFailure(err)
	}
	return updated, nil
}

func overlayStoreFailure(err error) *overlayError {
	switch {
	case errors.Is(err, collab.ErrNotFound):
		return overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	case errors.Is(err, domain.ErrOverlayTerminal):
		return overlayErr(http.StatusConflict, ErrCodeOverlayTerminal, "overlay is in a terminal state")
	case errors.Is(err, domain.ErrStaleOverlayRevision):
		return overlayErr(http.StatusConflict, ErrCodeStaleOverlayRevision, "stale overlay revision")
	case errors.Is(err, collab.ErrIdempotencyConflict):
		return overlayErr(http.StatusConflict, ErrCodeIdempotencyConflict, "idempotency key reused with different payload")
	case errors.Is(err, domain.ErrOverlayReviewRequired):
		return overlayErr(http.StatusForbidden, ErrCodeOverlayReviewRequired, "overlay requires review")
	case errors.Is(err, domain.ErrSpaceArchived):
		return overlayErr(http.StatusConflict, ErrCodeSpaceArchived, "space is archived")
	case errors.Is(err, domain.ErrOverlayEmpty):
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay has no changes")
	case errors.Is(err, domain.ErrInvalidInput), errors.Is(err, domain.ErrInvalidOverlayID):
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", err.Error())
	default:
		return overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
}
