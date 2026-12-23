package domain

import (
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

func archiveSpaceVisible(cat CatalogState, path string) bool {
	node, ok := cat.Spaces[path]
	if !ok || node.Archived {
		return false
	}
	chain := archiveAncestorChain(path)
	for _, ancestor := range chain[:len(chain)-1] {
		if ancestorNode, exists := cat.Spaces[ancestor]; exists && ancestorNode.Archived {
			return false
		}
	}
	return true
}

func archiveAncestorChain(path string) []string {
	chain := make([]string, 0, 4)
	for current := path; ; {
		chain = append(chain, current)
		if current == "/" {
			break
		}
		current = directParentPath(current)
	}
	slices.Reverse(chain)
	return chain
}

// archiveRememberSpace retains a displaced archived space record so path reuse
// never destroys the original archive row, ACL, or batch metadata.
func archiveRememberSpace(next *CatalogState, node SpaceNode) {
	if !node.Archived {
		return
	}
	for i := range next.ArchivedSpaces {
		if next.ArchivedSpaces[i].Path == node.Path &&
			next.ArchivedSpaces[i].ArchiveBatchID == node.ArchiveBatchID {
			next.ArchivedSpaces[i] = node.Clone()
			return
		}
	}
	next.ArchivedSpaces = append(next.ArchivedSpaces, node.Clone())
}

func archiveFindArchivedSpace(cat CatalogState, path, batchID string) (SpaceNode, bool) {
	if node, ok := cat.Spaces[path]; ok && node.Archived &&
		(batchID == "" || node.ArchiveBatchID == batchID) {
		return node, true
	}
	var found SpaceNode
	matched := false
	for _, node := range cat.ArchivedSpaces {
		if node.Path != path || !node.Archived {
			continue
		}
		if batchID != "" && node.ArchiveBatchID != batchID {
			continue
		}
		if !matched || node.ArchivedAtSeq >= found.ArchivedAtSeq {
			found = node
			matched = true
		}
	}
	if matched {
		return found, true
	}
	return SpaceNode{}, false
}

// archiveGovernanceCatalog overlays the archived record and any displaced
// ancestors onto a copy of the catalog so permission checks use the original
// archived governance context rather than an active path replacement.
func archiveGovernanceCatalog(cat CatalogState, node SpaceNode, batchID string) CatalogState {
	ctx := cat.Clone()
	for _, archived := range cat.ArchivedSpaces {
		if !archived.Archived {
			continue
		}
		if archived.Path == node.Path || (batchID != "" && archived.ArchiveBatchID == batchID) {
			ctx.Spaces[archived.Path] = archiveClearNode(archived)
		}
	}
	if _, ok := ctx.Spaces[node.Path]; ok {
		ctx.Spaces[node.Path] = archiveClearNode(node)
	}
	return ctx
}

func archiveRequireArchivedNodeGovernance(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	path, batchID string,
) error {
	if node, ok := archiveFindArchivedSpace(cat, path, batchID); ok {
		ctx := archiveGovernanceCatalog(cat, node, node.ArchiveBatchID)
		return authorizeGovernance(ctx, actor, path)
	}
	return authorizeGovernance(cat, actor, path)
}

func archiveCallerGovernsArchivedSpace(cat CatalogState, caller protocol.CallerPrincipal, node SpaceNode) bool {
	ctx := archiveGovernanceCatalog(cat, node, node.ArchiveBatchID)
	perm, err := EffectivePermissions(ctx, caller, node.Path)
	return err == nil && perm.Has(PermGovern)
}

func archiveCallerGovernsEntity(cat CatalogState, caller protocol.CallerPrincipal, meta EntityMeta) bool {
	if node, ok := archiveFindArchivedSpace(cat, meta.OwnerSpacePath, meta.ArchiveBatchID); ok {
		return archiveCallerGovernsArchivedSpace(cat, caller, node)
	}
	perm, err := EffectivePermissions(cat, caller, meta.OwnerSpacePath)
	return err == nil && perm.Has(PermGovern)
}

func archiveRequireActiveSpaceGovernance(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	path string,
) error {
	node, ok := cat.Spaces[path]
	if !ok {
		return spaceNotFound(path)
	}
	if node.Archived || !archiveSpaceVisible(cat, path) {
		return fmt.Errorf("%w: space %q is archived", ErrInvalidInput, path)
	}
	return authorizeGovernance(cat, actor, path)
}

func archiveRequireHuman(actor protocol.CallerPrincipal) error {
	if err := actor.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	return requireHumanGovernance(actor)
}

func archiveRequireGovernance(cat CatalogState, actor protocol.CallerPrincipal, path string) error {
	return authorizeGovernance(cat, actor, path)
}

func archiveRequireAllGovernance(cat CatalogState, actor protocol.CallerPrincipal, paths []string) error {
	checked := make(map[string]bool, len(paths))
	for _, path := range paths {
		if checked[path] {
			continue
		}
		checked[path] = true
		if err := archiveRequireGovernance(cat, actor, path); err != nil {
			return err
		}
	}
	return nil
}

func archiveClearNode(node SpaceNode) SpaceNode {
	node.Archived = false
	node.ArchivedAtSeq = 0
	node.ArchivedBy = ""
	node.ArchiveBatchID = ""
	node.ArchiveMode = ""
	return node
}

func archiveClearEntity(meta EntityMeta) EntityMeta {
	meta.Archived = false
	meta.ArchivedAtSeq = 0
	meta.ArchivedBy = ""
	meta.ArchiveBatchID = ""
	meta.ArchiveMode = ""
	return meta
}

func archiveRevokeIncidentLinks(
	next *CatalogState,
	affectedEntities map[string]bool,
	affectedSpaces map[string]bool,
	actor protocol.CallerPrincipal,
	reason string,
) []string {
	revoked := make([]string, 0)
	for linkID, link := range next.PeerLinks {
		if link.Status == PeerLinkRevoked {
			continue
		}
		sourceAffected := affectedEntities[link.SourceEntityID] || affectedSpaces[link.SourceSpacePath]
		targetAffected := affectedEntities[link.TargetEntityID] || affectedSpaces[link.TargetSpacePath]
		evidenceAffected := affectedSpaces[link.EvidenceOriginSpace]
		if !sourceAffected && !targetAffected && !evidenceAffected {
			continue
		}
		link.Status = PeerLinkRevoked
		switch {
		case sourceAffected:
			link.RevokedBySpace = link.SourceSpacePath
		case targetAffected:
			link.RevokedBySpace = link.TargetSpacePath
		default:
			link.RevokedBySpace = link.EvidenceOriginSpace
		}
		link.RevokedByActor = actor.IdentityID
		link.RevokeReason = reason
		putCatalogPeerLink(next, link)
		revoked = append(revoked, linkID)
	}
	slices.Sort(revoked)
	return revoked
}

func archiveTargets(req ArchiveSpaceReq) (string, error) {
	if strings.TrimSpace(req.Reason) == "" {
		return "", fmt.Errorf("%w: archive reason is required", ErrInvalidInput)
	}
	norm, err := NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if norm == "/" {
		return "", fmt.Errorf("%w: root space cannot be archived", ErrRootCannotArchive)
	}
	if req.ConfirmPath != norm {
		return "", fmt.Errorf("%w: confirm_path must equal normalized space_path %q", ErrInvalidInput, norm)
	}
	return norm, nil
}

// ArchiveSpace archives a space together with every active descendant space and
// each locally owned active entity.
func ArchiveSpace(cat CatalogState, actor protocol.CallerPrincipal, req ArchiveSpaceReq) (CatalogState, ArchiveMutationResult, error) {
	var result ArchiveMutationResult
	if err := archiveRequireHuman(actor); err != nil {
		return cat, result, err
	}
	norm, err := archiveTargets(req)
	if err != nil {
		return cat, result, err
	}
	target, ok := cat.Spaces[norm]
	if !ok {
		return cat, result, spaceNotFound(norm)
	}
	if target.Archived {
		return cat, result, fmt.Errorf("%w: space %q is already archived", ErrInvalidInput, norm)
	}
	affectedPaths := make([]string, 0)
	for path, node := range cat.Spaces {
		if node.Archived {
			continue
		}
		if path == norm || isStrictChildSpacePath(norm, path) {
			affectedPaths = append(affectedPaths, path)
		}
	}
	slices.Sort(affectedPaths)
	if err := archiveRequireAllGovernance(cat, actor, affectedPaths); err != nil {
		return cat, result, err
	}
	affectedEntityIDs, entitiesByPath, affectedEntitySet := archiveSpaceTargets(cat, affectedPaths)
	seq := cat.Generation + 1
	batchID := fmt.Sprintf("archive-%d", seq)
	scopes := make([]ArchiveClaimScope, 0, len(affectedPaths))
	for _, path := range affectedPaths {
		ids := entitiesByPath[path]
		if len(ids) == 0 {
			continue
		}
		scopes = append(scopes, ArchiveClaimScope{
			ArchiveBatchID: batchID,
			SpacePath:      path,
			EntityIDs:      ids,
		})
	}
	next := cat.Clone()
	for _, path := range affectedPaths {
		node := next.Spaces[path]
		mode := ArchiveModeCascade
		if path == norm {
			mode = ArchiveModeDirect
		}
		node.Archived = true
		node.ArchivedAtSeq = seq
		node.ArchivedBy = actor.IdentityID
		node.ArchiveBatchID = batchID
		node.ArchiveMode = mode
		next.Spaces[path] = node
	}
	for _, entityID := range affectedEntityIDs {
		meta := next.EntityRegistry[entityID]
		meta.Archived = true
		meta.ArchivedAtSeq = seq
		meta.ArchivedBy = actor.IdentityID
		meta.ArchiveBatchID = batchID
		meta.ArchiveMode = ArchiveModeCascade
		next.EntityRegistry[entityID] = meta
	}
	affectedSpaceSet := make(map[string]bool, len(affectedPaths))
	for _, path := range affectedPaths {
		affectedSpaceSet[path] = true
	}
	result = ArchiveMutationResult{
		ArchiveBatchID:     batchID,
		AffectedSpacePaths: affectedPaths,
		AffectedEntityIDs:  affectedEntityIDs,
		ClaimScopes:        scopes,
	}
	result.RevokedLinkIDs = archiveRevokeIncidentLinks(&next, affectedEntitySet, affectedSpaceSet, actor, strings.TrimSpace(req.Reason))
	next.Generation++
	return next, result, nil
}

func archiveSpaceTargets(cat CatalogState, affectedPaths []string) ([]string, map[string][]string, map[string]bool) {
	pathSet := make(map[string]bool, len(affectedPaths))
	for _, path := range affectedPaths {
		pathSet[path] = true
	}
	entitiesByPath := make(map[string][]string, len(affectedPaths))
	affectedEntitySet := make(map[string]bool)
	for entityID, meta := range cat.EntityRegistry {
		if meta.Archived || !pathSet[meta.OwnerSpacePath] {
			continue
		}
		entitiesByPath[meta.OwnerSpacePath] = append(entitiesByPath[meta.OwnerSpacePath], entityID)
		affectedEntitySet[entityID] = true
	}
	affectedEntityIDs := make([]string, 0, len(affectedEntitySet))
	for entityID := range affectedEntitySet {
		affectedEntityIDs = append(affectedEntityIDs, entityID)
	}
	slices.Sort(affectedEntityIDs)
	for _, ids := range entitiesByPath {
		slices.Sort(ids)
	}
	return affectedEntityIDs, entitiesByPath, affectedEntitySet
}

func isStrictChildSpacePath(parent, child string) bool {
	if parent == "/" {
		return child != "/" && strings.HasPrefix(child, "/")
	}
	return strings.HasPrefix(child, parent+"/")
}

// ArchiveEntities archives a set of entities owned by one active space.
func ArchiveEntities(cat CatalogState, actor protocol.CallerPrincipal, req ArchiveEntitiesReq) (CatalogState, ArchiveMutationResult, error) {
	var result ArchiveMutationResult
	if err := archiveRequireHuman(actor); err != nil {
		return cat, result, err
	}
	if strings.TrimSpace(req.Reason) == "" {
		return cat, result, fmt.Errorf("%w: archive reason is required", ErrInvalidInput)
	}
	norm, err := NormalizeSpacePath(req.SpacePath)
	if err != nil {
		return cat, result, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if len(req.EntityIDs) == 0 {
		return cat, result, fmt.Errorf("%w: entity_ids is required", ErrInvalidInput)
	}
	space, ok := cat.Spaces[norm]
	if !ok {
		return cat, result, spaceNotFound(norm)
	}
	if space.Archived {
		return cat, result, fmt.Errorf("%w: space %q is archived", ErrInvalidInput, norm)
	}
	ids := make([]string, 0, len(req.EntityIDs))
	seen := make(map[string]bool, len(req.EntityIDs))
	for _, entityID := range req.EntityIDs {
		if strings.TrimSpace(entityID) == "" {
			return cat, result, fmt.Errorf("%w: entity id is required", ErrInvalidInput)
		}
		if seen[entityID] {
			continue
		}
		meta, exists := cat.EntityRegistry[entityID]
		if !exists {
			return cat, result, fmt.Errorf("%w: entity %q", ErrEntityNotFound, entityID)
		}
		if meta.OwnerSpacePath != norm {
			return cat, result, fmt.Errorf("%w: entity %q is not owned by %q", ErrInvalidInput, entityID, norm)
		}
		if meta.Archived {
			return cat, result, fmt.Errorf("%w: entity %q is already archived", ErrInvalidInput, entityID)
		}
		seen[entityID] = true
		ids = append(ids, entityID)
	}
	slices.Sort(ids)
	if err := archiveRequireGovernance(cat, actor, norm); err != nil {
		return cat, result, err
	}
	seq := cat.Generation + 1
	batchID := fmt.Sprintf("archive-%d", seq)
	affected := make(map[string]bool, len(ids))
	for _, entityID := range ids {
		affected[entityID] = true
	}
	next := cat.Clone()
	for _, entityID := range ids {
		meta := next.EntityRegistry[entityID]
		meta.Archived = true
		meta.ArchivedAtSeq = seq
		meta.ArchivedBy = actor.IdentityID
		meta.ArchiveBatchID = batchID
		meta.ArchiveMode = ArchiveModeDirect
		next.EntityRegistry[entityID] = meta
	}
	result = ArchiveMutationResult{
		ArchiveBatchID:     batchID,
		AffectedSpacePaths: []string{},
		AffectedEntityIDs:  ids,
		ClaimScopes: []ArchiveClaimScope{{
			ArchiveBatchID: batchID,
			SpacePath:      norm,
			EntityIDs:      slices.Clone(ids),
		}},
	}
	result.RevokedLinkIDs = archiveRevokeIncidentLinks(&next, affected, nil, actor, strings.TrimSpace(req.Reason))
	next.Generation++
	return next, result, nil
}

// RestoreArchived restores an archived entity or directory without resurrecting
// revoked peer links or touching archived sibling entities.
func RestoreArchived(cat CatalogState, actor protocol.CallerPrincipal, req RestoreArchivedReq) (CatalogState, ArchiveMutationResult, error) {
	var result ArchiveMutationResult
	if err := archiveRequireHuman(actor); err != nil {
		return cat, result, err
	}
	switch req.Kind {
	case ArchiveKindEntity:
		return restoreArchivedEntity(cat, actor, req)
	case ArchiveKindSpace:
		return restoreArchivedSpace(cat, actor, req)
	default:
		return cat, result, fmt.Errorf("%w: unsupported restore kind %q", ErrInvalidInput, req.Kind)
	}
}

func restoreArchivedEntity(cat CatalogState, actor protocol.CallerPrincipal, req RestoreArchivedReq) (CatalogState, ArchiveMutationResult, error) {
	var result ArchiveMutationResult
	entityID := req.ID
	if strings.TrimSpace(entityID) == "" {
		return cat, result, fmt.Errorf("%w: restore entity id is required", ErrInvalidInput)
	}
	meta, ok := cat.EntityRegistry[entityID]
	if !ok {
		return cat, result, fmt.Errorf("%w: entity %q", ErrEntityNotFound, entityID)
	}
	if !meta.Archived {
		return cat, result, fmt.Errorf("%w: entity %q is not archived", ErrInvalidInput, entityID)
	}
	originalPath, err := NormalizeSpacePath(meta.OwnerSpacePath)
	if err != nil {
		return cat, result, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	destination, err := restoreEntityDestination(originalPath, req.ToSpacePath)
	if err != nil {
		return cat, result, err
	}
	redirect := destination != originalPath
	if !redirect {
		if active, exists := cat.Spaces[originalPath]; exists && !active.Archived {
			if _, displaced := archiveFindArchivedSpace(cat, originalPath, meta.ArchiveBatchID); displaced {
				return cat, result, fmt.Errorf("%w: archived owner of entity %q was replaced at %q", ErrPathConflict, entityID, originalPath)
			}
		}
	}
	next := cat.Clone()
	restoredPaths, err := restoreEntitySpaces(cat, actor, &next, originalPath, destination, redirect, req.WithParents, meta.ArchiveBatchID)
	if err != nil {
		return cat, result, err
	}
	scope := ArchiveClaimScope{
		ArchiveBatchID: meta.ArchiveBatchID,
		SpacePath:      originalPath,
		EntityIDs:      []string{entityID},
	}
	meta = archiveClearEntity(meta)
	if redirect {
		meta.OwnerSpacePath = destination
	}
	next.EntityRegistry[entityID] = meta
	next.Generation++
	return next, ArchiveMutationResult{
		ArchiveBatchID:     scope.ArchiveBatchID,
		AffectedSpacePaths: restoredPaths,
		AffectedEntityIDs:  []string{entityID},
		RevokedLinkIDs:     []string{},
		ClaimScopes:        []ArchiveClaimScope{scope},
	}, nil
}

func restoreEntityDestination(originalPath, toSpacePath string) (string, error) {
	if strings.TrimSpace(toSpacePath) == "" {
		return originalPath, nil
	}
	destination, err := NormalizeSpacePath(toSpacePath)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	return destination, nil
}

func restoreEntitySpaces(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	next *CatalogState,
	originalPath, destination string,
	redirect, withParents bool,
	batchID string,
) ([]string, error) {
	if withParents {
		archivedChain, activeParent, err := archiveArchivedChain(cat, originalPath)
		if err != nil {
			return nil, err
		}
		if redirect && !archiveSpaceVisible(cat, destination) {
			return nil, fmt.Errorf("%w: restore destination %q is not active", ErrInvalidInput, destination)
		}
		for _, path := range archivedChain {
			if err := archiveRequireArchivedNodeGovernance(cat, actor, path, batchID); err != nil {
				return nil, err
			}
		}
		if err := archiveRequireActiveSpaceGovernance(cat, actor, activeParent); err != nil {
			return nil, err
		}
		if redirect {
			if err := archiveRequireActiveSpaceGovernance(cat, actor, destination); err != nil {
				return nil, err
			}
		}
		for _, path := range archivedChain {
			next.Spaces[path] = archiveClearNode(next.Spaces[path])
		}
		restored := slices.Clone(archivedChain)
		slices.Sort(restored)
		return restored, nil
	}
	if redirect {
		if !archiveSpaceVisible(cat, destination) {
			return nil, fmt.Errorf("%w: restore destination %q is not active", ErrInvalidInput, destination)
		}
		if err := archiveRequireArchivedNodeGovernance(cat, actor, originalPath, batchID); err != nil {
			return nil, err
		}
		if err := archiveRequireActiveSpaceGovernance(cat, actor, destination); err != nil {
			return nil, err
		}
		return []string{}, nil
	}
	if !archiveSpaceVisible(cat, destination) {
		return nil, fmt.Errorf("%w: restore target %q is archived or missing", ErrInvalidInput, destination)
	}
	if err := archiveRequireActiveSpaceGovernance(cat, actor, destination); err != nil {
		return nil, err
	}
	return []string{}, nil
}

func restoreArchivedSpace(cat CatalogState, actor protocol.CallerPrincipal, req RestoreArchivedReq) (CatalogState, ArchiveMutationResult, error) {
	var result ArchiveMutationResult
	path, node, err := archiveSpaceRestoreTarget(cat, req)
	if err != nil {
		return cat, result, err
	}
	next := cat.Clone()
	var restoredPaths []string
	if req.WithParents {
		restoredPaths, err = archiveRestoreSpaceWithParents(cat, &next, actor, path, node)
	} else {
		restoredPaths, err = archiveRestoreSpaceInPlace(cat, &next, actor, path, node)
	}
	if err != nil {
		return cat, result, err
	}
	next.Generation++
	return next, ArchiveMutationResult{
		ArchiveBatchID:     node.ArchiveBatchID,
		AffectedSpacePaths: restoredPaths,
		AffectedEntityIDs:  []string{},
		RevokedLinkIDs:     []string{},
	}, nil
}

func archiveSpaceRestoreTarget(cat CatalogState, req RestoreArchivedReq) (string, SpaceNode, error) {
	if strings.TrimSpace(req.ToSpacePath) != "" {
		return "", SpaceNode{}, fmt.Errorf("%w: space restore does not support destination redirect", ErrInvalidInput)
	}
	rawPath := strings.TrimSpace(req.ID)
	if rawPath == "" {
		return "", SpaceNode{}, fmt.Errorf("%w: restore space path is required", ErrInvalidInput)
	}
	path, err := NormalizeSpacePath(rawPath)
	if err != nil {
		return "", SpaceNode{}, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if path == "/" {
		return "", SpaceNode{}, fmt.Errorf("%w: root space cannot be archived", ErrRootCannotArchive)
	}
	if active, ok := cat.Spaces[path]; ok && !active.Archived {
		return "", SpaceNode{}, fmt.Errorf("%w: active space %q occupies the restore path", ErrPathConflict, path)
	}
	node, ok := archiveFindArchivedSpace(cat, path, "")
	if !ok {
		return "", SpaceNode{}, spaceNotFound(path)
	}
	return path, node, nil
}

func archiveRestoreSpaceWithParents(cat CatalogState, next *CatalogState, actor protocol.CallerPrincipal, path string, node SpaceNode) ([]string, error) {
	lookup := cat
	if _, exists := cat.Spaces[path]; !exists {
		lookup = cat.Clone()
		lookup.Spaces[path] = node
	}
	archivedChain, activeParent, err := archiveArchivedChain(lookup, path)
	if err != nil {
		return nil, err
	}
	for _, restored := range archivedChain {
		if err := archiveRequireArchivedNodeGovernance(cat, actor, restored, node.ArchiveBatchID); err != nil {
			return nil, err
		}
	}
	if err := archiveRequireActiveSpaceGovernance(cat, actor, activeParent); err != nil {
		return nil, err
	}
	for _, restored := range archivedChain {
		if current, exists := next.Spaces[restored]; exists {
			next.Spaces[restored] = archiveClearNode(current)
			continue
		}
		if restored == path {
			next.Spaces[path] = archiveClearNode(node)
		}
	}
	if _, exists := cat.Spaces[path]; !exists {
		next.ArchivedSpaces = archiveRemoveDisplacedSpace(next.ArchivedSpaces, path, node.ArchiveBatchID)
	}
	restoredPaths := slices.Clone(archivedChain)
	slices.Sort(restoredPaths)
	return restoredPaths, nil
}

func archiveRestoreSpaceInPlace(cat CatalogState, next *CatalogState, actor protocol.CallerPrincipal, path string, node SpaceNode) ([]string, error) {
	parent := directParentPath(path)
	if !archiveSpaceVisible(cat, parent) {
		return nil, fmt.Errorf("%w: parent space %q is archived or missing", ErrInvalidInput, parent)
	}
	if err := archiveRequireArchivedNodeGovernance(cat, actor, path, node.ArchiveBatchID); err != nil {
		return nil, err
	}
	if _, inMap := cat.Spaces[path]; inMap {
		next.Spaces[path] = archiveClearNode(next.Spaces[path])
	} else {
		next.Spaces[path] = archiveClearNode(node)
		next.ArchivedSpaces = archiveRemoveDisplacedSpace(next.ArchivedSpaces, path, node.ArchiveBatchID)
	}
	return []string{path}, nil
}

func archiveRemoveDisplacedSpace(list []SpaceNode, path, batchID string) []SpaceNode {
	kept := make([]SpaceNode, 0, len(list))
	for _, node := range list {
		if node.Path == path && (batchID == "" || node.ArchiveBatchID == batchID) {
			continue
		}
		kept = append(kept, node)
	}
	return kept
}

// archiveArchivedChain walks from path upward and returns the sorted archived
// chain plus the nearest active parent above it.
func archiveArchivedChain(cat CatalogState, path string) ([]string, string, error) {
	chain := archiveAncestorChain(path)
	archived := make([]string, 0, len(chain))
	activeParent := ""
	for i := len(chain) - 1; i >= 0; i-- {
		current := chain[i]
		node, ok := cat.Spaces[current]
		if !ok {
			return nil, "", spaceNotFound(current)
		}
		if node.Archived {
			archived = append(archived, current)
			continue
		}
		activeParent = current
		break
	}
	if activeParent == "" {
		return nil, "", fmt.Errorf("%w: no active parent space above %q", ErrInvalidInput, path)
	}
	if !archiveSpaceVisible(cat, activeParent) {
		return nil, "", fmt.Errorf("%w: cannot restore %q under a hidden archived ancestor", ErrInvalidInput, path)
	}
	slices.Sort(archived)
	return archived, activeParent, nil
}

// QueryArchivedCatalogItems lists archive-bin rows visible to the caller's
// governance scope.
func QueryArchivedCatalogItems(cat CatalogState, caller protocol.CallerPrincipal, kind ArchiveKind) ([]ArchivedCatalogItem, error) {
	if err := caller.Validate(); err != nil {
		return nil, err
	}
	if kind == "" {
		kind = ArchiveKindAll
	}
	switch kind {
	case ArchiveKindAll, ArchiveKindSpace, ArchiveKindEntity, ArchiveKindClaim:
	default:
		return nil, fmt.Errorf("%w: unsupported archive listing kind %q", ErrInvalidInput, kind)
	}
	rows := make([]ArchivedCatalogItem, 0)
	if kind == ArchiveKindAll || kind == ArchiveKindSpace {
		rows = append(rows, archiveSpaceCatalogItems(cat, caller)...)
	}
	if kind == ArchiveKindAll || kind == ArchiveKindEntity {
		rows = append(rows, archiveEntityCatalogItems(cat, caller)...)
	}
	slices.SortFunc(rows, func(a, b ArchivedCatalogItem) int {
		if a.Kind != b.Kind {
			return strings.Compare(string(a.Kind), string(b.Kind))
		}
		if a.SpacePath != b.SpacePath {
			return strings.Compare(a.SpacePath, b.SpacePath)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return rows, nil
}

func archiveSpaceCatalogItems(cat CatalogState, caller protocol.CallerPrincipal) []ArchivedCatalogItem {
	spaceRows := make([]SpaceNode, 0)
	for _, node := range cat.Spaces {
		if node.Archived {
			spaceRows = append(spaceRows, node)
		}
	}
	spaceRows = append(spaceRows, cat.ArchivedSpaces...)
	seen := make(map[string]bool, len(spaceRows))
	rows := make([]ArchivedCatalogItem, 0)
	for _, node := range spaceRows {
		if !node.Archived {
			continue
		}
		key := node.Path + "\x00" + node.ArchiveBatchID
		if seen[key] {
			continue
		}
		seen[key] = true
		if !archiveCallerGovernsArchivedSpace(cat, caller, node) {
			continue
		}
		rows = append(rows, ArchivedCatalogItem{
			Kind:           ArchiveKindSpace,
			ID:             node.Path,
			SpacePath:      node.Path,
			ArchivedAtSeq:  node.ArchivedAtSeq,
			ArchivedBy:     node.ArchivedBy,
			ArchiveBatchID: node.ArchiveBatchID,
			ArchiveMode:    node.ArchiveMode,
		})
	}
	return rows
}

func archiveEntityCatalogItems(cat CatalogState, caller protocol.CallerPrincipal) []ArchivedCatalogItem {
	rows := make([]ArchivedCatalogItem, 0)
	for entityID, meta := range cat.EntityRegistry {
		if !meta.Archived || !archiveCallerGovernsEntity(cat, caller, meta) {
			continue
		}
		rows = append(rows, ArchivedCatalogItem{
			Kind:           ArchiveKindEntity,
			ID:             entityID,
			SpacePath:      meta.OwnerSpacePath,
			ArchivedAtSeq:  meta.ArchivedAtSeq,
			ArchivedBy:     meta.ArchivedBy,
			ArchiveBatchID: meta.ArchiveBatchID,
			ArchiveMode:    meta.ArchiveMode,
		})
	}
	return rows
}
