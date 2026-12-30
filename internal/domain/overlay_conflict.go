package domain

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type OverlayConflictKind string

const (
	ConflictWikiVersion   OverlayConflictKind = "CONFLICT_WIKI_VERSION"
	ConflictEntityExists  OverlayConflictKind = "CONFLICT_ENTITY_EXISTS"
	ConflictLedgerID      OverlayConflictKind = "CONFLICT_LEDGER_ID"
	ConflictTargetMissing OverlayConflictKind = "CONFLICT_TARGET_MISSING"
	ConflictPeerLink      OverlayConflictKind = "CONFLICT_PEER_LINK"
	ConflictOntology      OverlayConflictKind = "CONFLICT_ONTOLOGY"
)

type OverlayConflict struct {
	Kind    OverlayConflictKind `json:"kind"`
	ItemKey string              `json:"item_key"`
	Detail  string              `json:"detail,omitempty"`
}

type OverlayDriftReport struct {
	SoftDrift bool              `json:"soft_drift"`
	Conflicts []OverlayConflict `json:"conflicts"`
}

type OverlayItemDiff struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
	Summary  string   `json:"summary"`
}

type overlayConflictContext struct {
	currentSpace        SpaceState
	currentCatalog      CatalogState
	currentWikiVersions map[string]uint64
	created             overlayCreatedTargets
}

func DetectOverlayConflicts(
	baseRevID uint64,
	currentSpace SpaceState,
	currentCatalog CatalogState,
	currentWikiVersions map[string]uint64,
	items map[string]OverlayItem,
) OverlayDriftReport {
	currentRevID := uint64(0)
	if currentSpace.NextRevID > 0 {
		currentRevID = currentSpace.NextRevID - 1
	}
	report := OverlayDriftReport{SoftDrift: currentRevID > baseRevID}
	if len(items) == 0 {
		return report
	}
	ctx := overlayConflictContext{
		currentSpace:        currentSpace,
		currentCatalog:      currentCatalog,
		currentWikiVersions: currentWikiVersions,
		created:             collectOverlayCreatedTargets(items),
	}
	keys := slices.Sorted(maps.Keys(items))
	for _, key := range keys {
		report.Conflicts = append(report.Conflicts, overlayItemConflicts(ctx, key, items[key])...)
	}
	return report
}

func overlayItemConflicts(ctx overlayConflictContext, key string, item OverlayItem) []OverlayConflict {
	switch item.Kind {
	case ItemWikiDoc:
		return overlayWikiConflicts(ctx, key, item.WikiDoc)
	case ItemEntityReg:
		return overlayEntityConflicts(ctx, key, item.EntityReg)
	case ItemObservation:
		return overlayObservationConflicts(ctx, key, item.Observation)
	case ItemMention:
		return overlayMentionConflicts(ctx, key, item.Mention)
	case ItemClaim:
		return overlayClaimConflicts(ctx, key, item.Claim)
	case ItemMentionLink:
		return overlayMentionLinkConflicts(ctx, key, item.MentionLink)
	case ItemTombstone:
		return overlayTombstoneConflicts(ctx, key, item.Tombstone)
	case ItemPeerLinkPropose:
		return overlayPeerLinkProposeConflicts(ctx, key, item.PeerLinkPropose)
	case ItemPeerLinkRevoke:
		return overlayPeerLinkRevokeConflicts(ctx, key, item.PeerLinkRevoke)
	case ItemTermDef:
		return overlayTermConflicts(ctx, key, item.TermDef)
	case ItemRuleDef:
		return overlayRuleConflicts(ctx, key, item.RuleDef)
	case ItemPrincipleCard:
		return overlayPrincipleConflicts(ctx, key, item.PrincipleCard)
	default:
		return nil
	}
}

func overlayWikiConflicts(ctx overlayConflictContext, key string, doc *OverlayWikiDoc) []OverlayConflict {
	if doc == nil {
		return nil
	}
	conflicts := make([]OverlayConflict, 0, 1+len(doc.RetractLinks))
	currentVersion := ctx.currentWikiVersions[doc.EntityID]
	if currentVersion != doc.BaseVersion {
		conflicts = append(conflicts, OverlayConflict{
			Kind:    ConflictWikiVersion,
			ItemKey: key,
			Detail:  fmt.Sprintf("wiki %q base version %d, current %d", doc.EntityID, doc.BaseVersion, currentVersion),
		})
	}
	for _, retract := range doc.RetractLinks {
		if !overlayIsClaimRetraction(retract) {
			continue
		}
		if !overlayClaimTargetAvailable(ctx.currentSpace.Ledger, retract.ClaimID, ctx.created) {
			conflicts = append(conflicts, OverlayConflict{
				Kind:    ConflictTargetMissing,
				ItemKey: key,
				Detail:  fmt.Sprintf("wiki %q retracts claim %q which is unavailable", doc.EntityID, retract.ClaimID),
			})
		}
	}
	return conflicts
}

func overlayIsClaimRetraction(link OverlayRetractLink) bool {
	if link.ClaimID == "" {
		return false
	}
	kind := strings.TrimSpace(link.Kind)
	return kind == "" || strings.EqualFold(kind, "claim")
}

func overlayEntityConflicts(ctx overlayConflictContext, key string, entity *EntityMeta) []OverlayConflict {
	if entity == nil {
		return nil
	}
	existing, ok := ctx.currentCatalog.EntityRegistry[entity.EntityID]
	if !ok {
		return nil
	}
	if existing.OwnerSpacePath == entity.OwnerSpacePath &&
		!existing.Archived &&
		existing.EffectiveObjectKind() == entity.EffectiveObjectKind() {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictEntityExists,
		ItemKey: key,
		Detail:  fmt.Sprintf("entity %q already registered", entity.EntityID),
	}}
}

func overlayObservationConflicts(ctx overlayConflictContext, key string, obs *Observation) []OverlayConflict {
	if obs == nil {
		return nil
	}
	existing, ok := ctx.currentSpace.Ledger.Observations[obs.ID]
	if !ok || evObservationPayloadEqual(existing, *obs) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictLedgerID,
		ItemKey: key,
		Detail:  fmt.Sprintf("observation %q payload differs", obs.ID),
	}}
}

func overlayMentionConflicts(ctx overlayConflictContext, key string, mention *ScopedMention) []OverlayConflict {
	if mention == nil {
		return nil
	}
	existing, ok := ctx.currentSpace.Ledger.Mentions[mention.ID]
	if !ok || evMentionPayloadEqual(existing, *mention) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictLedgerID,
		ItemKey: key,
		Detail:  fmt.Sprintf("mention %q payload differs", mention.ID),
	}}
}

func overlayClaimConflicts(ctx overlayConflictContext, key string, claim *Claim) []OverlayConflict {
	if claim == nil {
		return nil
	}
	existing, ok := ctx.currentSpace.Ledger.Claims[claim.ID]
	if !ok || evClaimPayloadEqual(existing, *claim) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictLedgerID,
		ItemKey: key,
		Detail:  fmt.Sprintf("claim %q payload differs", claim.ID),
	}}
}

func overlayMentionLinkConflicts(ctx overlayConflictContext, key string, link *MentionLink) []OverlayConflict {
	if link == nil {
		return nil
	}
	existing, ok := ctx.currentSpace.Ledger.MentionLinks[link.ID]
	if !ok || evMentionLinkPayloadEqual(existing, *link) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictLedgerID,
		ItemKey: key,
		Detail:  fmt.Sprintf("mention link %q payload differs", link.ID),
	}}
}

func overlayTombstoneConflicts(ctx overlayConflictContext, key string, tombstone *Tombstone) []OverlayConflict {
	if tombstone == nil {
		return nil
	}
	tomb := *tombstone
	conflicts := make([]OverlayConflict, 0, 2)
	if existing, ok := ctx.currentSpace.Ledger.Tombstones[tomb.ID]; ok &&
		!evTombstonePayloadEqual(existing, tomb) {
		conflicts = append(conflicts, OverlayConflict{
			Kind:    ConflictLedgerID,
			ItemKey: key,
			Detail:  fmt.Sprintf("tombstone %q payload differs", tomb.ID),
		})
	}
	if !overlayTombstoneTargetAvailable(ctx.currentSpace.Ledger, tomb, ctx.created) {
		conflicts = append(conflicts, OverlayConflict{
			Kind:    ConflictTargetMissing,
			ItemKey: key,
			Detail:  fmt.Sprintf("tombstone %q target %s %q is unavailable", tomb.ID, tomb.TargetKind, tomb.TargetID),
		})
	}
	return conflicts
}

func overlayPeerLinkProposeConflicts(ctx overlayConflictContext, key string, req *ProposePeerLinkReq) []OverlayConflict {
	if req == nil {
		return nil
	}
	if _, ok := ctx.currentCatalog.PeerLinks[req.LinkID]; !ok {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictPeerLink,
		ItemKey: key,
		Detail:  fmt.Sprintf("peer link %q already exists", req.LinkID),
	}}
}

func overlayPeerLinkRevokeConflicts(ctx overlayConflictContext, key string, req *RevokePeerLinkReq) []OverlayConflict {
	if req == nil {
		return nil
	}
	link, ok := ctx.currentCatalog.PeerLinks[req.LinkID]
	if ok && link.Status != PeerLinkRevoked {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictPeerLink,
		ItemKey: key,
		Detail:  fmt.Sprintf("peer link %q is missing or already revoked", req.LinkID),
	}}
}

func overlayTermConflicts(ctx overlayConflictContext, key string, term *TermDef) []OverlayConflict {
	if term == nil || !overlayTermConflict(ctx.currentSpace, *term) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictOntology,
		ItemKey: key,
		Detail:  fmt.Sprintf("term %q is incompatible with current ontology", term.Name),
	}}
}

func overlayRuleConflicts(ctx overlayConflictContext, key string, rule *RuleDef) []OverlayConflict {
	if rule == nil || !overlayRuleConflict(ctx.currentSpace, *rule) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictOntology,
		ItemKey: key,
		Detail:  fmt.Sprintf("rule %q is incompatible with current ontology", rule.ID),
	}}
}

func overlayPrincipleConflicts(ctx overlayConflictContext, key string, card *PrincipleCard) []OverlayConflict {
	if card == nil || !overlayPrincipleConflict(ctx.currentSpace, *card) {
		return nil
	}
	return []OverlayConflict{{
		Kind:    ConflictOntology,
		ItemKey: key,
		Detail:  fmt.Sprintf("principle card %q is protected", card.ID),
	}}
}

type overlayCreatedTargets struct {
	observations map[string]bool
	claims       map[string]bool
	mentionLinks map[string]bool
	tombstones   map[string]bool
}

func collectOverlayCreatedTargets(items map[string]OverlayItem) overlayCreatedTargets {
	created := overlayCreatedTargets{
		observations: make(map[string]bool),
		claims:       make(map[string]bool),
		mentionLinks: make(map[string]bool),
		tombstones:   make(map[string]bool),
	}
	for _, item := range items {
		switch item.Kind {
		case ItemObservation:
			if item.Observation != nil {
				created.observations[item.Observation.ID] = true
			}
		case ItemClaim:
			if item.Claim != nil {
				created.claims[item.Claim.ID] = true
			}
		case ItemMentionLink:
			if item.MentionLink != nil {
				created.mentionLinks[item.MentionLink.ID] = true
			}
		case ItemTombstone:
			if item.Tombstone != nil {
				created.tombstones[item.Tombstone.ID] = true
			}
		}
	}
	return created
}

func overlayTombstoneTargetAvailable(ledger SpaceLedger, tomb Tombstone, created overlayCreatedTargets) bool {
	switch tomb.TargetKind {
	case TargetObservation:
		return overlayCreatedTargetAvailable(created.observations[tomb.TargetID], ledger.Observations, tomb.TargetID) ||
			IsObservationActive(ledger, tomb.TargetID, 0)
	case TargetClaim:
		return overlayClaimTargetAvailable(ledger, tomb.TargetID, created)
	case TargetMentionLink:
		return overlayCreatedTargetAvailable(created.mentionLinks[tomb.TargetID], ledger.MentionLinks, tomb.TargetID) ||
			IsMentionLinkActive(ledger, tomb.TargetID, 0)
	case TargetTombstone:
		if tomb.TargetID == tomb.ID {
			return false
		}
		return overlayCreatedTargetAvailable(created.tombstones[tomb.TargetID], ledger.Tombstones, tomb.TargetID) ||
			IsTombstoneEffective(ledger, tomb.TargetID, 0)
	default:
		return false
	}
}

func overlayClaimTargetAvailable(ledger SpaceLedger, claimID string, created overlayCreatedTargets) bool {
	return overlayCreatedTargetAvailable(created.claims[claimID], ledger.Claims, claimID) ||
		IsClaimActive(ledger, claimID, 0)
}

func overlayCreatedTargetAvailable[T any](created bool, ledger map[string]T, targetID string) bool {
	if !created {
		return false
	}
	_, exists := ledger[targetID]
	return !exists
}

func overlayTermConflict(currentSpace SpaceState, proposed TermDef) bool {
	existing, ok := currentSpace.Ontology.Terms[proposed.Name]
	if !ok {
		existing, ok = footprintOntology(currentSpace).Terms[proposed.Name]
	}
	if !ok {
		return false
	}
	if existing.Kind != proposed.Kind || len(existing.Roles) != len(proposed.Roles) {
		return true
	}
	for i := range existing.Roles {
		if existing.Roles[i].Name != proposed.Roles[i].Name ||
			existing.Roles[i].EntityKind != proposed.Roles[i].EntityKind {
			return true
		}
	}
	return false
}

func overlayRuleConflict(currentSpace SpaceState, proposed RuleDef) bool {
	existing, ok := currentSpace.Ontology.Rules[proposed.ID]
	if !ok {
		existing, ok = footprintOntology(currentSpace).Rules[proposed.ID]
	}
	if !ok {
		return false
	}
	return existing.MangleClause != proposed.MangleClause ||
		existing.WatchesInquiry != proposed.WatchesInquiry ||
		existing.OriginSpace != proposed.OriginSpace
}

func overlayPrincipleConflict(currentSpace SpaceState, proposed PrincipleCard) bool {
	existing, ok := currentSpace.Ontology.Principles[proposed.ID]
	if !ok {
		existing, ok = footprintOntology(currentSpace).Principles[proposed.ID]
	}
	if !ok {
		return false
	}
	return principleLifecycleProtected(existing.Lifecycle)
}

func DiffOverlayItemMaps(from, to map[string]OverlayItem) OverlayItemDiff {
	diff := OverlayItemDiff{
		Added:    make([]string, 0),
		Modified: make([]string, 0),
		Removed:  make([]string, 0),
	}
	for key, toItem := range to {
		fromItem, ok := from[key]
		switch {
		case !ok:
			diff.Added = append(diff.Added, key)
		case !overlayItemsEqual(fromItem, toItem):
			diff.Modified = append(diff.Modified, key)
		}
	}
	for key := range from {
		if _, ok := to[key]; !ok {
			diff.Removed = append(diff.Removed, key)
		}
	}
	slices.Sort(diff.Added)
	slices.Sort(diff.Modified)
	slices.Sort(diff.Removed)
	diff.Summary = fmt.Sprintf("+%d ~%d -%d", len(diff.Added), len(diff.Modified), len(diff.Removed))
	return diff
}
