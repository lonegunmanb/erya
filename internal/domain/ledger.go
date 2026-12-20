package domain

import (
	"fmt"
	"slices"
)

type SpaceLedger struct {
	Observations map[string]Observation   `json:"observations,omitempty"`
	Mentions     map[string]ScopedMention `json:"mentions,omitempty"`
	Claims       map[string]Claim         `json:"claims,omitempty"`
	MentionLinks map[string]MentionLink   `json:"mention_links,omitempty"`
	Tombstones   map[string]Tombstone     `json:"tombstones,omitempty"`
}

func NewSpaceLedger() SpaceLedger {
	return SpaceLedger{
		Observations: make(map[string]Observation),
		Mentions:     make(map[string]ScopedMention),
		Claims:       make(map[string]Claim),
		MentionLinks: make(map[string]MentionLink),
		Tombstones:   make(map[string]Tombstone),
	}
}

func (l SpaceLedger) Clone() SpaceLedger {
	out := NewSpaceLedger()
	for id, obs := range l.Observations {
		obs.CitesObsIDs = cloneLedgerStringSlice(obs.CitesObsIDs)
		out.Observations[id] = obs
	}
	for id, mention := range l.Mentions {
		out.Mentions[id] = mention
	}
	for id, claim := range l.Claims {
		claim.ArgMentionIDs = cloneLedgerStringSlice(claim.ArgMentionIDs)
		claim.ScalarArgIndexes = slices.Clone(claim.ScalarArgIndexes)
		out.Claims[id] = claim
	}
	for id, link := range l.MentionLinks {
		out.MentionLinks[id] = link
	}
	for id, tombstone := range l.Tombstones {
		out.Tombstones[id] = tombstone
	}
	return out
}

func cloneLedgerStringSlice(in []string) []string {
	if in == nil {
		return nil
	}
	return slices.Clone(in)
}

func evObservationPayloadEqual(a, b Observation) bool {
	return a.ID == b.ID && a.SpacePath == b.SpacePath && a.SourceID == b.SourceID &&
		a.SourceKind == b.SourceKind && slices.Equal(a.CitesObsIDs, b.CitesObsIDs) &&
		a.Excerpt == b.Excerpt && a.Author == b.Author
}

func evMentionPayloadEqual(a, b ScopedMention) bool {
	return a.ID == b.ID && a.ObsID == b.ObsID && a.EntityKind == b.EntityKind &&
		a.SurfaceText == b.SurfaceText && a.HoistedAnchor == b.HoistedAnchor
}

func evClaimPayloadEqual(a, b Claim) bool {
	return a.ID == b.ID && a.ObsID == b.ObsID && a.Predicate == b.Predicate &&
		slices.Equal(a.ArgMentionIDs, b.ArgMentionIDs) && a.Polarity == b.Polarity &&
		a.Author == b.Author
}

func evMentionLinkPayloadEqual(a, b MentionLink) bool {
	return a.ID == b.ID && a.ObsID == b.ObsID && a.LeftMentionID == b.LeftMentionID &&
		a.RightMentionID == b.RightMentionID && a.Kind == b.Kind && a.Author == b.Author
}

func evTombstonePayloadEqual(a, b Tombstone) bool {
	return a.ID == b.ID && a.TargetKind == b.TargetKind && a.TargetID == b.TargetID &&
		a.Reason == b.Reason && a.Author == b.Author
}

func AppendObservation(l SpaceLedger, obs Observation) (SpaceLedger, error) {
	if existing, ok := l.Observations[obs.ID]; ok {
		if evObservationPayloadEqual(existing, obs) {
			return l, nil
		}
		return l, fmt.Errorf("append observation %q: %w", obs.ID, ErrConflictingID)
	}
	if err := validateObservationPayload(obs); err != nil {
		return l, err
	}
	next := l.Clone()
	obs.CitesObsIDs = cloneLedgerStringSlice(obs.CitesObsIDs)
	next.Observations[obs.ID] = obs
	return next, nil
}

func RegisterMention(l SpaceLedger, onto EffectiveOntology, mention ScopedMention) (SpaceLedger, error) {
	if existing, ok := l.Mentions[mention.ID]; ok {
		if evMentionPayloadEqual(existing, mention) {
			return l, nil
		}
		return l, fmt.Errorf("register mention %q: %w", mention.ID, ErrConflictingID)
	}
	if err := validateMentionPayload(onto, mention); err != nil {
		return l, err
	}
	if err := validateMentionClaims(l, onto, mention); err != nil {
		return l, err
	}
	next := l.Clone()
	next.Mentions[mention.ID] = mention
	return next, nil
}

func AppendClaim(l SpaceLedger, onto EffectiveOntology, claim Claim) (SpaceLedger, error) {
	if existing, ok := l.Claims[claim.ID]; ok {
		if evClaimPayloadEqual(existing, claim) {
			return l, nil
		}
		return l, fmt.Errorf("append claim %q: %w", claim.ID, ErrConflictingID)
	}
	scalarIndexes, err := validateClaimPayload(l, onto, claim)
	if err != nil {
		return l, err
	}
	next := l.Clone()
	stored := claim
	stored.ArgMentionIDs = cloneLedgerStringSlice(claim.ArgMentionIDs)
	stored.ScalarArgIndexes = slices.Clone(scalarIndexes)
	next.Claims[stored.ID] = stored
	return next, nil
}

func AppendMentionLink(l SpaceLedger, link MentionLink) (SpaceLedger, error) {
	if existing, ok := l.MentionLinks[link.ID]; ok {
		if evMentionLinkPayloadEqual(existing, link) {
			return l, nil
		}
		return l, fmt.Errorf("append mention link %q: %w", link.ID, ErrConflictingID)
	}
	if err := validateMentionLinkPayload(link); err != nil {
		return l, err
	}
	next := l.Clone()
	next.MentionLinks[link.ID] = link
	return next, nil
}

func AppendTombstone(l SpaceLedger, tombstone Tombstone) (SpaceLedger, error) {
	if existing, ok := l.Tombstones[tombstone.ID]; ok {
		if evTombstonePayloadEqual(existing, tombstone) {
			return l, nil
		}
		return l, fmt.Errorf("append tombstone %q: %w", tombstone.ID, ErrConflictingID)
	}
	if err := validateTombstonePayload(tombstone); err != nil {
		return l, err
	}
	next := l.Clone()
	next.Tombstones[tombstone.ID] = tombstone
	return next, nil
}

func evidenceWithinSeq(seq, asOfSeq uint64) bool {
	return asOfSeq == 0 || seq <= asOfSeq
}

func ledgerSortedTombstoneIDs(l SpaceLedger, asOfSeq uint64) []string {
	ids := make([]string, 0, len(l.Tombstones))
	for id, tombstone := range l.Tombstones {
		if evidenceWithinSeq(tombstone.Seq, asOfSeq) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func ledgerTombstoneEffective(l SpaceLedger, tombstoneID string, asOfSeq uint64, visiting map[string]bool) bool {
	tombstone, ok := l.Tombstones[tombstoneID]
	if !ok || !evidenceWithinSeq(tombstone.Seq, asOfSeq) || visiting[tombstoneID] {
		return false
	}
	visiting[tombstoneID] = true
	defer delete(visiting, tombstoneID)
	for _, retractorID := range ledgerSortedTombstoneIDs(l, asOfSeq) {
		retractor := l.Tombstones[retractorID]
		if retractor.TargetKind != TargetTombstone || retractor.TargetID != tombstoneID {
			continue
		}
		if ledgerTombstoneEffective(l, retractorID, asOfSeq, visiting) {
			return false
		}
	}
	return true
}

func IsTombstoneEffective(l SpaceLedger, tombstoneID string, asOfSeq uint64) bool {
	return ledgerTombstoneEffective(l, tombstoneID, asOfSeq, make(map[string]bool))
}

func ledgerHasEffectiveTombstone(l SpaceLedger, kind TombstoneTargetKind, targetID string, asOfSeq uint64) bool {
	for _, id := range ledgerSortedTombstoneIDs(l, asOfSeq) {
		tombstone := l.Tombstones[id]
		if tombstone.TargetKind != kind || tombstone.TargetID != targetID {
			continue
		}
		if ledgerTombstoneEffective(l, id, asOfSeq, make(map[string]bool)) {
			return true
		}
	}
	return false
}

func IsObservationActive(l SpaceLedger, obsID string, asOfSeq uint64) bool {
	obs, ok := l.Observations[obsID]
	if !ok || !evidenceWithinSeq(obs.Seq, asOfSeq) {
		return false
	}
	return !ledgerHasEffectiveTombstone(l, TargetObservation, obsID, asOfSeq)
}

func IsClaimActive(l SpaceLedger, claimID string, asOfSeq uint64) bool {
	claim, ok := l.Claims[claimID]
	if !ok || !evidenceWithinSeq(claim.Seq, asOfSeq) {
		return false
	}
	if !IsObservationActive(l, claim.ObsID, asOfSeq) {
		return false
	}
	return !ledgerHasEffectiveTombstone(l, TargetClaim, claimID, asOfSeq)
}

func IsMentionLinkActive(l SpaceLedger, linkID string, asOfSeq uint64) bool {
	link, ok := l.MentionLinks[linkID]
	if !ok || !evidenceWithinSeq(link.Seq, asOfSeq) {
		return false
	}
	if !IsObservationActive(l, link.ObsID, asOfSeq) {
		return false
	}
	return !ledgerHasEffectiveTombstone(l, TargetMentionLink, linkID, asOfSeq)
}

func ResolveIndependentRoots(l SpaceLedger, obsID string, asOfSeq uint64) []string {
	if !IsObservationActive(l, obsID, asOfSeq) {
		return nil
	}
	queue := []string{obsID}
	visited := make(map[string]bool)
	roots := make(map[string]bool)
	for head := 0; head < len(queue); head++ {
		current := queue[head]
		if visited[current] {
			continue
		}
		visited[current] = true
		obs, ok := l.Observations[current]
		if !ok || !IsObservationActive(l, current, asOfSeq) {
			continue
		}
		if len(obs.CitesObsIDs) == 0 {
			if obs.SourceKind == SourceDirectRecord || obs.SourceKind == SourceFirsthandWitness {
				roots[current] = true
			}
			continue
		}
		queue = append(queue, obs.CitesObsIDs...)
	}
	if len(roots) == 0 {
		return nil
	}
	out := make([]string, 0, len(roots))
	for id := range roots {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
