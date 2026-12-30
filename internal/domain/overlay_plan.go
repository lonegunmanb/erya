package domain

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type OverlayApplyPlan struct {
	Mutation         WriteMutation
	Entities         []EntityMeta
	WikiDocs         []OverlayWikiDoc
	PeerLinkProposes []ProposePeerLinkReq
	PeerLinkRevokes  []RevokePeerLinkReq
	PrincipleCards   []PrincipleCard
}

type overlayPlanBuckets struct {
	entityKinds  []TermDef
	predicates   []TermDef
	rules        []RuleDef
	principles   []PrincipleCard
	observations []Observation
	mentions     []ScopedMention
	claims       []Claim
	mentionLinks []MentionLink
	tombstones   []Tombstone
	entities     []EntityMeta
	wikiDocs     []OverlayWikiDoc
	proposes     []ProposePeerLinkReq
	revokes      []RevokePeerLinkReq
}

func BuildOverlayApplyPlan(spacePath string, baseSpace SpaceState, baseCatalog CatalogState, items map[string]OverlayItem) (OverlayApplyPlan, error) {
	if len(items) == 0 {
		return OverlayApplyPlan{}, ErrOverlayEmpty
	}
	normSpace, err := NormalizeSpacePath(spacePath)
	if err != nil {
		return OverlayApplyPlan{}, err
	}
	if err := validateOverlayBaseSpace(baseSpace, normSpace); err != nil {
		return OverlayApplyPlan{}, err
	}
	keys := slices.Sorted(maps.Keys(items))
	registeredEntities := collectOverlayRegisteredEntities(keys, items)
	buckets, err := collectOverlayPlanBuckets(keys, items, normSpace, baseCatalog, registeredEntities)
	if err != nil {
		return OverlayApplyPlan{}, err
	}
	sortOverlayPlanBuckets(&buckets)
	terms := make([]TermDef, 0, len(buckets.entityKinds)+len(buckets.predicates))
	terms = append(terms, buckets.entityKinds...)
	terms = append(terms, buckets.predicates...)
	return OverlayApplyPlan{
		Mutation: WriteMutation{
			Terms:        terms,
			Rules:        buckets.rules,
			Observations: buckets.observations,
			Mentions:     buckets.mentions,
			Claims:       buckets.claims,
			MentionLinks: buckets.mentionLinks,
			Tombstones:   buckets.tombstones,
		},
		Entities:         buckets.entities,
		WikiDocs:         buckets.wikiDocs,
		PeerLinkProposes: buckets.proposes,
		PeerLinkRevokes:  buckets.revokes,
		PrincipleCards:   buckets.principles,
	}, nil
}

func validateOverlayBaseSpace(baseSpace SpaceState, targetPath string) error {
	if baseSpace.SpacePath == "" {
		return nil
	}
	basePath, err := NormalizeSpacePath(baseSpace.SpacePath)
	if err != nil {
		return err
	}
	if basePath != targetPath {
		return fmt.Errorf("%w: base space %q does not match target %q", ErrInvalidInput, basePath, targetPath)
	}
	return nil
}

func collectOverlayRegisteredEntities(keys []string, items map[string]OverlayItem) map[string]bool {
	registered := make(map[string]bool)
	for _, key := range keys {
		item := items[key]
		if item.Kind == ItemEntityReg && item.EntityReg != nil {
			registered[item.EntityReg.EntityID] = true
		}
	}
	return registered
}

func collectOverlayPlanBuckets(
	keys []string,
	items map[string]OverlayItem,
	spacePath string,
	baseCatalog CatalogState,
	registeredEntities map[string]bool,
) (overlayPlanBuckets, error) {
	var buckets overlayPlanBuckets
	for _, key := range keys {
		if err := appendOverlayPlanItem(&buckets, key, items[key], spacePath, baseCatalog, registeredEntities); err != nil {
			return overlayPlanBuckets{}, err
		}
	}
	return buckets, nil
}

func appendOverlayPlanItem(
	buckets *overlayPlanBuckets,
	key string,
	item OverlayItem,
	spacePath string,
	baseCatalog CatalogState,
	registeredEntities map[string]bool,
) error {
	switch item.Kind {
	case ItemEntityReg:
		return appendOverlayPlanEntityReg(buckets, key, item.EntityReg, spacePath)
	case ItemWikiDoc:
		return appendOverlayPlanWikiDoc(buckets, key, item.WikiDoc, spacePath, baseCatalog, registeredEntities)
	case ItemObservation:
		return appendOverlayPlanObservation(buckets, key, item.Observation, spacePath)
	case ItemMention:
		return appendOverlayPlanMention(buckets, key, item.Mention)
	case ItemClaim:
		return appendOverlayPlanClaim(buckets, key, item.Claim)
	case ItemMentionLink:
		return appendOverlayPlanMentionLink(buckets, key, item.MentionLink)
	case ItemTombstone:
		return appendOverlayPlanTombstone(buckets, key, item.Tombstone)
	case ItemPeerLinkPropose:
		return appendOverlayPlanPropose(buckets, key, item.PeerLinkPropose, spacePath)
	case ItemPeerLinkRevoke:
		return appendOverlayPlanRevoke(buckets, key, item.PeerLinkRevoke, spacePath, baseCatalog)
	case ItemTermDef:
		return appendOverlayPlanTerm(buckets, key, item.TermDef, spacePath)
	case ItemRuleDef:
		return appendOverlayPlanRule(buckets, key, item.RuleDef, spacePath)
	case ItemPrincipleCard:
		return appendOverlayPlanPrinciple(buckets, key, item.PrincipleCard)
	default:
		return fmt.Errorf("%w: unknown overlay item kind %q", ErrInvalidInput, item.Kind)
	}
}

func appendOverlayPlanEntityReg(buckets *overlayPlanBuckets, key string, entity *EntityMeta, spacePath string) error {
	if entity == nil {
		return fmt.Errorf("%w: entity registration %q is empty", ErrInvalidInput, key)
	}
	copied := *entity
	if err := validateOverlaySpaceMatch(copied.OwnerSpacePath, spacePath, "entity owner_space_path"); err != nil {
		return err
	}
	buckets.entities = append(buckets.entities, copied)
	return nil
}

func appendOverlayPlanWikiDoc(
	buckets *overlayPlanBuckets,
	key string,
	doc *OverlayWikiDoc,
	spacePath string,
	baseCatalog CatalogState,
	registeredEntities map[string]bool,
) error {
	if doc == nil {
		return fmt.Errorf("%w: wiki doc %q is empty", ErrInvalidInput, key)
	}
	if err := validateOverlayWikiDoc(*doc, spacePath, baseCatalog, registeredEntities); err != nil {
		return err
	}
	buckets.wikiDocs = append(buckets.wikiDocs, *doc)
	return nil
}

func appendOverlayPlanObservation(buckets *overlayPlanBuckets, key string, obs *Observation, spacePath string) error {
	if obs == nil {
		return fmt.Errorf("%w: observation %q is empty", ErrInvalidInput, key)
	}
	copied := *obs
	if err := validateOverlaySpaceMatch(copied.SpacePath, spacePath, "observation space_path"); err != nil {
		return err
	}
	buckets.observations = append(buckets.observations, copied)
	return nil
}

func appendOverlayPlanMention(buckets *overlayPlanBuckets, key string, mention *ScopedMention) error {
	if mention == nil {
		return fmt.Errorf("%w: mention %q is empty", ErrInvalidInput, key)
	}
	buckets.mentions = append(buckets.mentions, *mention)
	return nil
}

func appendOverlayPlanClaim(buckets *overlayPlanBuckets, key string, claim *Claim) error {
	if claim == nil {
		return fmt.Errorf("%w: claim %q is empty", ErrInvalidInput, key)
	}
	buckets.claims = append(buckets.claims, *claim)
	return nil
}

func appendOverlayPlanMentionLink(buckets *overlayPlanBuckets, key string, link *MentionLink) error {
	if link == nil {
		return fmt.Errorf("%w: mention link %q is empty", ErrInvalidInput, key)
	}
	buckets.mentionLinks = append(buckets.mentionLinks, *link)
	return nil
}

func appendOverlayPlanTombstone(buckets *overlayPlanBuckets, key string, tombstone *Tombstone) error {
	if tombstone == nil {
		return fmt.Errorf("%w: tombstone %q is empty", ErrInvalidInput, key)
	}
	tomb := *tombstone
	if err := validateOverlayTombstone(tomb); err != nil {
		return err
	}
	buckets.tombstones = append(buckets.tombstones, tomb)
	return nil
}

func appendOverlayPlanPropose(buckets *overlayPlanBuckets, key string, req *ProposePeerLinkReq, spacePath string) error {
	if req == nil {
		return fmt.Errorf("%w: peer link proposal %q is empty", ErrInvalidInput, key)
	}
	copied := *req
	if err := validateOverlaySpaceMatch(copied.SourceSpacePath, spacePath, "peer link source_space_path"); err != nil {
		return err
	}
	buckets.proposes = append(buckets.proposes, copied)
	return nil
}

func appendOverlayPlanRevoke(
	buckets *overlayPlanBuckets,
	key string,
	req *RevokePeerLinkReq,
	spacePath string,
	baseCatalog CatalogState,
) error {
	if req == nil {
		return fmt.Errorf("%w: peer link revoke %q is empty", ErrInvalidInput, key)
	}
	copied := *req
	if err := validateOverlayPeerRevoke(copied, spacePath, baseCatalog); err != nil {
		return err
	}
	buckets.revokes = append(buckets.revokes, copied)
	return nil
}

func appendOverlayPlanTerm(buckets *overlayPlanBuckets, key string, term *TermDef, spacePath string) error {
	if term == nil {
		return fmt.Errorf("%w: term %q is empty", ErrInvalidInput, key)
	}
	cloned := cloneTermDef(*term)
	if err := validateOverlaySpaceMatch(cloned.OriginSpace, spacePath, "term origin_space"); err != nil {
		return err
	}
	switch cloned.Kind {
	case TermEntityKind:
		buckets.entityKinds = append(buckets.entityKinds, cloned)
	case TermPredicate:
		buckets.predicates = append(buckets.predicates, cloned)
	default:
		return fmt.Errorf("%w: term %q has unknown kind %q", ErrInvalidInput, cloned.Name, cloned.Kind)
	}
	return nil
}

func appendOverlayPlanRule(buckets *overlayPlanBuckets, key string, rule *RuleDef, spacePath string) error {
	if rule == nil {
		return fmt.Errorf("%w: rule %q is empty", ErrInvalidInput, key)
	}
	cloned := cloneRuleDef(*rule)
	if err := validateOverlaySpaceMatch(cloned.OriginSpace, spacePath, "rule origin_space"); err != nil {
		return err
	}
	buckets.rules = append(buckets.rules, cloned)
	return nil
}

func appendOverlayPlanPrinciple(buckets *overlayPlanBuckets, key string, card *PrincipleCard) error {
	if card == nil {
		return fmt.Errorf("%w: principle card %q is empty", ErrInvalidInput, key)
	}
	cloned := clonePrincipleCard(*card)
	if err := validatePrincipleCard(cloned); err != nil {
		return err
	}
	buckets.principles = append(buckets.principles, cloned)
	return nil
}

func sortOverlayPlanBuckets(buckets *overlayPlanBuckets) {
	slices.SortFunc(buckets.entityKinds, func(a, b TermDef) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(buckets.predicates, func(a, b TermDef) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(buckets.rules, func(a, b RuleDef) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.principles, func(a, b PrincipleCard) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.observations, func(a, b Observation) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.mentions, func(a, b ScopedMention) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.claims, func(a, b Claim) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.mentionLinks, func(a, b MentionLink) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.tombstones, func(a, b Tombstone) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.entities, func(a, b EntityMeta) int { return cmp.Compare(a.EntityID, b.EntityID) })
	slices.SortFunc(buckets.wikiDocs, func(a, b OverlayWikiDoc) int { return cmp.Compare(a.EntityID, b.EntityID) })
	slices.SortFunc(buckets.proposes, func(a, b ProposePeerLinkReq) int { return cmp.Compare(a.LinkID, b.LinkID) })
	slices.SortFunc(buckets.revokes, func(a, b RevokePeerLinkReq) int { return cmp.Compare(a.LinkID, b.LinkID) })
}

func validateOverlaySpaceMatch(rawPath, expected, field string) error {
	if strings.TrimSpace(rawPath) == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalidInput, field)
	}
	normalized, err := NormalizeSpacePath(rawPath)
	if err != nil {
		return err
	}
	if normalized != expected {
		return fmt.Errorf("%w: %s %q does not match overlay space %q", ErrInvalidInput, field, normalized, expected)
	}
	return nil
}

func overlaySpaceEquals(rawPath, normalized string) bool {
	path, err := NormalizeSpacePath(rawPath)
	return err == nil && path == normalized
}

func validateOverlayWikiDoc(doc OverlayWikiDoc, spacePath string, baseCatalog CatalogState, registeredEntities map[string]bool) error {
	if strings.TrimSpace(doc.EntityID) == "" {
		return fmt.Errorf("%w: wiki doc entity_id is required", ErrInvalidInput)
	}
	if existing, ok := baseCatalog.EntityRegistry[doc.EntityID]; ok {
		if existing.OwnerSpacePath != spacePath {
			return fmt.Errorf("%w: wiki doc entity %q belongs to space %q", ErrInvalidInput, doc.EntityID, existing.OwnerSpacePath)
		}
		if existing.Archived {
			return fmt.Errorf("%w: wiki doc entity %q is archived", ErrInvalidInput, doc.EntityID)
		}
		return nil
	}
	if !registeredEntities[doc.EntityID] {
		return fmt.Errorf("%w: wiki doc entity %q is not registered in base catalog or overlay", ErrInvalidInput, doc.EntityID)
	}
	return nil
}

func validateOverlayTombstone(tomb Tombstone) error {
	if strings.HasPrefix(strings.TrimSpace(tomb.ID), ArchiveTombstonePrefix) {
		return fmt.Errorf("%w: tombstone %q uses reserved archive prefix", ErrInvalidInput, tomb.ID)
	}
	if tomb.ArchiveBatchID != "" {
		return fmt.Errorf("%w: tombstone %q carries archive batch id", ErrInvalidInput, tomb.ID)
	}
	return nil
}

func validateOverlayPeerRevoke(req RevokePeerLinkReq, spacePath string, baseCatalog CatalogState) error {
	link, ok := baseCatalog.PeerLinks[req.LinkID]
	if !ok {
		return fmt.Errorf("%w: peer link %q not found", ErrInvalidInput, req.LinkID)
	}
	if !overlaySpaceEquals(link.SourceSpacePath, spacePath) && !overlaySpaceEquals(link.TargetSpacePath, spacePath) {
		return fmt.Errorf("%w: peer link %q does not involve space %q", ErrInvalidInput, req.LinkID, spacePath)
	}
	return nil
}

type overlaySynthesisBuckets struct {
	entityKinds  []TermDef
	predicates   []TermDef
	rules        []RuleDef
	principles   []PrincipleCard
	observations []Observation
	mentions     []ScopedMention
	claims       []Claim
	mentionLinks []MentionLink
	tombstones   []Tombstone
}

func SynthesizeOverlaySpaceState(baseSpace SpaceState, anc []OntologyLayer, items map[string]OverlayItem) (SpaceState, error) {
	next := baseSpace.Clone()
	seq := next.NextSeq
	if seq == 0 {
		seq = 1
	}
	next.NextSeq = seq + 1
	keys := slices.Sorted(maps.Keys(items))
	buckets, err := collectOverlaySynthesisBuckets(keys, items, seq)
	if err != nil {
		return SpaceState{}, err
	}
	sortOverlaySynthesisBuckets(&buckets)
	if err := applyOverlaySynthesisBuckets(&next, anc, buckets); err != nil {
		return SpaceState{}, err
	}
	onto := ResolveEffectiveOntology(anc, next.Ontology, nil, "")
	mergeMissingTerms(&onto, footprintOntology(next))
	next.Adjacency = RebuildSpaceAdjacency(onto, next)
	return next, nil
}

func collectOverlaySynthesisBuckets(keys []string, items map[string]OverlayItem, seq uint64) (overlaySynthesisBuckets, error) {
	var buckets overlaySynthesisBuckets
	for _, key := range keys {
		if err := appendOverlaySynthesisItem(&buckets, key, items[key], seq); err != nil {
			return overlaySynthesisBuckets{}, err
		}
	}
	return buckets, nil
}

func appendOverlaySynthesisItem(buckets *overlaySynthesisBuckets, key string, item OverlayItem, seq uint64) error {
	switch item.Kind {
	case ItemTermDef:
		return appendOverlaySynthesisTerm(buckets, key, item.TermDef)
	case ItemRuleDef:
		return appendOverlaySynthesisRule(buckets, key, item.RuleDef)
	case ItemPrincipleCard:
		return appendOverlaySynthesisPrinciple(buckets, key, item.PrincipleCard)
	case ItemObservation:
		return appendOverlaySynthesisObservation(buckets, key, item.Observation, seq)
	case ItemMention:
		return appendOverlaySynthesisMention(buckets, key, item.Mention, seq)
	case ItemClaim:
		return appendOverlaySynthesisClaim(buckets, key, item.Claim, seq)
	case ItemMentionLink:
		return appendOverlaySynthesisMentionLink(buckets, key, item.MentionLink, seq)
	case ItemTombstone:
		return appendOverlaySynthesisTombstone(buckets, key, item.Tombstone, seq)
	case ItemEntityReg, ItemWikiDoc, ItemPeerLinkPropose, ItemPeerLinkRevoke:
		return nil
	default:
		return fmt.Errorf("%w: unknown overlay item kind %q", ErrInvalidInput, item.Kind)
	}
}

func appendOverlaySynthesisTerm(buckets *overlaySynthesisBuckets, key string, term *TermDef) error {
	if term == nil {
		return fmt.Errorf("%w: term %q is empty", ErrInvalidInput, key)
	}
	cloned := cloneTermDef(*term)
	switch cloned.Kind {
	case TermEntityKind:
		buckets.entityKinds = append(buckets.entityKinds, cloned)
	case TermPredicate:
		buckets.predicates = append(buckets.predicates, cloned)
	default:
		return fmt.Errorf("%w: term %q has unknown kind %q", ErrInvalidInput, cloned.Name, cloned.Kind)
	}
	return nil
}

func appendOverlaySynthesisRule(buckets *overlaySynthesisBuckets, key string, rule *RuleDef) error {
	if rule == nil {
		return fmt.Errorf("%w: rule %q is empty", ErrInvalidInput, key)
	}
	buckets.rules = append(buckets.rules, cloneRuleDef(*rule))
	return nil
}

func appendOverlaySynthesisPrinciple(buckets *overlaySynthesisBuckets, key string, card *PrincipleCard) error {
	if card == nil {
		return fmt.Errorf("%w: principle card %q is empty", ErrInvalidInput, key)
	}
	cloned := clonePrincipleCard(*card)
	if err := validatePrincipleCard(cloned); err != nil {
		return err
	}
	buckets.principles = append(buckets.principles, cloned)
	return nil
}

func appendOverlaySynthesisObservation(buckets *overlaySynthesisBuckets, key string, obs *Observation, seq uint64) error {
	if obs == nil {
		return fmt.Errorf("%w: observation %q is empty", ErrInvalidInput, key)
	}
	cloned := *CloneOverlayItem(OverlayItem{Kind: ItemObservation, Observation: obs}).Observation
	cloned.Seq = seq
	buckets.observations = append(buckets.observations, cloned)
	return nil
}

func appendOverlaySynthesisMention(buckets *overlaySynthesisBuckets, key string, mention *ScopedMention, seq uint64) error {
	if mention == nil {
		return fmt.Errorf("%w: mention %q is empty", ErrInvalidInput, key)
	}
	cloned := *CloneOverlayItem(OverlayItem{Kind: ItemMention, Mention: mention}).Mention
	cloned.Seq = seq
	buckets.mentions = append(buckets.mentions, cloned)
	return nil
}

func appendOverlaySynthesisClaim(buckets *overlaySynthesisBuckets, key string, claim *Claim, seq uint64) error {
	if claim == nil {
		return fmt.Errorf("%w: claim %q is empty", ErrInvalidInput, key)
	}
	cloned := *CloneOverlayItem(OverlayItem{Kind: ItemClaim, Claim: claim}).Claim
	cloned.Seq = seq
	buckets.claims = append(buckets.claims, cloned)
	return nil
}

func appendOverlaySynthesisMentionLink(buckets *overlaySynthesisBuckets, key string, link *MentionLink, seq uint64) error {
	if link == nil {
		return fmt.Errorf("%w: mention link %q is empty", ErrInvalidInput, key)
	}
	cloned := *CloneOverlayItem(OverlayItem{Kind: ItemMentionLink, MentionLink: link}).MentionLink
	cloned.Seq = seq
	buckets.mentionLinks = append(buckets.mentionLinks, cloned)
	return nil
}

func appendOverlaySynthesisTombstone(buckets *overlaySynthesisBuckets, key string, tombstone *Tombstone, seq uint64) error {
	if tombstone == nil {
		return fmt.Errorf("%w: tombstone %q is empty", ErrInvalidInput, key)
	}
	cloned := *CloneOverlayItem(OverlayItem{Kind: ItemTombstone, Tombstone: tombstone}).Tombstone
	cloned.Seq = seq
	buckets.tombstones = append(buckets.tombstones, cloned)
	return nil
}

func sortOverlaySynthesisBuckets(buckets *overlaySynthesisBuckets) {
	slices.SortFunc(buckets.entityKinds, func(a, b TermDef) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(buckets.predicates, func(a, b TermDef) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(buckets.rules, func(a, b RuleDef) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.principles, func(a, b PrincipleCard) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.observations, func(a, b Observation) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.mentions, func(a, b ScopedMention) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.claims, func(a, b Claim) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.mentionLinks, func(a, b MentionLink) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(buckets.tombstones, func(a, b Tombstone) int { return cmp.Compare(a.ID, b.ID) })
}

func applyOverlaySynthesisBuckets(next *SpaceState, anc []OntologyLayer, buckets overlaySynthesisBuckets) error {
	var err error
	for _, term := range buckets.entityKinds {
		next.Ontology, err = RegisterTerm(anc, next.Ontology, term)
		if err != nil {
			return err
		}
	}
	for _, term := range buckets.predicates {
		next.Ontology, err = RegisterTerm(anc, next.Ontology, term)
		if err != nil {
			return err
		}
	}
	for _, rule := range buckets.rules {
		next.Ontology, err = RegisterRule(anc, next.Ontology, rule)
		if err != nil {
			return err
		}
	}
	for _, card := range buckets.principles {
		next.Ontology.Principles[card.ID] = clonePrincipleCard(card)
	}
	onto := ResolveEffectiveOntology(anc, next.Ontology, nil, "")
	for _, obs := range buckets.observations {
		if err := appendObservationInPlace(&next.Ledger, obs); err != nil {
			return err
		}
	}
	for _, mention := range buckets.mentions {
		if err := registerMentionInPlace(&next.Ledger, onto, mention); err != nil {
			return err
		}
	}
	for _, claim := range buckets.claims {
		if err := appendClaimInPlace(&next.Ledger, onto, claim); err != nil {
			return err
		}
	}
	for _, link := range buckets.mentionLinks {
		if err := appendMentionLinkInPlace(&next.Ledger, link); err != nil {
			return err
		}
	}
	for _, tomb := range buckets.tombstones {
		if err := appendTombstoneInPlace(&next.Ledger, tomb); err != nil {
			return err
		}
	}
	return nil
}
