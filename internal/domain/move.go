package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type FactLocator struct {
	OriginSpacePath string   `json:"origin_space_path"`
	ClaimID         string   `json:"claim_id"`
	Predicate       string   `json:"predicate"`
	Polarity        Polarity `json:"polarity"`
	EntityArgIDs    []string `json:"entity_arg_ids"`
	PeerLinkID      string   `json:"peer_link_id,omitempty"`
}

type MoveEntityReq struct {
	EntityID      string      `json:"entity_id"`
	FromSpacePath string      `json:"from_space_path"`
	ToSpacePath   string      `json:"to_space_path"`
	NewVisibility *Visibility `json:"new_visibility,omitempty"`
	NewAutoAccept *bool       `json:"new_auto_accept,omitempty"`
}

type MoveEntityResult struct {
	EntityID              string   `json:"entity_id"`
	FromSpacePath         string   `json:"from_space_path"`
	ToSpacePath           string   `json:"to_space_path"`
	ReanchoredPeerLinkIDs []string `json:"reanchored_peer_link_ids,omitempty"`
	FactLocatorCount      int      `json:"fact_locator_count"`
}

type UpdateEntitySettingsReq struct {
	EntityID        string     `json:"entity_id"`
	Visibility      Visibility `json:"visibility,omitempty"`
	AutoAcceptLinks *bool      `json:"auto_accept_links,omitempty"`
}

type OpaqueStub struct {
	Opaque    bool   `json:"opaque"`
	Label     string `json:"label"`
	RefHandle string `json:"ref_handle"`
}

type EntityAccess struct {
	Opaque bool        `json:"opaque"`
	Stub   *OpaqueStub `json:"stub,omitempty"`
	Entity *EntityMeta `json:"entity,omitempty"`
}

func cloneEntityFactIndex(in map[string][]FactLocator) map[string][]FactLocator {
	out := make(map[string][]FactLocator, len(in))
	for entityID, locators := range in {
		out[entityID] = cloneFactLocators(locators)
	}
	return out
}

func cloneFactLocators(in []FactLocator) []FactLocator {
	if len(in) == 0 {
		return nil
	}
	out := make([]FactLocator, len(in))
	for i, locator := range in {
		locator.EntityArgIDs = slices.Clone(locator.EntityArgIDs)
		out[i] = locator
	}
	return out
}

func MoveEntity(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req MoveEntityReq,
) (CatalogState, MoveEntityResult, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, MoveEntityResult{}, err
	}
	normalized, err := normalizeMoveEntityReq(req)
	if err != nil {
		return cat, MoveEntityResult{}, err
	}
	meta, err := validateMoveEntity(cat, actor, normalized)
	if err != nil {
		return cat, MoveEntityResult{}, err
	}
	next := cat.Clone()
	applyMoveEntitySettings(&meta, normalized)
	meta.OwnerSpacePath = normalized.ToSpacePath
	next.EntityRegistry[meta.EntityID] = meta
	reanchored := reanchorPeerLinks(&next, meta.EntityID, normalized.ToSpacePath)
	next.Generation++
	return next, MoveEntityResult{
		EntityID:              meta.EntityID,
		FromSpacePath:         normalized.FromSpacePath,
		ToSpacePath:           normalized.ToSpacePath,
		ReanchoredPeerLinkIDs: reanchored,
		FactLocatorCount:      len(next.EntityFactIndex[meta.EntityID]),
	}, nil
}

func normalizeMoveEntityReq(req MoveEntityReq) (MoveEntityReq, error) {
	if err := requireNonBlankFields(
		"entity_id", req.EntityID,
		"from_space_path", req.FromSpacePath,
		"to_space_path", req.ToSpacePath,
	); err != nil {
		return MoveEntityReq{}, err
	}
	from, err := normalizePathInput(req.FromSpacePath, "from_space_path")
	if err != nil {
		return MoveEntityReq{}, err
	}
	to, err := normalizePathInput(req.ToSpacePath, "to_space_path")
	if err != nil {
		return MoveEntityReq{}, err
	}
	req.FromSpacePath = from
	req.ToSpacePath = to
	if req.NewVisibility != nil && !req.NewVisibility.Valid() {
		return MoveEntityReq{}, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, *req.NewVisibility)
	}
	return req, nil
}

func validateMoveEntity(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req MoveEntityReq,
) (EntityMeta, error) {
	meta, ok := cat.EntityRegistry[req.EntityID]
	if !ok || meta.OwnerSpacePath != req.FromSpacePath {
		return EntityMeta{}, fmt.Errorf("%w: entity %q is not in %q", ErrEntityNotFound, req.EntityID, req.FromSpacePath)
	}
	if meta.Archived {
		return EntityMeta{}, fmt.Errorf("%w: entity %q is archived", ErrInvalidInput, req.EntityID)
	}
	for _, path := range []string{req.FromSpacePath, req.ToSpacePath} {
		node, ok := cat.Spaces[path]
		if !ok {
			return EntityMeta{}, spaceNotFound(path)
		}
		if node.Archived || !archiveSpaceVisible(cat, path) {
			return EntityMeta{}, fmt.Errorf("%w: space %q is archived", ErrInvalidInput, path)
		}
	}
	if err := authorizeGovernance(cat, actor, req.FromSpacePath); err != nil {
		return EntityMeta{}, err
	}
	if err := authorizeGovernance(cat, actor, req.ToSpacePath); err != nil {
		return EntityMeta{}, err
	}
	return meta, nil
}

func applyMoveEntitySettings(meta *EntityMeta, req MoveEntityReq) {
	if req.NewVisibility != nil {
		meta.Visibility = *req.NewVisibility
	}
	if req.NewAutoAccept != nil {
		meta.AutoAcceptLinks = *req.NewAutoAccept
	}
}

func reanchorPeerLinks(cat *CatalogState, entityID, toSpacePath string) []string {
	var reanchored []string
	for linkID, link := range cat.PeerLinks {
		changed := false
		if link.SourceEntityID == entityID {
			link.SourceSpacePath = toSpacePath
			changed = true
		}
		if link.TargetEntityID == entityID {
			link.TargetSpacePath = toSpacePath
			changed = true
		}
		if !changed {
			continue
		}
		cat.PeerLinks[linkID] = link
		reanchored = append(reanchored, linkID)
	}
	sort.Strings(reanchored)
	return reanchored
}

func UpdateEntitySettings(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req UpdateEntitySettingsReq,
) (CatalogState, EntityMeta, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, EntityMeta{}, err
	}
	if err := requireNonBlankFields("entity_id", req.EntityID); err != nil {
		return cat, EntityMeta{}, err
	}
	if req.Visibility != "" && !req.Visibility.Valid() {
		return cat, EntityMeta{}, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, req.Visibility)
	}
	meta, ok := cat.EntityRegistry[req.EntityID]
	if !ok {
		return cat, EntityMeta{}, fmt.Errorf("%w: entity %q", ErrEntityNotFound, req.EntityID)
	}
	if err := authorizeGovernance(cat, actor, meta.OwnerSpacePath); err != nil {
		return cat, EntityMeta{}, err
	}
	if req.Visibility != "" {
		meta.Visibility = req.Visibility
	}
	if req.AutoAcceptLinks != nil {
		meta.AutoAcceptLinks = *req.AutoAcceptLinks
	}
	next := cat.Clone()
	next.EntityRegistry[req.EntityID] = meta
	next.Generation++
	return next, meta, nil
}

func UpsertEntityFactLocators(
	cat CatalogState,
	entityID string,
	locators []FactLocator,
) CatalogState {
	next := cat.Clone()
	if next.EntityFactIndex == nil {
		next.EntityFactIndex = make(map[string][]FactLocator)
	}
	merged := cloneFactLocators(next.EntityFactIndex[entityID])
	positions := make(map[string]int, len(merged))
	for i, locator := range merged {
		positions[factLocatorKey(locator)] = i
	}
	for _, locator := range locators {
		copied := locator
		copied.EntityArgIDs = slices.Clone(locator.EntityArgIDs)
		key := factLocatorKey(copied)
		if idx, exists := positions[key]; exists {
			merged[idx] = copied
			continue
		}
		positions[key] = len(merged)
		merged = append(merged, copied)
	}
	next.EntityFactIndex[entityID] = merged
	next.evidenceIndex = buildEvidenceEntityIndex(next.EntityFactIndex)
	next.Generation++
	return next
}

func factLocatorKey(locator FactLocator) string {
	parts := []string{
		locator.OriginSpacePath,
		locator.ClaimID,
		locator.Predicate,
		string(locator.Polarity),
		locator.PeerLinkID,
	}
	return strings.Join(parts, "\x00")
}

func CanReadFactLocator(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	locator FactLocator,
) (bool, error) {
	if err := caller.Validate(); err != nil {
		return false, err
	}
	viewer, err := NormalizeSpacePath(viewerSpace)
	if err != nil {
		return false, err
	}
	viewerNode, ok := cat.Spaces[viewer]
	if !ok {
		return false, spaceNotFound(viewer)
	}
	if viewerNode.Archived || !archiveSpaceVisible(cat, viewer) {
		return false, nil
	}
	ok, err = allLocatorEntitiesReadable(cat, caller, viewer, locator.EntityArgIDs)
	if err != nil || !ok {
		return false, err
	}
	return originSpaceReadable(cat, caller, locator.OriginSpacePath)
}

func allLocatorEntitiesReadable(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewer string,
	entityIDs []string,
) (bool, error) {
	for _, entityID := range entityIDs {
		meta, ok := cat.EntityRegistry[entityID]
		if !ok || meta.Archived {
			return false, nil
		}
		visible, err := CanCallerReadObject(cat, caller, viewer, meta.OwnerSpacePath, meta.Visibility)
		if err != nil {
			return false, err
		}
		if !visible {
			return false, nil
		}
	}
	return true, nil
}

func originSpaceReadable(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	originRaw string,
) (bool, error) {
	origin, err := NormalizeSpacePath(originRaw)
	if err != nil {
		return false, err
	}
	if !archiveSpaceVisible(cat, origin) {
		return false, nil
	}
	perm, err := EffectivePermissions(cat, caller, origin)
	if err != nil {
		return false, err
	}
	return perm.Has(PermRead), nil
}

func BuildOpaqueStub(refHandle string) OpaqueStub {
	sum := sha256.Sum256([]byte(strings.TrimSpace(refHandle)))
	return OpaqueStub{
		Opaque:    true,
		Label:     "[REDACTED]",
		RefHandle: "opaque:" + hex.EncodeToString(sum[:8]),
	}
}

func ResolveEntityAccess(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace string,
	entityID string,
	referenceEntityIDs ...string,
) (EntityAccess, error) {
	if err := caller.Validate(); err != nil {
		return EntityAccess{}, err
	}
	viewer, err := NormalizeSpacePath(viewerSpace)
	if err != nil {
		return EntityAccess{}, err
	}
	viewerNode, ok := cat.Spaces[viewer]
	if !ok {
		return EntityAccess{}, spaceNotFound(viewer)
	}
	if viewerNode.Archived || !archiveSpaceVisible(cat, viewer) {
		return EntityAccess{}, entityAccessUnavailable()
	}
	if len(referenceEntityIDs) > 1 {
		return EntityAccess{}, fmt.Errorf("%w: at most one reference entity", ErrInvalidInput)
	}
	targetID := strings.TrimSpace(entityID)
	if targetID == "" {
		return EntityAccess{}, entityAccessUnavailable()
	}
	meta, ok := cat.EntityRegistry[targetID]
	if !ok || meta.Archived || !archiveSpaceVisible(cat, meta.OwnerSpacePath) {
		return EntityAccess{}, entityAccessUnavailable()
	}
	readable, err := CanCallerReadObject(cat, caller, viewer, meta.OwnerSpacePath, meta.Visibility)
	if err != nil {
		return EntityAccess{}, err
	}
	if !readable {
		if len(referenceEntityIDs) == 0 {
			return EntityAccess{}, entityAccessUnavailable()
		}
		authorized, err := canRenderOpaqueReference(cat, caller, viewer, targetID, referenceEntityIDs[0])
		if err != nil {
			return EntityAccess{}, err
		}
		if !authorized {
			return EntityAccess{}, entityAccessUnavailable()
		}
		stub := BuildOpaqueStub(targetID)
		return EntityAccess{Opaque: true, Stub: &stub}, nil
	}
	entityCopy := meta
	return EntityAccess{Opaque: false, Entity: &entityCopy}, nil
}

func entityAccessUnavailable() error {
	return fmt.Errorf("%w: entity unavailable", ErrEntityNotFound)
}

func canRenderOpaqueReference(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace, entityID, referenceEntityID string,
) (bool, error) {
	refID := strings.TrimSpace(referenceEntityID)
	if refID == "" || refID == entityID {
		return false, nil
	}
	refMeta, ok := cat.EntityRegistry[refID]
	if !ok || refMeta.Archived {
		return false, nil
	}
	visible, err := CanCallerReadObject(cat, caller, viewerSpace, refMeta.OwnerSpacePath, refMeta.Visibility)
	if err != nil {
		return false, err
	}
	if !visible {
		return false, nil
	}
	_, targetOK := cat.EntityRegistry[entityID]
	if !targetOK {
		return false, nil
	}
	return entitiesShareVisibleReference(cat, caller, viewerSpace, entityID, refID, refMeta)
}

func entitiesShareVisibleReference(
	cat CatalogState,
	caller protocol.CallerPrincipal,
	viewerSpace, firstID, secondID string,
	refMeta EntityMeta,
) (bool, error) {
	for _, link := range cat.PeerLinks {
		if link.Status != PeerLinkActive || !peerLinkEndpointsMatch(link, firstID, secondID) {
			continue
		}
		refSpace, ok := peerLinkReferenceSpace(link, secondID)
		if !ok || refSpace != refMeta.OwnerSpacePath {
			continue
		}
		return true, nil
	}
	for _, locator := range cat.EntityFactIndex[secondID] {
		if !locatorConnectsEntities(locator, firstID, secondID) {
			continue
		}
		readable, err := originSpaceReadable(cat, caller, locator.OriginSpacePath)
		if err != nil {
			return false, err
		}
		if readable {
			return true, nil
		}
	}
	return false, nil
}

func peerLinkReferenceSpace(link PeerLink, refID string) (string, bool) {
	switch {
	case link.TargetEntityID == refID:
		return link.TargetSpacePath, true
	case link.SourceEntityID == refID:
		return link.SourceSpacePath, true
	default:
		return "", false
	}
}

func locatorConnectsEntities(locator FactLocator, firstID, secondID string) bool {
	return slices.Contains(locator.EntityArgIDs, firstID) && slices.Contains(locator.EntityArgIDs, secondID)
}

func peerLinkEndpointsMatch(link PeerLink, firstID, secondID string) bool {
	return (link.SourceEntityID == firstID && link.TargetEntityID == secondID) ||
		(link.SourceEntityID == secondID && link.TargetEntityID == firstID)
}
