package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const maxOverlayBatchItems = 1000

func overlayPredicateArity(terms map[string]domain.TermDef) func(string) (int, bool) {
	return func(predicate string) (int, bool) {
		if predicate == domain.RolePredicate {
			return domain.RoleArity, true
		}
		term, ok := terms[predicate]
		if !ok || term.Kind != domain.TermPredicate {
			return 0, false
		}
		return len(term.Roles), true
	}
}

func validateOverlayOpsForSpace(
	ops []domain.OverlayItemOp,
	spacePath string,
) ([]domain.OverlayItemOp, *overlayError) {
	normalized := make([]domain.OverlayItemOp, 0, len(ops))
	for _, op := range ops {
		switch op.Kind {
		case domain.OverlayUpsert:
			if op.Item == nil {
				return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay upsert has no item")
			}
			cloned, oerr := validateOverlayUpsertItem(*op.Item, spacePath)
			if oerr != nil {
				return nil, oerr
			}
			next := domain.OverlayItemOp{Kind: domain.OverlayUpsert, ItemKey: op.ItemKey, Item: &cloned}
			if next.ItemKey == "" {
				next.ItemKey = cloned.ItemKey()
			}
			if _, err := domain.MaterializeOverlayItems(nil, []domain.OverlayItemOp{next}); err != nil {
				return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid overlay item")
			}
			normalized = append(normalized, next)
		case domain.OverlayDelete:
			if op.ItemKey == "" {
				return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay delete has no item key")
			}
			normalized = append(normalized, op)
		default:
			return nil, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "unknown overlay item operation")
		}
	}
	return normalized, nil
}

func (s *OverlayService) validateOverlayOps(
	ctx context.Context,
	access overlayAccess,
	ops []domain.OverlayItemOp,
	target overlayValidationTarget,
) ([]domain.OverlayItemOp, *overlayError) {
	normalized, oerr := validateOverlayOpsForSpace(ops, access.meta.SpacePath)
	if oerr != nil {
		return nil, oerr
	}
	if !overlayHasWikiDoc(normalized) {
		return normalized, nil
	}
	existing, oerr := s.loadOverlayValidationItems(ctx, access, target)
	if oerr != nil {
		return nil, oerr
	}
	if oerr := s.validateOverlayWikiSyntax(ctx, access, normalized, existing); oerr != nil {
		return nil, oerr
	}
	if oerr := validateOverlayWikiDocEntities(normalized, access.meta.SpacePath, access.catalog, existing); oerr != nil {
		return nil, oerr
	}
	return normalized, nil
}

type overlayValidationTarget struct {
	includeWorking bool
	expectedRev    uint64
}

func overlayHasWikiDoc(ops []domain.OverlayItemOp) bool {
	for _, op := range ops {
		if op.Item != nil && op.Item.Kind == domain.ItemWikiDoc && op.Item.WikiDoc != nil {
			return true
		}
	}
	return false
}

func (s *OverlayService) loadOverlayValidationItems(
	ctx context.Context,
	access overlayAccess,
	target overlayValidationTarget,
) (map[string]domain.OverlayItem, *overlayError) {
	if target.includeWorking {
		items, err := s.store.LoadOverlayMaterializedItems(ctx, access.meta.OverlayID, 0, true)
		if err != nil {
			return nil, overlayStoreFailure(err)
		}
		return items, nil
	}
	meta, err := s.store.GetOverlay(ctx, access.meta.OverlayID)
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	if target.expectedRev != meta.CurrentRev {
		return nil, overlayErr(http.StatusConflict, ErrCodeStaleOverlayRevision, "stale overlay revision")
	}
	if target.expectedRev == 0 {
		return map[string]domain.OverlayItem{}, nil
	}
	items, err := s.store.LoadOverlayMaterializedItems(ctx, access.meta.OverlayID, target.expectedRev, false)
	if err != nil {
		return nil, overlayStoreFailure(err)
	}
	return items, nil
}

func validateOverlayWikiDocEntities(
	ops []domain.OverlayItemOp,
	spacePath string,
	catalog domain.CatalogState,
	existing map[string]domain.OverlayItem,
) *overlayError {
	registered := overlayRegisteredEntities(existing, ops)
	for _, op := range ops {
		if op.Kind != domain.OverlayUpsert || op.Item == nil || op.Item.Kind != domain.ItemWikiDoc || op.Item.WikiDoc == nil {
			continue
		}
		if oerr := validateOverlayWikiDocEntity(op.Item.WikiDoc, spacePath, catalog, registered); oerr != nil {
			return oerr
		}
	}
	return nil
}

func overlayRegisteredEntities(
	existing map[string]domain.OverlayItem,
	ops []domain.OverlayItemOp,
) map[string]bool {
	effective := make(map[string]domain.OverlayItem, len(existing))
	for key, item := range existing {
		effective[key] = item
	}
	for _, op := range ops {
		if op.Kind == domain.OverlayDelete {
			delete(effective, op.ItemKey)
		}
	}
	registered := make(map[string]bool)
	for _, item := range effective {
		if item.Kind == domain.ItemEntityReg && item.EntityReg != nil {
			registered[item.EntityReg.EntityID] = true
		}
	}
	for _, op := range ops {
		if op.Kind == domain.OverlayUpsert && op.Item != nil && op.Item.Kind == domain.ItemEntityReg && op.Item.EntityReg != nil {
			registered[op.Item.EntityReg.EntityID] = true
		}
	}
	return registered
}

func validateOverlayWikiDocEntity(
	doc *domain.OverlayWikiDoc,
	spacePath string,
	catalog domain.CatalogState,
	registered map[string]bool,
) *overlayError {
	if strings.TrimSpace(doc.EntityID) == "" {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay wiki doc entity_id is required")
	}
	if existing, ok := catalog.EntityRegistry[doc.EntityID]; ok {
		if owner, err := domain.NormalizeSpacePath(existing.OwnerSpacePath); err != nil || owner != spacePath {
			return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay wiki doc entity must belong to overlay space")
		}
		if existing.Archived {
			return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay wiki doc entity is archived")
		}
		return nil
	}
	if !registered[doc.EntityID] {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay wiki doc entity is not registered in base catalog or overlay")
	}
	return nil
}

func validateOverlayUpsertItem(item domain.OverlayItem, spacePath string) (domain.OverlayItem, *overlayError) {
	cloned := domain.CloneOverlayItem(item)
	if oerr := validateOverlayItemSpace(&cloned, spacePath); oerr != nil {
		return domain.OverlayItem{}, oerr
	}
	if _, err := domain.MaterializeOverlayItems(nil, []domain.OverlayItemOp{{Kind: domain.OverlayUpsert, Item: &cloned}}); err != nil {
		return domain.OverlayItem{}, overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid overlay item")
	}
	return cloned, nil
}

func validateOverlayItemSpace(item *domain.OverlayItem, spacePath string) *overlayError {
	switch item.Kind {
	case domain.ItemEntityReg:
		return validateOverlayEntityRegSpace(item.EntityReg, spacePath)
	case domain.ItemTermDef:
		return validateOverlayTermDefSpace(item.TermDef, spacePath)
	case domain.ItemRuleDef:
		return validateOverlayRuleDefSpace(item.RuleDef, spacePath)
	case domain.ItemObservation:
		return validateOverlayObservationSpace(item.Observation, spacePath)
	case domain.ItemPeerLinkPropose:
		return validateOverlayPeerLinkSpace(item.PeerLinkPropose, spacePath)
	}
	return nil
}

func validateOverlayEntityRegSpace(reg *domain.EntityMeta, spacePath string) *overlayError {
	if reg == nil {
		return nil
	}
	if reg.OwnerSpacePath == "" {
		reg.OwnerSpacePath = spacePath
	}
	if owner, err := domain.NormalizeSpacePath(reg.OwnerSpacePath); err != nil || owner != spacePath {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay entity must belong to overlay space")
	}
	return nil
}

func validateOverlayTermDefSpace(term *domain.TermDef, spacePath string) *overlayError {
	if term == nil || term.OriginSpace == "" {
		return nil
	}
	if origin, err := domain.NormalizeSpacePath(term.OriginSpace); err != nil || origin != spacePath {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay term must originate in overlay space")
	}
	return nil
}

func validateOverlayRuleDefSpace(rule *domain.RuleDef, spacePath string) *overlayError {
	if rule == nil || rule.OriginSpace == "" {
		return nil
	}
	if origin, err := domain.NormalizeSpacePath(rule.OriginSpace); err != nil || origin != spacePath {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay rule must originate in overlay space")
	}
	return nil
}

func validateOverlayObservationSpace(obs *domain.Observation, spacePath string) *overlayError {
	if obs == nil || obs.SpacePath == "" {
		return nil
	}
	if obsSpace, err := domain.NormalizeSpacePath(obs.SpacePath); err != nil || obsSpace != spacePath {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay observation must belong to overlay space")
	}
	return nil
}

func validateOverlayPeerLinkSpace(proposal *domain.ProposePeerLinkReq, spacePath string) *overlayError {
	if proposal == nil {
		return nil
	}
	if proposal.SourceSpacePath == "" {
		proposal.SourceSpacePath = spacePath
	}
	if source, err := domain.NormalizeSpacePath(proposal.SourceSpacePath); err != nil || source != spacePath {
		return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "overlay peer link proposal must originate in overlay space")
	}
	if proposal.TargetSpacePath != "" {
		if _, err := domain.NormalizeSpacePath(proposal.TargetSpacePath); err != nil {
			return overlayErr(http.StatusBadRequest, "INVALID_INPUT", "invalid overlay peer link target space")
		}
	}
	return nil
}

func (s *OverlayService) validateOverlayWikiSyntax(
	ctx context.Context,
	access overlayAccess,
	ops []domain.OverlayItemOp,
	existing map[string]domain.OverlayItem,
) *overlayError {
	hasWiki := false
	for _, op := range ops {
		if op.Item != nil && op.Item.Kind == domain.ItemWikiDoc && op.Item.WikiDoc != nil &&
			!op.Item.WikiDoc.Deleted && op.Item.WikiDoc.ContentMarkdown != "" {
			hasWiki = true
			break
		}
	}
	if !hasWiki {
		return nil
	}
	effective, werr := wikiCollectEffectiveOntology(ctx, s.client, access.catalog, access.meta.SpacePath)
	if werr != nil {
		return overlayErr(http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
	terms := make(map[string]domain.TermDef, len(effective.Terms))
	for name, term := range effective.Terms {
		terms[name] = term
	}
	for _, item := range existing {
		if item.Kind == domain.ItemTermDef && item.TermDef != nil {
			terms[item.TermDef.Name] = *item.TermDef
		}
	}
	for _, op := range ops {
		if op.Item != nil && op.Item.Kind == domain.ItemTermDef && op.Item.TermDef != nil {
			terms[op.Item.TermDef.Name] = *op.Item.TermDef
		}
	}
	arity := overlayPredicateArity(terms)
	for _, op := range ops {
		if op.Item == nil || op.Item.Kind != domain.ItemWikiDoc || op.Item.WikiDoc == nil ||
			op.Item.WikiDoc.Deleted || op.Item.WikiDoc.ContentMarkdown == "" {
			continue
		}
		_, diags := collab.ParseWikiMarkdown(op.Item.WikiDoc.ContentMarkdown, arity)
		if len(diags) > 0 {
			return &overlayError{
				Status:  http.StatusBadRequest,
				Code:    ErrCodeInvalidWikiSyntax,
				Message: "invalid wiki syntax",
				Details: WikiValidationDetails{Errors: diags},
			}
		}
	}
	return nil
}

func (s *OverlayService) StageWorking(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	ops []domain.OverlayItemOp,
) (int, *overlayError) {
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true)
	if oerr != nil {
		return 0, oerr
	}
	normalized, oerr := s.validateOverlayOps(ctx, access, ops, overlayValidationTarget{includeWorking: true})
	if oerr != nil {
		return 0, oerr
	}
	if err := s.store.StageWorkingOps(ctx, overlayID, normalized, principal.IdentityID); err != nil {
		return 0, overlayStoreFailure(err)
	}
	return len(normalized), nil
}

func (s *OverlayService) ClearWorking(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
) *overlayError {
	if _, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true); oerr != nil {
		return oerr
	}
	if err := s.store.ClearWorkingOps(ctx, overlayID); err != nil {
		return overlayStoreFailure(err)
	}
	return nil
}

func (s *OverlayService) Checkpoint(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev uint64,
	summary string,
) (domain.OverlayRevision, *overlayError) {
	if _, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true); oerr != nil {
		return domain.OverlayRevision{}, oerr
	}
	revision, err := s.store.CommitOverlayRevision(ctx, overlayID, expectedRev, nil, principal, summary, true)
	if err != nil {
		return domain.OverlayRevision{}, overlayStoreFailure(err)
	}
	return revision, nil
}

func (s *OverlayService) BatchImport(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	items []domain.OverlayItem,
	stageOnly bool,
	expectedRev uint64,
	summary string,
) (domain.OverlayRevision, int, *overlayError) {
	if len(items) > maxOverlayBatchItems {
		return domain.OverlayRevision{}, 0, overlayErr(
			http.StatusRequestEntityTooLarge, ErrCodePayloadTooLarge,
			"overlay batch exceeds 1000 items; split the import into smaller batches",
		)
	}
	access, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true)
	if oerr != nil {
		return domain.OverlayRevision{}, 0, oerr
	}
	ops := make([]domain.OverlayItemOp, 0, len(items))
	for _, item := range items {
		cloned := domain.CloneOverlayItem(item)
		ops = append(ops, domain.OverlayItemOp{Kind: domain.OverlayUpsert, Item: &cloned})
	}
	target := overlayValidationTarget{includeWorking: true}
	if !stageOnly {
		target = overlayValidationTarget{includeWorking: false, expectedRev: expectedRev}
	}
	normalized, oerr := s.validateOverlayOps(ctx, access, ops, target)
	if oerr != nil {
		return domain.OverlayRevision{}, 0, oerr
	}
	if stageOnly {
		if err := s.store.StageWorkingOps(ctx, overlayID, normalized, principal.IdentityID); err != nil {
			return domain.OverlayRevision{}, 0, overlayStoreFailure(err)
		}
		return domain.OverlayRevision{}, len(normalized), nil
	}
	revision, err := s.store.CommitOverlayRevision(ctx, overlayID, expectedRev, normalized, principal, summary, false)
	if err != nil {
		return domain.OverlayRevision{}, 0, overlayStoreFailure(err)
	}
	return revision, 0, nil
}

func (s *OverlayService) Rollback(
	ctx context.Context,
	authCtx AuthContext,
	principal protocol.CallerPrincipal,
	overlayID string,
	expectedRev, targetRev uint64,
	summary string,
) (domain.OverlayRevision, *overlayError) {
	if _, oerr := s.loadOverlay(ctx, authCtx, principal, overlayID, collab.DelegationScopeDraftWrite, true); oerr != nil {
		return domain.OverlayRevision{}, oerr
	}
	revision, err := s.store.RollbackOverlayToRev(ctx, overlayID, expectedRev, targetRev, principal, summary)
	if err != nil {
		return domain.OverlayRevision{}, overlayStoreFailure(err)
	}
	return revision, nil
}
