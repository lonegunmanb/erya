package domain

import (
	"fmt"
	"maps"
	"slices"
)

type OverlayRevisionDelta struct {
	OverlayRevision
	Ops []OverlayItemOp `json:"ops"`
}

func MaterializeOverlayItems(revisions []OverlayRevisionDelta, working []OverlayItemOp) (map[string]OverlayItem, error) {
	for i := 1; i < len(revisions); i++ {
		if revisions[i].Rev <= revisions[i-1].Rev {
			return nil, fmt.Errorf("%w: revision %d must be greater than %d", ErrInvalidInput, revisions[i].Rev, revisions[i-1].Rev)
		}
	}
	items := make(map[string]OverlayItem)
	for _, rev := range revisions {
		if err := applyOverlayItemOps(items, rev.Ops); err != nil {
			return nil, err
		}
	}
	if err := applyOverlayItemOps(items, working); err != nil {
		return nil, err
	}
	return items, nil
}

func applyOverlayItemOps(items map[string]OverlayItem, ops []OverlayItemOp) error {
	for _, op := range ops {
		key := op.ItemKey
		switch op.Kind {
		case OverlayUpsert:
			if op.Item == nil {
				return fmt.Errorf("%w: upsert op for %q has no item", ErrInvalidInput, key)
			}
			canonicalKey, err := overlayItemCanonicalKey(*op.Item)
			if err != nil {
				return err
			}
			if key == "" {
				key = canonicalKey
			} else if key != canonicalKey {
				return fmt.Errorf("%w: upsert key %q does not match payload key %q", ErrInvalidInput, key, canonicalKey)
			}
			items[key] = CloneOverlayItem(*op.Item)
		case OverlayDelete:
			if key == "" {
				return fmt.Errorf("%w: delete op has empty item key", ErrInvalidInput)
			}
			delete(items, key)
		default:
			return fmt.Errorf("%w: unknown overlay item op %q", ErrInvalidInput, op.Kind)
		}
	}
	return nil
}

func overlayItemCanonicalKey(item OverlayItem) (string, error) {
	if item.Kind == "" || item.overlayItemID() == "" {
		return "", fmt.Errorf("%w: overlay item has no usable identity", ErrInvalidInput)
	}
	return item.ItemKey(), nil
}

func ComputeRollbackDelta(current, target map[string]OverlayItem) []OverlayItemOp {
	keySet := make(map[string]struct{}, len(current)+len(target))
	for key := range current {
		keySet[key] = struct{}{}
	}
	for key := range target {
		keySet[key] = struct{}{}
	}
	keys := slices.Sorted(maps.Keys(keySet))
	ops := make([]OverlayItemOp, 0, len(keys))
	for _, key := range keys {
		cur, inCurrent := current[key]
		tgt, inTarget := target[key]
		switch {
		case inCurrent && !inTarget:
			ops = append(ops, OverlayItemOp{Kind: OverlayDelete, ItemKey: key})
		case !inCurrent && inTarget:
			item := CloneOverlayItem(tgt)
			ops = append(ops, OverlayItemOp{Kind: OverlayUpsert, ItemKey: key, Item: &item})
		case inCurrent && inTarget && !overlayItemsEqual(cur, tgt):
			item := CloneOverlayItem(tgt)
			ops = append(ops, OverlayItemOp{Kind: OverlayUpsert, ItemKey: key, Item: &item})
		}
	}
	return ops
}

func overlayItemsEqual(a, b OverlayItem) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ItemEntityReg:
		return overlayEntityMetaEqual(a.EntityReg, b.EntityReg)
	case ItemWikiDoc:
		return overlayWikiDocEqual(a.WikiDoc, b.WikiDoc)
	case ItemObservation:
		return overlayObservationEqual(a.Observation, b.Observation)
	case ItemClaim:
		return overlayClaimEqual(a.Claim, b.Claim)
	case ItemMention:
		return overlayMentionEqual(a.Mention, b.Mention)
	case ItemMentionLink:
		return overlayMentionLinkEqual(a.MentionLink, b.MentionLink)
	case ItemTombstone:
		return overlayTombstoneEqual(a.Tombstone, b.Tombstone)
	case ItemPeerLinkPropose:
		return overlayProposePeerLinkEqual(a.PeerLinkPropose, b.PeerLinkPropose)
	case ItemPeerLinkRevoke:
		return overlayRevokePeerLinkEqual(a.PeerLinkRevoke, b.PeerLinkRevoke)
	case ItemTermDef:
		return overlayTermDefEqual(a.TermDef, b.TermDef)
	case ItemRuleDef:
		return overlayRuleDefEqual(a.RuleDef, b.RuleDef)
	case ItemPrincipleCard:
		return overlayPrincipleCardEqual(a.PrincipleCard, b.PrincipleCard)
	default:
		return !overlayItemHasPayload(a) && !overlayItemHasPayload(b)
	}
}

func overlayItemHasPayload(item OverlayItem) bool {
	return item.EntityReg != nil || item.WikiDoc != nil || item.Observation != nil ||
		item.Claim != nil || item.Mention != nil || item.MentionLink != nil ||
		item.Tombstone != nil || item.PeerLinkPropose != nil || item.PeerLinkRevoke != nil ||
		item.TermDef != nil || item.RuleDef != nil || item.PrincipleCard != nil
}

func overlayEntityMetaEqual(a, b *EntityMeta) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.EntityID == b.EntityID &&
		a.OwnerSpacePath == b.OwnerSpacePath &&
		a.Visibility == b.Visibility &&
		a.AutoAcceptLinks == b.AutoAcceptLinks &&
		a.Archived == b.Archived &&
		a.ArchivedAtSeq == b.ArchivedAtSeq &&
		a.ArchivedBy == b.ArchivedBy &&
		a.ArchiveBatchID == b.ArchiveBatchID &&
		a.ArchiveMode == b.ArchiveMode &&
		a.ObjectKind == b.ObjectKind
}

func overlayWikiDocEqual(a, b *OverlayWikiDoc) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.EntityID == b.EntityID &&
		a.BaseVersion == b.BaseVersion &&
		a.ContentMarkdown == b.ContentMarkdown &&
		a.Summary == b.Summary &&
		a.Deleted == b.Deleted &&
		slices.Equal(a.RetractLinks, b.RetractLinks)
}

func overlayObservationEqual(a, b *Observation) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.SpacePath == b.SpacePath &&
		a.SourceID == b.SourceID &&
		a.SourceKind == b.SourceKind &&
		slices.Equal(a.CitesObsIDs, b.CitesObsIDs) &&
		a.Excerpt == b.Excerpt &&
		a.Seq == b.Seq &&
		a.Author == b.Author &&
		a.Title == b.Title &&
		a.BlobID == b.BlobID &&
		a.ExternalURL == b.ExternalURL &&
		a.MediaCategory == b.MediaCategory &&
		slices.Equal(a.Timestamps, b.Timestamps)
}

func overlayClaimEqual(a, b *Claim) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.ObsID == b.ObsID &&
		a.Predicate == b.Predicate &&
		slices.Equal(a.ArgMentionIDs, b.ArgMentionIDs) &&
		slices.Equal(a.ScalarArgIndexes, b.ScalarArgIndexes) &&
		a.Polarity == b.Polarity &&
		a.Seq == b.Seq &&
		a.Author == b.Author
}

func overlayMentionEqual(a, b *ScopedMention) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.ObsID == b.ObsID &&
		a.EntityKind == b.EntityKind &&
		a.SurfaceText == b.SurfaceText &&
		a.Seq == b.Seq
}

func overlayMentionLinkEqual(a, b *MentionLink) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.ObsID == b.ObsID &&
		a.LeftMentionID == b.LeftMentionID &&
		a.RightMentionID == b.RightMentionID &&
		a.Kind == b.Kind &&
		a.Seq == b.Seq &&
		a.Author == b.Author
}

func overlayTombstoneEqual(a, b *Tombstone) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.TargetKind == b.TargetKind &&
		a.TargetID == b.TargetID &&
		a.Reason == b.Reason &&
		a.Seq == b.Seq &&
		a.Author == b.Author &&
		a.ArchiveBatchID == b.ArchiveBatchID
}

func overlayProposePeerLinkEqual(a, b *ProposePeerLinkReq) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func overlayRevokePeerLinkEqual(a, b *RevokePeerLinkReq) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func overlayTermDefEqual(a, b *TermDef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name &&
		a.Kind == b.Kind &&
		slices.Equal(a.Roles, b.Roles) &&
		a.PublicBaseline == b.PublicBaseline &&
		a.Lifecycle == b.Lifecycle &&
		a.OriginSpace == b.OriginSpace &&
		a.BoundCaseID == b.BoundCaseID &&
		a.Version == b.Version &&
		a.Visibility == b.Visibility
}

func overlayRuleDefEqual(a, b *RuleDef) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.MangleClause == b.MangleClause &&
		a.HeadPredicate == b.HeadPredicate &&
		a.HeadArity == b.HeadArity &&
		a.WatchesInquiry == b.WatchesInquiry &&
		a.Lifecycle == b.Lifecycle &&
		a.OriginSpace == b.OriginSpace &&
		a.BoundCaseID == b.BoundCaseID &&
		a.Version == b.Version &&
		a.Telemetry == b.Telemetry &&
		a.Visibility == b.Visibility
}

func overlayPrincipleCardEqual(a, b *PrincipleCard) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.Title == b.Title &&
		slices.Equal(a.AllowedPurposes, b.AllowedPurposes) &&
		a.MaxTier == b.MaxTier &&
		a.Lifecycle == b.Lifecycle &&
		a.BoundCaseID == b.BoundCaseID &&
		a.ApprovedByUser == b.ApprovedByUser &&
		a.SourceDialogueExcerpt == b.SourceDialogueExcerpt &&
		slices.Equal(a.CounterexampleTriggers, b.CounterexampleTriggers)
}
