package domain

import (
	"fmt"
	"strings"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type PeerLinkStatus string

const (
	PeerLinkPendingSource PeerLinkStatus = "PENDING_SOURCE"
	PeerLinkPendingTarget PeerLinkStatus = "PENDING_TARGET"
	PeerLinkActive        PeerLinkStatus = "ACTIVE"
	PeerLinkRejected      PeerLinkStatus = "REJECTED"
	PeerLinkRevoked       PeerLinkStatus = "REVOKED"
)

type PeerReviewSide string

const (
	PeerReviewSource PeerReviewSide = "SOURCE"
	PeerReviewTarget PeerReviewSide = "TARGET"
)

type PeerLink struct {
	LinkID              string                   `json:"link_id"`
	SourceSpacePath     string                   `json:"source_space_path"`
	SourceEntityID      string                   `json:"source_entity_id"`
	TargetSpacePath     string                   `json:"target_space_path"`
	TargetEntityID      string                   `json:"target_entity_id"`
	Predicate           string                   `json:"predicate"`
	EvidenceOriginSpace string                   `json:"evidence_origin_space"`
	EvidenceClaimID     string                   `json:"evidence_claim_id"`
	Version             uint64                   `json:"version"`
	Status              PeerLinkStatus           `json:"status"`
	AutoAccepted        bool                     `json:"auto_accepted,omitempty"`
	ProposedByPrincipal protocol.CallerPrincipal `json:"proposed_by_principal"`
	LastModifiedBy      string                   `json:"last_modified_by"`
	SourceApprovedBy    string                   `json:"source_approved_by,omitempty"`
	TargetReviewedBy    string                   `json:"target_reviewed_by,omitempty"`
	ReviewComment       string                   `json:"review_comment,omitempty"`
	RevokedBySpace      string                   `json:"revoked_by_space,omitempty"`
	RevokedByActor      string                   `json:"revoked_by_actor,omitempty"`
	RevokeReason        string                   `json:"revoke_reason,omitempty"`
}

type ProposePeerLinkReq struct {
	LinkID              string `json:"link_id"`
	SourceSpacePath     string `json:"source_space_path"`
	SourceEntityID      string `json:"source_entity_id"`
	TargetSpacePath     string `json:"target_space_path"`
	TargetEntityID      string `json:"target_entity_id"`
	Predicate           string `json:"predicate"`
	EvidenceOriginSpace string `json:"evidence_origin_space"`
	EvidenceClaimID     string `json:"evidence_claim_id"`
}

type ModifyPeerLinkReq struct {
	LinkID              string `json:"link_id"`
	Predicate           string `json:"predicate"`
	EvidenceOriginSpace string `json:"evidence_origin_space"`
	EvidenceClaimID     string `json:"evidence_claim_id"`
}

type ReviewPeerLinkReq struct {
	LinkID          string         `json:"link_id"`
	Side            PeerReviewSide `json:"side"`
	ExpectedVersion uint64         `json:"expected_version"`
	Approve         bool           `json:"approve"`
	Comment         string         `json:"comment"`
}

type RevokePeerLinkReq struct {
	LinkID string `json:"link_id"`
	Reason string `json:"reason"`
}

func clonePeerLinks(in map[string]PeerLink) map[string]PeerLink {
	out := make(map[string]PeerLink, len(in))
	for id, link := range in {
		out[id] = link
	}
	return out
}

func peerReviewSideValid(side PeerReviewSide) bool {
	return side == PeerReviewSource || side == PeerReviewTarget
}

func targetEntityAutoAccepts(cat CatalogState, entityID string) bool {
	meta, ok := cat.EntityRegistry[entityID]
	return ok && meta.AutoAcceptLinks && !meta.Archived && archiveSpaceVisible(cat, meta.OwnerSpacePath)
}

func ProposePeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req ProposePeerLinkReq,
) (CatalogState, PeerLink, error) {
	if err := actor.Validate(); err != nil {
		return cat, PeerLink{}, err
	}
	normalized, err := normalizeProposePeerLinkReq(req)
	if err != nil {
		return cat, PeerLink{}, err
	}
	if err := validateProposePeerLink(cat, actor, normalized); err != nil {
		return cat, PeerLink{}, err
	}
	link := buildProposedPeerLink(cat, actor, normalized)
	next := cat.Clone()
	putCatalogPeerLink(&next, link)
	next.Generation++
	return next, link, nil
}

func normalizeProposePeerLinkReq(req ProposePeerLinkReq) (ProposePeerLinkReq, error) {
	if err := requireNonBlankFields(
		"link_id", req.LinkID,
		"source_space_path", req.SourceSpacePath,
		"source_entity_id", req.SourceEntityID,
		"target_space_path", req.TargetSpacePath,
		"target_entity_id", req.TargetEntityID,
		"predicate", req.Predicate,
		"evidence_origin_space", req.EvidenceOriginSpace,
		"evidence_claim_id", req.EvidenceClaimID,
	); err != nil {
		return ProposePeerLinkReq{}, err
	}
	src, err := normalizePathInput(req.SourceSpacePath, "source_space_path")
	if err != nil {
		return ProposePeerLinkReq{}, err
	}
	tgt, err := normalizePathInput(req.TargetSpacePath, "target_space_path")
	if err != nil {
		return ProposePeerLinkReq{}, err
	}
	origin, err := normalizePathInput(req.EvidenceOriginSpace, "evidence_origin_space")
	if err != nil {
		return ProposePeerLinkReq{}, err
	}
	req.SourceSpacePath = src
	req.TargetSpacePath = tgt
	req.EvidenceOriginSpace = origin
	return req, nil
}

func validateProposePeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req ProposePeerLinkReq,
) error {
	if req.SourceSpacePath == req.TargetSpacePath {
		return fmt.Errorf("%w: peer link must cross directories", ErrInvalidInput)
	}
	for _, path := range []string{req.SourceSpacePath, req.EvidenceOriginSpace} {
		if _, ok := cat.Spaces[path]; !ok {
			return spaceNotFound(path)
		}
		if !archiveSpaceVisible(cat, path) {
			return fmt.Errorf("%w: space %q is archived", ErrInvalidInput, path)
		}
	}
	if node, ok := cat.Spaces[req.TargetSpacePath]; !ok || node.Archived || !archiveSpaceVisible(cat, req.TargetSpacePath) {
		return peerTargetUnavailable()
	}
	if _, exists := cat.PeerLinks[req.LinkID]; exists {
		return fmt.Errorf("%w: duplicate link_id %q", ErrInvalidInput, req.LinkID)
	}
	perm, err := EffectivePermissions(cat, actor, req.SourceSpacePath)
	if err != nil {
		return err
	}
	if !perm.Has(PermWrite) && !perm.Has(PermGovern) {
		return fmt.Errorf("%w: %s lacks write or govern on source %q", ErrPermissionDenied, actor.IdentityID, req.SourceSpacePath)
	}
	if err := validatePeerEndpoint(cat, req.SourceEntityID, req.SourceSpacePath); err != nil {
		return err
	}
	targetMeta, targetOK := cat.EntityRegistry[req.TargetEntityID]
	if !targetOK || targetMeta.OwnerSpacePath != req.TargetSpacePath || targetMeta.Archived {
		return peerTargetUnavailable()
	}
	readable, err := CanCallerReadObject(cat, actor, req.SourceSpacePath, req.TargetSpacePath, targetMeta.Visibility)
	if err != nil {
		return err
	}
	if !readable {
		return peerTargetUnavailable()
	}
	return nil
}

func peerTargetUnavailable() error {
	return fmt.Errorf("%w: target entity unavailable", ErrEntityNotFound)
}

func validatePeerEndpoint(cat CatalogState, entityID, spacePath string) error {
	if !archiveSpaceVisible(cat, spacePath) {
		return fmt.Errorf("%w: entity %q in archived space %q", ErrEntityNotFound, entityID, spacePath)
	}
	meta, ok := cat.EntityRegistry[entityID]
	if !ok || meta.OwnerSpacePath != spacePath || meta.Archived {
		return fmt.Errorf("%w: entity %q in %q", ErrEntityNotFound, entityID, spacePath)
	}
	return nil
}

func validatePeerLinkEndpointsActive(cat CatalogState, link PeerLink) error {
	if err := validatePeerEndpoint(cat, link.SourceEntityID, link.SourceSpacePath); err != nil {
		return err
	}
	if err := validatePeerEndpoint(cat, link.TargetEntityID, link.TargetSpacePath); err != nil {
		return peerTargetUnavailable()
	}
	if !archiveSpaceVisible(cat, link.EvidenceOriginSpace) {
		return fmt.Errorf("%w: evidence origin space %q is archived", ErrInvalidInput, link.EvidenceOriginSpace)
	}
	return nil
}

func buildProposedPeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req ProposePeerLinkReq,
) PeerLink {
	link := PeerLink{
		LinkID:              req.LinkID,
		SourceSpacePath:     req.SourceSpacePath,
		SourceEntityID:      req.SourceEntityID,
		TargetSpacePath:     req.TargetSpacePath,
		TargetEntityID:      req.TargetEntityID,
		Predicate:           req.Predicate,
		EvidenceOriginSpace: req.EvidenceOriginSpace,
		EvidenceClaimID:     req.EvidenceClaimID,
		Version:             1,
		ProposedByPrincipal: actor,
		LastModifiedBy:      actor.IdentityID,
	}
	perm, err := EffectivePermissions(cat, actor, req.SourceSpacePath)
	if err == nil && perm.Has(PermGovern) {
		applySourceOwnerDecision(cat, &link, actor.IdentityID)
		return link
	}
	link.Status = PeerLinkPendingSource
	return link
}

func applySourceOwnerDecision(cat CatalogState, link *PeerLink, approverID string) {
	link.SourceApprovedBy = approverID
	if targetEntityAutoAccepts(cat, link.TargetEntityID) {
		link.Status = PeerLinkActive
		link.AutoAccepted = true
		return
	}
	link.Status = PeerLinkPendingTarget
}

func ModifyPeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req ModifyPeerLinkReq,
) (CatalogState, PeerLink, error) {
	if err := actor.Validate(); err != nil {
		return cat, PeerLink{}, err
	}
	normalized, err := normalizeModifyPeerLinkReq(req)
	if err != nil {
		return cat, PeerLink{}, err
	}
	link, ok := cat.PeerLinks[normalized.LinkID]
	if !ok {
		return cat, PeerLink{}, fmt.Errorf("%w: %q", ErrPeerLinkNotFound, normalized.LinkID)
	}
	if link.Status == PeerLinkRevoked {
		return cat, PeerLink{}, fmt.Errorf("%w: revoked link cannot be modified", ErrInvalidInput)
	}
	if err := validatePeerLinkEndpointsActive(cat, link); err != nil {
		return cat, PeerLink{}, err
	}
	if _, ok := cat.Spaces[normalized.EvidenceOriginSpace]; !ok {
		return cat, PeerLink{}, spaceNotFound(normalized.EvidenceOriginSpace)
	}
	if !archiveSpaceVisible(cat, normalized.EvidenceOriginSpace) {
		return cat, PeerLink{}, fmt.Errorf("%w: evidence origin space %q is archived", ErrInvalidInput, normalized.EvidenceOriginSpace)
	}
	perm, err := EffectivePermissions(cat, actor, link.SourceSpacePath)
	if err != nil {
		return cat, PeerLink{}, err
	}
	if !perm.Has(PermWrite) && !perm.Has(PermGovern) {
		return cat, PeerLink{}, fmt.Errorf("%w: %s lacks write or govern on source %q", ErrPermissionDenied, actor.IdentityID, link.SourceSpacePath)
	}
	updated := applyLinkModification(cat, link, actor, normalized, perm.Has(PermGovern))
	next := cat.Clone()
	putCatalogPeerLink(&next, updated)
	next.Generation++
	return next, updated, nil
}

func normalizeModifyPeerLinkReq(req ModifyPeerLinkReq) (ModifyPeerLinkReq, error) {
	if err := requireNonBlankFields(
		"link_id", req.LinkID,
		"predicate", req.Predicate,
		"evidence_origin_space", req.EvidenceOriginSpace,
		"evidence_claim_id", req.EvidenceClaimID,
	); err != nil {
		return ModifyPeerLinkReq{}, err
	}
	origin, err := normalizePathInput(req.EvidenceOriginSpace, "evidence_origin_space")
	if err != nil {
		return ModifyPeerLinkReq{}, err
	}
	req.EvidenceOriginSpace = origin
	return req, nil
}

func applyLinkModification(
	cat CatalogState,
	link PeerLink,
	actor protocol.CallerPrincipal,
	req ModifyPeerLinkReq,
	sourceOwner bool,
) PeerLink {
	link.Predicate = req.Predicate
	link.EvidenceOriginSpace = req.EvidenceOriginSpace
	link.EvidenceClaimID = req.EvidenceClaimID
	link.Version++
	link.LastModifiedBy = actor.IdentityID
	link.SourceApprovedBy = ""
	link.TargetReviewedBy = ""
	link.ReviewComment = ""
	link.AutoAccepted = false
	link.RevokedBySpace = ""
	link.RevokedByActor = ""
	link.RevokeReason = ""
	if sourceOwner {
		applySourceOwnerDecision(cat, &link, actor.IdentityID)
	} else {
		link.Status = PeerLinkPendingSource
	}
	return link
}

func ReviewPeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req ReviewPeerLinkReq,
) (CatalogState, PeerLink, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, PeerLink{}, err
	}
	if err := validateReviewPeerLinkReq(req); err != nil {
		return cat, PeerLink{}, err
	}
	link, ok := cat.PeerLinks[req.LinkID]
	if !ok {
		return cat, PeerLink{}, fmt.Errorf("%w: %q", ErrPeerLinkNotFound, req.LinkID)
	}
	if link.Version != req.ExpectedVersion {
		return cat, PeerLink{}, fmt.Errorf("%w: link %q version %d, expected %d", ErrStaleLinkVersion, link.LinkID, link.Version, req.ExpectedVersion)
	}
	if link.Status == PeerLinkRevoked || link.Status == PeerLinkRejected {
		return cat, PeerLink{}, fmt.Errorf("%w: link %q is %s", ErrInvalidInput, link.LinkID, link.Status)
	}
	if req.Approve {
		if err := validatePeerLinkEndpointsActive(cat, link); err != nil {
			return cat, PeerLink{}, err
		}
	}
	var updated PeerLink
	var err error
	if req.Side == PeerReviewSource {
		updated, err = reviewPeerLinkSourceSide(cat, actor, link, req)
	} else {
		updated, err = reviewPeerLinkTargetSide(cat, actor, link, req)
	}
	if err != nil {
		return cat, PeerLink{}, err
	}
	next := cat.Clone()
	putCatalogPeerLink(&next, updated)
	next.Generation++
	return next, updated, nil
}

func validateReviewPeerLinkReq(req ReviewPeerLinkReq) error {
	if err := requireNonBlankFields("link_id", req.LinkID, "comment", req.Comment); err != nil {
		return err
	}
	if !peerReviewSideValid(req.Side) {
		return fmt.Errorf("%w: side must be SOURCE or TARGET", ErrInvalidInput)
	}
	if req.ExpectedVersion == 0 {
		return fmt.Errorf("%w: expected_version is required", ErrInvalidInput)
	}
	return nil
}

func reviewPeerLinkSourceSide(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	link PeerLink,
	req ReviewPeerLinkReq,
) (PeerLink, error) {
	if link.Status != PeerLinkPendingSource {
		return PeerLink{}, fmt.Errorf("%w: link %q is not PENDING_SOURCE", ErrInvalidInput, link.LinkID)
	}
	if err := authorizeGovernance(cat, actor, link.SourceSpacePath); err != nil {
		return PeerLink{}, err
	}
	if actor.IdentityID == link.LastModifiedBy {
		return PeerLink{}, fmt.Errorf("%w: source proposer cannot self-approve", ErrPermissionDenied)
	}
	link.ReviewComment = req.Comment
	if !req.Approve {
		link.Status = PeerLinkRejected
		return link, nil
	}
	if err := validatePeerLinkEndpointsActive(cat, link); err != nil {
		return PeerLink{}, err
	}
	applySourceOwnerDecision(cat, &link, actor.IdentityID)
	return link, nil
}

func reviewPeerLinkTargetSide(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	link PeerLink,
	req ReviewPeerLinkReq,
) (PeerLink, error) {
	if link.Status != PeerLinkPendingTarget {
		return PeerLink{}, fmt.Errorf("%w: link %q is not PENDING_TARGET", ErrInvalidInput, link.LinkID)
	}
	if err := authorizeGovernance(cat, actor, link.TargetSpacePath); err != nil {
		return PeerLink{}, err
	}
	link.TargetReviewedBy = actor.IdentityID
	link.ReviewComment = req.Comment
	if !req.Approve {
		link.Status = PeerLinkRejected
		return link, nil
	}
	if err := validatePeerLinkEndpointsActive(cat, link); err != nil {
		return PeerLink{}, err
	}
	link.Status = PeerLinkActive
	link.AutoAccepted = false
	return link, nil
}

func RevokePeerLink(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	req RevokePeerLinkReq,
) (CatalogState, PeerLink, error) {
	if err := requireHumanGovernance(actor); err != nil {
		return cat, PeerLink{}, err
	}
	if err := requireNonBlankFields("link_id", req.LinkID, "reason", req.Reason); err != nil {
		return cat, PeerLink{}, err
	}
	link, ok := cat.PeerLinks[req.LinkID]
	if !ok {
		return cat, PeerLink{}, fmt.Errorf("%w: %q", ErrPeerLinkNotFound, req.LinkID)
	}
	if link.Status == PeerLinkRevoked {
		return cat, PeerLink{}, fmt.Errorf("%w: link %q already revoked", ErrInvalidInput, req.LinkID)
	}
	space, governed, err := peerGovernanceSpace(cat, actor, link)
	if err != nil {
		return cat, PeerLink{}, err
	}
	if !governed {
		return cat, PeerLink{}, fmt.Errorf("%w: %s lacks PermGovern on either link side", ErrPermissionDenied, actor.IdentityID)
	}
	link.Status = PeerLinkRevoked
	link.RevokedBySpace = space
	link.RevokedByActor = actor.IdentityID
	link.RevokeReason = req.Reason
	next := cat.Clone()
	putCatalogPeerLink(&next, link)
	next.Generation++
	return next, link, nil
}

func peerGovernanceSpace(
	cat CatalogState,
	actor protocol.CallerPrincipal,
	link PeerLink,
) (string, bool, error) {
	for _, path := range []string{link.SourceSpacePath, link.TargetSpacePath} {
		perm, err := EffectivePermissions(cat, actor, path)
		if err != nil {
			return "", false, err
		}
		if perm.Has(PermGovern) {
			return path, true, nil
		}
	}
	return "", false, nil
}

func requireNonBlankFields(pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if strings.TrimSpace(pairs[i+1]) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, pairs[i])
		}
	}
	return nil
}

func normalizePathInput(raw, field string) (string, error) {
	norm, err := NormalizeSpacePath(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrInvalidInput, field, err)
	}
	return norm, nil
}
