package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	ErrCodeOverlayHasUncommittedWorking  = "OVERLAY_HAS_UNCOMMITTED_WORKING"
	ErrCodePrincipleCardApplyUnsupported = "PRINCIPLE_CARD_APPLY_UNSUPPORTED"
	ErrCodeOverlayConflict               = "OVERLAY_CONFLICT"
	overlayApplyReceiptPrefix            = "erya-overlay-apply:"
)

type overlayApplyReq struct {
	ExpectedOverlayRev uint64 `json:"expected_overlay_rev"`
	OperationID        string `json:"operation_id"`
	ApplySummary       string `json:"apply_summary"`
}

type overlayApplyResp struct {
	OverlayID         string                       `json:"overlay_id"`
	Status            domain.OverlayStatus         `json:"status"`
	AppliedRevisionID uint64                       `json:"applied_revision_id"`
	SoftDrift         bool                         `json:"soft_drift"`
	BaseRevBefore     uint64                       `json:"base_rev_before"`
	BaseRevAfter      uint64                       `json:"base_rev_after"`
	OperationID       string                       `json:"operation_id"`
	SagaPhase         collab.OverlayApplySagaPhase `json:"saga_phase"`
}

func overlaySpaceCurrentRev(state *domain.SpaceState) uint64 {
	if state == nil || state.NextRevID == 0 {
		return 0
	}
	return state.NextRevID - 1
}

func (s *OverlayService) overlayReadWikiStore() collab.Store {
	if s == nil {
		return nil
	}
	if store := overlayReadOnlyWikiStore(s.client); store != nil {
		return store
	}
	if store, ok := s.store.(collab.Store); ok {
		return store
	}
	return nil
}

func (s *OverlayService) overlayWriteWikiStore() collab.Store {
	if s == nil {
		return nil
	}
	if store := wikiStoreForClient(s.client); store != nil {
		return store
	}
	if store, ok := s.store.(collab.Store); ok {
		return store
	}
	return nil
}

func (s *OverlayService) overlayCurrentWikiVersions(
	ctx context.Context,
	docs []domain.OverlayWikiDoc,
) (map[string]uint64, *overlayError) {
	versions := make(map[string]uint64, len(docs))
	store := s.overlayReadWikiStore()
	if store == nil {
		return versions, nil
	}
	for _, doc := range docs {
		current, err := store.GetWikiDocument(ctx, doc.EntityID, 0)
		if errors.Is(err, collab.ErrNotFound) {
			versions[doc.EntityID] = 0
			continue
		}
		if err != nil {
			return nil, overlayStoreFailure(err)
		}
		versions[doc.EntityID] = current.Version
	}
	return versions, nil
}

func overlayApplyGateError(err error) *overlayError {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrAgentModeReadOnly) {
		return overlayErr(http.StatusForbidden, ErrCodeAgentModeReadOnly, "agent mode is READ_ONLY")
	}
	if errors.Is(err, domain.ErrPermissionDenied) {
		return overlayErr(http.StatusForbidden, ErrCodeForbidden, "write permission required")
	}
	return overlayStoreFailure(err)
}

func overlayApplySagaError(err error) *overlayError {
	if err == nil {
		return nil
	}
	if errors.Is(err, collab.ErrIdempotencyConflict) {
		return overlayErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "overlay apply operation conflicts with an active saga")
	}
	return overlayStoreFailure(err)
}

func overlayApplySummary(overlayID string, expectedRev uint64, summary string) string {
	if trimmed := strings.TrimSpace(summary); trimmed != "" {
		return trimmed
	}
	return fmt.Sprintf("apply overlay %s rev %d", overlayID, expectedRev)
}

func overlayApplyReceipt(overlayID string, overlayRev uint64) string {
	return fmt.Sprintf("[%s%s:v%d]", overlayApplyReceiptPrefix, overlayID, overlayRev)
}

func overlayApplyMutationSummary(summary, receipt string) string {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" {
		return receipt
	}
	if strings.Contains(trimmed, receipt) {
		return trimmed
	}
	return trimmed + " " + receipt
}

func overlayApplyReceiptRevisionID(state *domain.SpaceState, receipt string) (uint64, bool) {
	if state == nil || receipt == "" {
		return 0, false
	}
	for _, rev := range state.Revisions {
		if rev.RevID != 0 && strings.Contains(rev.Summary, receipt) {
			return rev.RevID, true
		}
	}
	return 0, false
}

func overlayItemsContainPrincipleCard(items map[string]domain.OverlayItem) bool {
	for _, item := range items {
		if item.Kind == domain.ItemPrincipleCard {
			return true
		}
	}
	return false
}

func overlayApplyResponse(meta domain.OverlayMeta, saga collab.OverlayApplySaga) overlayApplyResp {
	baseRevAfter := saga.BaseRevBefore
	if saga.AppliedRevisionID > baseRevAfter {
		baseRevAfter = saga.AppliedRevisionID
	}
	return overlayApplyResp{
		OverlayID:         meta.OverlayID,
		Status:            meta.Status,
		AppliedRevisionID: saga.AppliedRevisionID,
		SoftDrift:         saga.SoftDrift,
		BaseRevBefore:     saga.BaseRevBefore,
		BaseRevAfter:      baseRevAfter,
		OperationID:       saga.OperationID,
		SagaPhase:         saga.Phase,
	}
}

func (s *OverlayService) loadOverlayApplyItems(
	ctx context.Context,
	overlayID string,
	rev uint64,
) (map[string]domain.OverlayItem, *overlayError) {
	items, err := s.store.LoadOverlayMaterializedItems(ctx, overlayID, rev, false)
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	if items == nil {
		items = map[string]domain.OverlayItem{}
	}
	return items, nil
}

func (s *OverlayService) applyRegisterEntities(
	ctx context.Context,
	cat domain.CatalogState,
	plan domain.OverlayApplyPlan,
) error {
	for _, entity := range plan.Entities {
		if existing, ok := cat.EntityRegistry[entity.EntityID]; ok &&
			existing.EffectiveObjectKind() == entity.EffectiveObjectKind() {
			continue
		}
		req := catalog.RegisterEntityReq{
			EntityID:        entity.EntityID,
			OwnerSpacePath:  entity.OwnerSpacePath,
			Visibility:      entity.Visibility,
			AutoAcceptLinks: entity.AutoAcceptLinks,
			ObjectKind:      entity.ObjectKind,
		}
		if _, err := s.client.RegisterEntity(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

func (s *OverlayService) applySpaceMutation(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	plan domain.OverlayApplyPlan,
	summary string,
	receipt string,
	baseSpace *domain.SpaceState,
) (uint64, error) {
	if plan.Mutation.IsEmpty() {
		return 0, nil
	}
	ontos, oerr := overlayCollectEffectiveOntology(
		ctx, s.client, access, principal, access.meta.SpacePath, baseSpace,
	)
	if oerr != nil {
		return 0, errors.New(oerr.Message)
	}
	resp, err := s.client.ApplySpaceMutation(ctx, access.meta.SpacePath, space.ApplyMutationReq{
		SpacePath:          access.meta.SpacePath,
		Catalog:            access.catalog,
		AncestorOntologies: ontos,
		Principal:          principal,
		Summary:            overlayApplyMutationSummary(summary, receipt),
		Mutation:           plan.Mutation,
	})
	if err != nil {
		return 0, err
	}
	if resp == nil || !resp.Accepted {
		if resp != nil && resp.ErrorCode != "" {
			return 0, fmt.Errorf("apply mutation rejected: %s", resp.ErrorCode)
		}
		return 0, errors.New("apply mutation rejected")
	}
	if resp.Result.Outcome != domain.OutcomeCommitted {
		return 0, fmt.Errorf("apply mutation outcome %s", resp.Result.Outcome)
	}
	revID := uint64(0)
	if resp.Result.Revision != nil {
		revID = resp.Result.Revision.RevID
	}
	if revID != 0 {
		return revID, nil
	}
	state, stateErr := s.client.rawState(ctx, access.meta.SpacePath)
	if stateErr != nil {
		return 0, stateErr
	}
	if confirmedRev, ok := overlayApplyReceiptRevisionID(state, receipt); ok {
		return confirmedRev, nil
	}
	return 0, errors.New("apply mutation committed without verifiable overlay receipt")
}

func (s *OverlayService) applyWikiDoc(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	store collab.Store,
	item domain.OverlayWikiDoc,
) error {
	expectedContent := item.ContentMarkdown
	summary := item.Summary
	if item.Deleted {
		expectedContent = ""
		summary = "deleted via overlay"
	}
	if strings.TrimSpace(summary) == "" {
		summary = "updated via overlay"
	}
	current, err := store.GetWikiDocument(ctx, item.EntityID, 0)
	if err == nil && current.Version == item.BaseVersion+1 && current.ContentMarkdown == expectedContent {
		return nil
	}
	if err != nil && !errors.Is(err, collab.ErrNotFound) {
		return err
	}
	doc := collab.WikiDocument{
		EntityID:        item.EntityID,
		ContentMarkdown: expectedContent,
		AuthorPrincipal: principal,
		Summary:         summary,
	}
	if _, err := store.PutWikiDocument(ctx, item.BaseVersion, doc); err != nil {
		if errors.Is(err, collab.ErrStaleWikiVersion) {
			current, getErr := store.GetWikiDocument(ctx, item.EntityID, 0)
			if getErr == nil && current.Version == item.BaseVersion+1 && current.ContentMarkdown == expectedContent {
				return nil
			}
		}
		return err
	}
	return nil
}

func overlayPeerLinkProposeMatches(existing domain.PeerLink, req domain.ProposePeerLinkReq) bool {
	if existing.LinkID != req.LinkID {
		return false
	}
	if existing.SourceEntityID != req.SourceEntityID || existing.TargetEntityID != req.TargetEntityID {
		return false
	}
	if existing.Predicate != req.Predicate {
		return false
	}
	switch existing.Status {
	case domain.PeerLinkActive, domain.PeerLinkPendingSource, domain.PeerLinkPendingTarget:
		return true
	default:
		return false
	}
}

func (s *OverlayService) applyPeerLinks(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	spacePath string,
	plan domain.OverlayApplyPlan,
) error {
	for _, revoke := range plan.PeerLinkRevokes {
		snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
		if err != nil {
			return err
		}
		linkSpace := spacePath
		if link, exists := snap.Catalog.PeerLinks[revoke.LinkID]; exists {
			if link.Status == domain.PeerLinkRevoked {
				continue
			}
			if link.SourceSpacePath != "" {
				linkSpace = link.SourceSpacePath
			}
		}
		req := revoke
		resp, err := s.client.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind:              catalog.CmdRevokePeerLink,
			Actor:             principal,
			SpacePath:         linkSpace,
			RevokePeerLinkReq: &req,
		})
		if err != nil {
			return err
		}
		if resp == nil || !resp.Accepted {
			return errors.New("revoke peer link rejected")
		}
	}
	for _, propose := range plan.PeerLinkProposes {
		snap, err := s.client.GetCatalogSnapshot(ctx, catalog.GetCatalogReq{Caller: &principal})
		if err != nil {
			return err
		}
		if existing, exists := snap.Catalog.PeerLinks[propose.LinkID]; exists &&
			overlayPeerLinkProposeMatches(existing, propose) {
			continue
		}
		req := propose
		resp, err := s.client.ApplyCatalogCommand(ctx, catalog.CatalogCommandReq{
			Kind:               catalog.CmdProposePeerLink,
			Actor:              principal,
			SpacePath:          propose.SourceSpacePath,
			ProposePeerLinkReq: &req,
		})
		if err != nil {
			return err
		}
		if resp == nil || !resp.Accepted {
			return errors.New("propose peer link rejected")
		}
	}
	return nil
}

func (s *OverlayService) applyWikiAndLinks(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	spacePath string,
	plan domain.OverlayApplyPlan,
) error {
	store := s.overlayWriteWikiStore()
	if len(plan.WikiDocs) > 0 && store == nil {
		return errors.New("wiki store unavailable")
	}
	for _, doc := range plan.WikiDocs {
		if err := s.applyWikiDoc(ctx, principal, store, doc); err != nil {
			return err
		}
	}
	return s.applyPeerLinks(ctx, principal, spacePath, plan)
}

func (s *OverlayService) failOverlayApplySaga(
	ctx context.Context,
	saga collab.OverlayApplySaga,
	cause error,
) {
	if saga.AppliedRevisionID != 0 || saga.Phase == collab.OverlaySagaSpaceMutated ||
		saga.Phase == collab.OverlaySagaWikiAndLinksApplied || saga.Phase == collab.OverlaySagaCompleted {
		saga.LastError = cause.Error()
		saga.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
		_ = s.store.UpsertOverlayApplySaga(ctx, saga)
		return
	}
	saga.Phase = collab.OverlaySagaFailed
	saga.LastError = cause.Error()
	saga.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	_ = s.store.UpsertOverlayApplySaga(ctx, saga)
}

func (s *OverlayService) overlayApplyNow() string {
	return s.now().UTC().Format(time.RFC3339Nano)
}

type overlayApplyAuth struct {
	meta        domain.OverlayMeta
	catalog     domain.CatalogState
	perm        domain.PermissionMask
	operationID string
}

func (s *OverlayService) authorizeOverlayApply(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
	operationID string,
) (overlayApplyAuth, *overlayError) {
	if err := s.requireStore(); err != nil {
		return overlayApplyAuth{}, err
	}
	meta, oerr := s.getOverlayMeta(ctx, overlayID)
	if oerr != nil {
		return overlayApplyAuth{}, oerr
	}
	if authCtx.Delegation != nil {
		if derr := authorizeOverlayDelegation(authCtx, meta.SpacePath, collab.DelegationScopeWikiPublish); derr != nil {
			return overlayApplyAuth{}, derr
		}
	}
	cat, cerr := s.catalogFor(ctx, principal)
	if cerr != nil {
		return overlayApplyAuth{}, cerr
	}
	perm, err := domain.EffectivePermissions(cat, principal, meta.SpacePath)
	if err != nil || !perm.Has(domain.PermRead) {
		return overlayApplyAuth{}, overlayErr(http.StatusNotFound, "NOT_FOUND", "overlay not found")
	}
	if strings.TrimSpace(operationID) == "" {
		operationID = fmt.Sprintf("overlay-apply:%s:v%d", overlayID, expectedRev)
	}
	return overlayApplyAuth{meta: meta, catalog: cat, perm: perm, operationID: operationID}, nil
}

func (s *OverlayService) prepareOverlayApplySaga(
	ctx context.Context,
	meta domain.OverlayMeta,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
	operationID string,
) (collab.OverlayApplySaga, domain.OverlayApplyPlan, *domain.SpaceState, *overlayError) {
	saga, err := s.store.GetOverlayApplySaga(ctx, overlayID)
	if errors.Is(err, collab.ErrNotFound) {
		return s.startOverlayApplySaga(ctx, meta, cat, principal, overlayID, expectedRev, operationID)
	}
	if err != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayStoreFailure(err)
	}
	if saga.OverlayRev != expectedRev || saga.Phase == collab.OverlaySagaFailed {
		return s.startOverlayApplySaga(ctx, meta, cat, principal, overlayID, expectedRev, operationID)
	}
	if saga.Phase == collab.OverlaySagaCompleted {
		return saga, domain.OverlayApplyPlan{}, nil, nil
	}
	items, ierr := s.loadOverlayApplyItems(ctx, meta.OverlayID, expectedRev)
	if ierr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, ierr
	}
	if oerr := authorizeOverlayApplyRecovery(cat, meta, principal, saga, expectedRev, len(items)); oerr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, oerr
	}
	return s.resumeOverlayApplySaga(ctx, meta, cat, saga, items)
}

func authorizeOverlayApplyRecovery(
	cat domain.CatalogState,
	meta domain.OverlayMeta,
	principal protocol.CallerPrincipal,
	saga collab.OverlayApplySaga,
	expectedRev uint64,
	itemCount int,
) *overlayError {
	gateItemCount := itemCount
	if gateItemCount == 0 {
		gateItemCount = 1
	}
	err := domain.EvaluateOverlayApplyGate(cat, meta, principal, expectedRev, gateItemCount)
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrOverlayTerminal) && overlayApplySagaAlreadyApplied(meta, saga) {
		return overlayApplyRecoveryWriteGate(cat, meta, principal)
	}
	return overlayApplyGateError(err)
}

func overlayApplySagaAlreadyApplied(meta domain.OverlayMeta, saga collab.OverlayApplySaga) bool {
	return meta.Status == domain.OverlayApplied &&
		saga.Phase == collab.OverlaySagaWikiAndLinksApplied &&
		meta.CurrentRev == saga.OverlayRev &&
		meta.AppliedRevisionID == saga.AppliedRevisionID
}

func overlayApplyRecoveryWriteGate(
	cat domain.CatalogState,
	meta domain.OverlayMeta,
	principal protocol.CallerPrincipal,
) *overlayError {
	spacePath, err := domain.NormalizeSpacePath(meta.SpacePath)
	if err != nil {
		return overlayStoreFailure(err)
	}
	node, ok := cat.Spaces[spacePath]
	if !ok {
		return overlayStoreFailure(fmt.Errorf("%w: space %q", domain.ErrSpaceNotFound, spacePath))
	}
	if node.Archived {
		return overlayStoreFailure(fmt.Errorf("%w: space %q", domain.ErrSpaceArchived, spacePath))
	}
	decision, err := domain.EvaluateV2WriteGate(cat, principal, spacePath)
	if err != nil {
		return overlayApplyGateError(err)
	}
	switch decision.Outcome {
	case domain.WriteGateDirect:
		return nil
	case domain.WriteGatePending:
		return overlayApplyGateError(fmt.Errorf("%w: space %q", domain.ErrOverlayReviewRequired, spacePath))
	case domain.WriteGateReject:
		if decision.AgentMode == domain.AgentModeReadOnly {
			return overlayApplyGateError(domain.ErrAgentModeReadOnly)
		}
		return overlayApplyGateError(domain.ErrPermissionDenied)
	default:
		return overlayApplyGateError(domain.ErrPermissionDenied)
	}
}

func (s *OverlayService) startOverlayApplySaga(
	ctx context.Context,
	meta domain.OverlayMeta,
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
	operationID string,
) (collab.OverlayApplySaga, domain.OverlayApplyPlan, *domain.SpaceState, *overlayError) {
	workingOps, err := s.store.GetWorkingOps(ctx, overlayID)
	if err != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayStoreFailure(err)
	}
	if len(workingOps) > 0 {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayErr(
			http.StatusConflict, ErrCodeOverlayHasUncommittedWorking,
			"overlay has uncommitted working changes",
		)
	}
	items, ierr := s.loadOverlayApplyItems(ctx, overlayID, expectedRev)
	if ierr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, ierr
	}
	gateItemCount := len(items)
	if gateItemCount == 0 {
		gateItemCount = 1
	}
	if gerr := domain.EvaluateOverlayApplyGate(cat, meta, principal, expectedRev, gateItemCount); gerr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayApplyGateError(gerr)
	}
	if overlayItemsContainPrincipleCard(items) {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayErr(
			http.StatusUnprocessableEntity, ErrCodePrincipleCardApplyUnsupported,
			"principle cards cannot be applied yet",
		)
	}
	state, serr := s.client.rawState(ctx, meta.SpacePath)
	if serr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	plan, softDrift, oerr := s.buildOverlayApplyPlan(ctx, meta, cat, items, state)
	if oerr != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, oerr
	}
	now := s.overlayApplyNow()
	saga := collab.OverlayApplySaga{
		OverlayID:     overlayID,
		OperationID:   operationID,
		SpacePath:     meta.SpacePath,
		OverlayRev:    expectedRev,
		Phase:         collab.OverlaySagaStarted,
		BaseRevBefore: overlaySpaceCurrentRev(state),
		SoftDrift:     softDrift,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.store.UpsertOverlayApplySaga(ctx, saga); err != nil {
		return collab.OverlayApplySaga{}, domain.OverlayApplyPlan{}, nil, overlayApplySagaError(err)
	}
	return saga, plan, state, nil
}

func (s *OverlayService) buildOverlayApplyPlan(
	ctx context.Context,
	meta domain.OverlayMeta,
	cat domain.CatalogState,
	items map[string]domain.OverlayItem,
	baseSpace *domain.SpaceState,
) (domain.OverlayApplyPlan, bool, *overlayError) {
	var plan domain.OverlayApplyPlan
	if len(items) > 0 {
		var berr error
		plan, berr = domain.BuildOverlayApplyPlan(meta.SpacePath, derefSpaceState(baseSpace), cat, items)
		if berr != nil {
			return domain.OverlayApplyPlan{}, false, overlayStoreFailure(berr)
		}
	}
	if len(plan.PrincipleCards) > 0 {
		return domain.OverlayApplyPlan{}, false, overlayErr(
			http.StatusUnprocessableEntity, ErrCodePrincipleCardApplyUnsupported,
			"principle cards cannot be applied yet",
		)
	}
	wikiVersions, wverr := s.overlayCurrentWikiVersions(ctx, plan.WikiDocs)
	if wverr != nil {
		return domain.OverlayApplyPlan{}, false, wverr
	}
	drift := domain.DetectOverlayConflicts(meta.BaseRevID, derefSpaceState(baseSpace), cat, wikiVersions, items)
	if len(drift.Conflicts) > 0 {
		return domain.OverlayApplyPlan{}, false, &overlayError{
			Status:  http.StatusConflict,
			Code:    ErrCodeOverlayConflict,
			Message: "overlay conflicts with current base",
			Details: map[string]any{"conflicts": drift.Conflicts},
		}
	}
	return plan, drift.SoftDrift, nil
}

func (s *OverlayService) resumeOverlayApplySaga(
	ctx context.Context,
	meta domain.OverlayMeta,
	cat domain.CatalogState,
	saga collab.OverlayApplySaga,
	items map[string]domain.OverlayItem,
) (collab.OverlayApplySaga, domain.OverlayApplyPlan, *domain.SpaceState, *overlayError) {
	state, serr := s.client.rawState(ctx, meta.SpacePath)
	if serr != nil {
		return saga, domain.OverlayApplyPlan{}, nil, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	var plan domain.OverlayApplyPlan
	if len(items) > 0 {
		var berr error
		plan, berr = domain.BuildOverlayApplyPlan(meta.SpacePath, derefSpaceState(state), cat, items)
		if berr != nil {
			return saga, domain.OverlayApplyPlan{}, nil, overlayStoreFailure(berr)
		}
	}
	return saga, plan, state, nil
}

func (s *OverlayService) executeOverlayApplySaga(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	meta domain.OverlayMeta,
	saga collab.OverlayApplySaga,
	plan domain.OverlayApplyPlan,
	baseSpace *domain.SpaceState,
	summary string,
) (domain.OverlayMeta, collab.OverlayApplySaga, *overlayError) {
	var oerr *overlayError
	if saga.Phase == collab.OverlaySagaStarted {
		saga, oerr = s.runOverlaySagaRegisterStep(ctx, access.catalog, saga, plan)
		if oerr != nil {
			return meta, saga, oerr
		}
	}
	if saga.Phase == collab.OverlaySagaEntitiesRegistered {
		saga, oerr = s.runOverlaySagaSpaceStep(ctx, access, principal, saga, plan, baseSpace, summary)
		if oerr != nil {
			return meta, saga, oerr
		}
	}
	if saga.Phase == collab.OverlaySagaSpaceMutated {
		saga, oerr = s.runOverlaySagaWikiStep(ctx, principal, meta.SpacePath, saga, plan)
		if oerr != nil {
			return meta, saga, oerr
		}
	}
	if saga.Phase == collab.OverlaySagaWikiAndLinksApplied {
		meta, saga, oerr = s.runOverlaySagaCompleteStep(ctx, meta, saga)
		if oerr != nil {
			return meta, saga, oerr
		}
	}
	return meta, saga, nil
}

func (s *OverlayService) runOverlaySagaRegisterStep(
	ctx context.Context,
	cat domain.CatalogState,
	saga collab.OverlayApplySaga,
	plan domain.OverlayApplyPlan,
) (collab.OverlayApplySaga, *overlayError) {
	if err := s.applyRegisterEntities(ctx, cat, plan); err != nil {
		s.failOverlayApplySaga(ctx, saga, err)
		return saga, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	saga.Phase = collab.OverlaySagaEntitiesRegistered
	saga.UpdatedAt = s.overlayApplyNow()
	if err := s.store.UpsertOverlayApplySaga(ctx, saga); err != nil {
		return saga, overlayApplySagaError(err)
	}
	return saga, nil
}

func (s *OverlayService) runOverlaySagaSpaceStep(
	ctx context.Context,
	access overlayAccess,
	principal protocol.CallerPrincipal,
	saga collab.OverlayApplySaga,
	plan domain.OverlayApplyPlan,
	baseSpace *domain.SpaceState,
	summary string,
) (collab.OverlayApplySaga, *overlayError) {
	receipt := overlayApplyReceipt(saga.OverlayID, saga.OverlayRev)
	if !plan.Mutation.IsEmpty() {
		if confirmedRev, ok := overlayApplyReceiptRevisionID(baseSpace, receipt); ok {
			return s.persistOverlaySagaSpaceMutated(ctx, saga, confirmedRev, "")
		}
	}
	revID, err := s.applySpaceMutation(ctx, access, principal, plan, summary, receipt, baseSpace)
	if err != nil {
		if !plan.Mutation.IsEmpty() {
			if state, stateErr := s.client.rawState(ctx, access.meta.SpacePath); stateErr == nil {
				if confirmedRev, ok := overlayApplyReceiptRevisionID(state, receipt); ok {
					if _, oerr := s.persistOverlaySagaSpaceMutated(ctx, saga, confirmedRev, err.Error()); oerr != nil {
						return saga, oerr
					}
					return saga, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
				}
			}
		}
		s.failOverlayApplySaga(ctx, saga, err)
		return saga, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	return s.persistOverlaySagaSpaceMutated(ctx, saga, revID, "")
}

func (s *OverlayService) persistOverlaySagaSpaceMutated(
	ctx context.Context,
	saga collab.OverlayApplySaga,
	revID uint64,
	lastError string,
) (collab.OverlayApplySaga, *overlayError) {
	saga.Phase = collab.OverlaySagaSpaceMutated
	saga.AppliedRevisionID = revID
	saga.LastError = lastError
	saga.UpdatedAt = s.overlayApplyNow()
	if err := s.store.UpsertOverlayApplySaga(ctx, saga); err != nil {
		return saga, overlayApplySagaError(err)
	}
	return saga, nil
}

func (s *OverlayService) runOverlaySagaWikiStep(
	ctx context.Context,
	principal protocol.CallerPrincipal,
	spacePath string,
	saga collab.OverlayApplySaga,
	plan domain.OverlayApplyPlan,
) (collab.OverlayApplySaga, *overlayError) {
	if err := s.applyWikiAndLinks(ctx, principal, spacePath, plan); err != nil {
		s.failOverlayApplySaga(ctx, saga, err)
		return saga, overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	saga.Phase = collab.OverlaySagaWikiAndLinksApplied
	saga.LastError = ""
	saga.UpdatedAt = s.overlayApplyNow()
	if err := s.store.UpsertOverlayApplySaga(ctx, saga); err != nil {
		return saga, overlayApplySagaError(err)
	}
	return saga, nil
}

func (s *OverlayService) runOverlaySagaCompleteStep(
	ctx context.Context,
	meta domain.OverlayMeta,
	saga collab.OverlayApplySaga,
) (domain.OverlayMeta, collab.OverlayApplySaga, *overlayError) {
	updated, err := s.store.TransitionOverlayStatus(
		ctx, meta.OverlayID, saga.OverlayRev,
		[]domain.OverlayStatus{domain.OverlayDraft, domain.OverlayPendingReview},
		domain.OverlayApplied, saga.AppliedRevisionID,
	)
	if err != nil {
		if !errors.Is(err, domain.ErrOverlayTerminal) {
			return meta, saga, overlayStoreFailure(err)
		}
		current, getErr := s.store.GetOverlay(ctx, meta.OverlayID)
		if getErr != nil || current.Status != domain.OverlayApplied ||
			current.AppliedRevisionID != saga.AppliedRevisionID {
			return meta, saga, overlayStoreFailure(err)
		}
		updated = current
	}
	meta = updated
	saga.Phase = collab.OverlaySagaCompleted
	saga.LastError = ""
	saga.UpdatedAt = s.overlayApplyNow()
	if err := s.store.UpsertOverlayApplySaga(ctx, saga); err != nil {
		return meta, saga, overlayApplySagaError(err)
	}
	return meta, saga, nil
}

func (s *OverlayService) ApplyOverlay(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
	operationID string,
	applySummary string,
) (overlayApplyResp, *overlayError) {
	auth, oerr := s.authorizeOverlayApply(ctx, authCtx, principal, overlayID, expectedRev, operationID)
	if oerr != nil {
		return overlayApplyResp{}, oerr
	}
	saga, plan, baseSpace, oerr := s.prepareOverlayApplySaga(
		ctx, auth.meta, auth.catalog, principal, overlayID, expectedRev, auth.operationID,
	)
	if oerr != nil {
		return overlayApplyResp{}, oerr
	}
	if saga.Phase == collab.OverlaySagaCompleted {
		return overlayApplyResponse(auth.meta, saga), nil
	}
	access := overlayAccess{meta: auth.meta, catalog: auth.catalog, perm: auth.perm}
	summary := overlayApplySummary(overlayID, expectedRev, applySummary)
	meta, saga, oerr := s.executeOverlayApplySaga(ctx, access, principal, auth.meta, saga, plan, baseSpace, summary)
	if oerr != nil {
		return overlayApplyResp{}, oerr
	}
	return overlayApplyResponse(meta, saga), nil
}

func derefSpaceState(state *domain.SpaceState) domain.SpaceState {
	if state == nil {
		return domain.SpaceState{}
	}
	return *state
}
