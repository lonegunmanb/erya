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
		obs.Timestamps = slices.Clone(obs.Timestamps)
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
		a.Excerpt == b.Excerpt && a.Author == b.Author && a.Title == b.Title &&
		a.BlobID == b.BlobID && a.ExternalURL == b.ExternalURL &&
		a.MediaCategory == b.MediaCategory && slices.Equal(a.Timestamps, b.Timestamps)
}

// ObservationPayloadEqual reports whether two observations have the same
// immutable content, ignoring actor-assigned sequence numbers.
func ObservationPayloadEqual(a, b Observation) bool {
	return evObservationPayloadEqual(a, b)
}

func evMentionPayloadEqual(a, b ScopedMention) bool {
	return a.ID == b.ID && a.ObsID == b.ObsID && a.EntityKind == b.EntityKind &&
		a.SurfaceText == b.SurfaceText && a.SurfaceOnly == b.SurfaceOnly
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
		a.Reason == b.Reason && a.Author == b.Author && a.ArchiveBatchID == b.ArchiveBatchID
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
	obs.Timestamps = slices.Clone(obs.Timestamps)
	next.Observations[obs.ID] = obs
	return next, nil
}

func appendObservationInPlace(l *SpaceLedger, obs Observation) error {
	if existing, ok := l.Observations[obs.ID]; ok {
		if evObservationPayloadEqual(existing, obs) {
			return nil
		}
		return fmt.Errorf("append observation %q: %w", obs.ID, ErrConflictingID)
	}
	if err := validateObservationPayload(obs); err != nil {
		return err
	}
	if l.Observations == nil {
		l.Observations = make(map[string]Observation)
	}
	obs.CitesObsIDs = cloneLedgerStringSlice(obs.CitesObsIDs)
	obs.Timestamps = slices.Clone(obs.Timestamps)
	l.Observations[obs.ID] = obs
	return nil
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

func registerMentionInPlace(l *SpaceLedger, onto EffectiveOntology, mention ScopedMention) error {
	if existing, ok := l.Mentions[mention.ID]; ok {
		if evMentionPayloadEqual(existing, mention) {
			return nil
		}
		return fmt.Errorf("register mention %q: %w", mention.ID, ErrConflictingID)
	}
	if err := validateMentionPayload(onto, mention); err != nil {
		return err
	}
	if err := validateMentionClaims(*l, onto, mention); err != nil {
		return err
	}
	if l.Mentions == nil {
		l.Mentions = make(map[string]ScopedMention)
	}
	l.Mentions[mention.ID] = mention
	return nil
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

func appendClaimInPlace(l *SpaceLedger, onto EffectiveOntology, claim Claim) error {
	if existing, ok := l.Claims[claim.ID]; ok {
		if evClaimPayloadEqual(existing, claim) {
			return nil
		}
		return fmt.Errorf("append claim %q: %w", claim.ID, ErrConflictingID)
	}
	scalarIndexes, err := validateClaimPayload(*l, onto, claim)
	if err != nil {
		return err
	}
	if l.Claims == nil {
		l.Claims = make(map[string]Claim)
	}
	stored := claim
	stored.ArgMentionIDs = cloneLedgerStringSlice(claim.ArgMentionIDs)
	stored.ScalarArgIndexes = slices.Clone(scalarIndexes)
	l.Claims[stored.ID] = stored
	return nil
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

func appendMentionLinkInPlace(l *SpaceLedger, link MentionLink) error {
	if existing, ok := l.MentionLinks[link.ID]; ok {
		if evMentionLinkPayloadEqual(existing, link) {
			return nil
		}
		return fmt.Errorf("append mention link %q: %w", link.ID, ErrConflictingID)
	}
	if err := validateMentionLinkPayload(link); err != nil {
		return err
	}
	if l.MentionLinks == nil {
		l.MentionLinks = make(map[string]MentionLink)
	}
	l.MentionLinks[link.ID] = link
	return nil
}

func AppendTombstone(l SpaceLedger, tombstone Tombstone) (SpaceLedger, error) {
	return appendTombstoneValidated(l, tombstone, validateTombstonePayload)
}

// AppendArchiveTombstone writes an archive-generated tombstone with validated
// provenance. Ordinary manual withdrawals must use AppendTombstone instead.
func AppendArchiveTombstone(l SpaceLedger, tombstone Tombstone) (SpaceLedger, error) {
	return appendTombstoneValidated(l, tombstone, validateArchiveTombstonePayload)
}

func appendTombstoneValidated(
	l SpaceLedger,
	tombstone Tombstone,
	validate func(Tombstone) error,
) (SpaceLedger, error) {
	if existing, ok := l.Tombstones[tombstone.ID]; ok {
		if evTombstonePayloadEqual(existing, tombstone) {
			return l, nil
		}
		return l, fmt.Errorf("append tombstone %q: %w", tombstone.ID, ErrConflictingID)
	}
	if err := validate(tombstone); err != nil {
		return l, err
	}
	next := l.Clone()
	next.Tombstones[tombstone.ID] = tombstone
	return next, nil
}

func appendTombstoneInPlace(l *SpaceLedger, tombstone Tombstone) error {
	return appendTombstoneInPlaceValidated(l, tombstone, validateTombstonePayload)
}

func appendArchiveTombstoneInPlace(l *SpaceLedger, tombstone Tombstone) error {
	return appendTombstoneInPlaceValidated(l, tombstone, validateArchiveTombstonePayload)
}

func appendTombstoneInPlaceValidated(
	l *SpaceLedger,
	tombstone Tombstone,
	validate func(Tombstone) error,
) error {
	if existing, ok := l.Tombstones[tombstone.ID]; ok {
		if evTombstonePayloadEqual(existing, tombstone) {
			return nil
		}
		return fmt.Errorf("append tombstone %q: %w", tombstone.ID, ErrConflictingID)
	}
	if err := validate(tombstone); err != nil {
		return err
	}
	if l.Tombstones == nil {
		l.Tombstones = make(map[string]Tombstone)
	}
	l.Tombstones[tombstone.ID] = tombstone
	return nil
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

type tombstoneTargetKey struct {
	kind     TombstoneTargetKind
	targetID string
}

// LedgerActivityIndex precomputes effective tombstones for a SpaceLedger at a
// fixed sequence so repeated activity checks run in O(1) instead of O(T log T).
type LedgerActivityIndex struct {
	ledger    SpaceLedger
	asOfSeq   uint64
	effective map[tombstoneTargetKey]bool
}

// NewLedgerActivityIndex builds a pure O(T) tombstone-activity index for l.
func NewLedgerActivityIndex(l SpaceLedger, asOfSeq uint64) LedgerActivityIndex {
	idx := LedgerActivityIndex{ledger: l, asOfSeq: asOfSeq}
	if len(l.Tombstones) == 0 {
		return idx
	}
	retractors := indexTombstoneRetractors(l, asOfSeq)
	memo := make(map[string]bool, len(l.Tombstones))
	idx.effective = make(map[tombstoneTargetKey]bool, len(l.Tombstones))
	for id, t := range l.Tombstones {
		if !evidenceWithinSeq(t.Seq, asOfSeq) {
			continue
		}
		if evalTombstoneEffective(l, asOfSeq, retractors, memo, id, make(map[string]bool)) {
			idx.effective[tombstoneTargetKey{kind: t.TargetKind, targetID: t.TargetID}] = true
		}
	}
	return idx
}

func indexTombstoneRetractors(l SpaceLedger, asOfSeq uint64) map[string][]string {
	retractors := make(map[string][]string)
	for id, t := range l.Tombstones {
		if evidenceWithinSeq(t.Seq, asOfSeq) && t.TargetKind == TargetTombstone {
			retractors[t.TargetID] = append(retractors[t.TargetID], id)
		}
	}
	for targetID := range retractors {
		slices.Sort(retractors[targetID])
	}
	return retractors
}

func evalTombstoneEffective(
	l SpaceLedger,
	asOfSeq uint64,
	retractors map[string][]string,
	memo map[string]bool,
	id string,
	visiting map[string]bool,
) bool {
	if len(visiting) == 0 {
		if v, ok := memo[id]; ok {
			return v
		}
	}
	t, ok := l.Tombstones[id]
	if !ok || !evidenceWithinSeq(t.Seq, asOfSeq) || visiting[id] {
		return false
	}
	visiting[id] = true
	eff := true
	for _, rid := range retractors[id] {
		if evalTombstoneEffective(l, asOfSeq, retractors, memo, rid, visiting) {
			eff = false
			break
		}
	}
	delete(visiting, id)
	if len(visiting) == 0 {
		memo[id] = eff
	}
	return eff
}

// IsObservationActive reports whether obsID is active at the indexed sequence.
func (idx LedgerActivityIndex) IsObservationActive(obsID string) bool {
	obs, ok := idx.ledger.Observations[obsID]
	if !ok || !evidenceWithinSeq(obs.Seq, idx.asOfSeq) {
		return false
	}
	return !idx.effective[tombstoneTargetKey{kind: TargetObservation, targetID: obsID}]
}

// IsClaimActive reports whether claimID is active at the indexed sequence.
func (idx LedgerActivityIndex) IsClaimActive(claimID string) bool {
	claim, ok := idx.ledger.Claims[claimID]
	if !ok || !evidenceWithinSeq(claim.Seq, idx.asOfSeq) {
		return false
	}
	if !idx.IsObservationActive(claim.ObsID) {
		return false
	}
	return !idx.effective[tombstoneTargetKey{kind: TargetClaim, targetID: claimID}]
}

// IsMentionLinkActive reports whether linkID is active at the indexed sequence.
func (idx LedgerActivityIndex) IsMentionLinkActive(linkID string) bool {
	link, ok := idx.ledger.MentionLinks[linkID]
	if !ok || !evidenceWithinSeq(link.Seq, idx.asOfSeq) {
		return false
	}
	if !idx.IsObservationActive(link.ObsID) {
		return false
	}
	return !idx.effective[tombstoneTargetKey{kind: TargetMentionLink, targetID: linkID}]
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
