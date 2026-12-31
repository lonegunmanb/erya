package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
)

type compileWikiEntity struct {
	entityID         string
	explicitNew      bool
	explicitAppend   bool
	surfaceText      string
	base             BaseWikiSnapshot
	hasBase          bool
	capsulesBySource map[string][]string
	sourceOrder      []string
}

type reconciledSource struct {
	specSource IngestSource
	irSource   ExtractedSource
	obsID      string
}

type resolvedEntity struct {
	entityID string
	local    bool
	isNew    bool
	archived bool
	kind     string
	meta     domain.EntityMeta
}

type ingestCompiler struct {
	spec                  IngestTaskSpec
	ir                    ExtractionIR
	baseCatalog           domain.CatalogState
	baseWikis             map[string]BaseWikiSnapshot
	workingOnto           domain.EffectiveOntology
	result                IngestCompileResult
	emittedTerms          map[string]bool
	emittedRules          map[string]bool
	scheduledRegs         map[string]bool
	entityRegMeta         map[string]domain.EntityMeta
	entityRegOrder        []string
	entities              map[string]resolvedEntity
	wikis                 map[string]*compileWikiEntity
	obsBySource           map[string]string
	sourceByID            map[string]ExtractedSource
	specSourceByID        map[string]IngestSource
	reconciledSources     []reconciledSource
	defaultVisibility     domain.Visibility
	claimSubjectsBySource map[string]map[string]bool
	emittedClaimCount     int
	emittedRelationCount  int
	wikiAppendCount       int
	seenClaimKeys         map[string]bool
	seenRelationKeys      map[string]bool
	seenMentionIDs        map[string]bool
}

// CompileExtractionIR deterministically compiles a validated extraction IR into
// overlay item operations, review comments, a summary, and statistics.
func CompileExtractionIR(spec IngestTaskSpec, ir ExtractionIR, baseCatalog domain.CatalogState, baseSpace domain.SpaceState, baseWikis map[string]BaseWikiSnapshot, ancOnto []domain.OntologyLayer) (IngestCompileResult, error) {
	normalizedSpec, err := spec.Normalize()
	if err != nil {
		return IngestCompileResult{}, err
	}
	ir = cloneExtractionIR(ir)
	effectiveOnto := domain.ResolveEffectiveOntology(ancOnto, baseSpace.Ontology, nil, "")
	if err := validateAndNormalizeExtractionIR(&ir, effectiveOnto); err != nil {
		return IngestCompileResult{}, err
	}
	reconciled, err := reconcileSources(normalizedSpec, ir)
	if err != nil {
		return IngestCompileResult{}, err
	}
	compiler := &ingestCompiler{
		spec:                  normalizedSpec,
		ir:                    ir,
		baseCatalog:           baseCatalog,
		baseWikis:             baseWikis,
		workingOnto:           cloneEffectiveOntology(effectiveOnto),
		result:                IngestCompileResult{Ops: make([]domain.OverlayItemOp, 0), ReviewComments: make([]PendingOverlayComment, 0)},
		emittedTerms:          make(map[string]bool),
		emittedRules:          make(map[string]bool),
		scheduledRegs:         make(map[string]bool),
		entityRegMeta:         make(map[string]domain.EntityMeta),
		entities:              make(map[string]resolvedEntity),
		wikis:                 make(map[string]*compileWikiEntity),
		obsBySource:           make(map[string]string),
		sourceByID:            make(map[string]ExtractedSource),
		specSourceByID:        make(map[string]IngestSource),
		reconciledSources:     reconciled,
		defaultVisibility:     domain.VisibilityInternal,
		claimSubjectsBySource: make(map[string]map[string]bool),
		seenClaimKeys:         make(map[string]bool),
		seenRelationKeys:      make(map[string]bool),
		seenMentionIDs:        make(map[string]bool),
	}
	if node, ok := baseCatalog.Spaces[normalizedSpec.SpacePath]; ok && node.DefaultObjectVisibility.Valid() {
		compiler.defaultVisibility = node.DefaultObjectVisibility
	}
	if err := compiler.run(); err != nil {
		return IngestCompileResult{}, err
	}
	return compiler.result, nil
}

func (c *ingestCompiler) run() error {
	c.compileProposals()
	c.compileObservations()
	if err := c.compileEntitiesAndMentions(); err != nil {
		return err
	}
	if err := c.compileClaims(); err != nil {
		return err
	}
	if err := c.compileRelations(); err != nil {
		return err
	}
	c.finalizeEntityRegs()
	if err := c.finalizeWikiDocs(); err != nil {
		return err
	}
	c.finalizeStatsAndSummary()
	return nil
}

func (c *ingestCompiler) compileProposals() {
	for _, term := range c.ir.ProposedTerms {
		normalized := cloneTermDef(term)
		normalized.OriginSpace = c.spec.SpacePath
		normalized.Lifecycle = domain.LifecycleActive
		if normalized.Version == 0 {
			normalized.Version = 1
		}
		c.workingOnto.Terms[normalized.Name] = normalized
		if !c.emittedTerms[normalized.Name] {
			c.emittedTerms[normalized.Name] = true
			termCopy := cloneTermDef(normalized)
			c.appendOp(domain.OverlayItem{Kind: domain.ItemTermDef, TermDef: &termCopy})
		}
		c.result.ReviewComments = append(c.result.ReviewComments, PendingOverlayComment{
			AnchorRef: "item:TERM_DEF:" + normalized.Name,
			Body:      fmt.Sprintf("Proposed new ontology term %q requires human review.", normalized.Name),
		})
		c.result.Stats.ProposedTerms++
	}
	for _, rule := range c.ir.ProposedRules {
		normalized := rule
		normalized.OriginSpace = c.spec.SpacePath
		if normalized.Version == 0 {
			normalized.Version = 1
		}
		c.workingOnto.Rules[normalized.ID] = normalized
		if !c.emittedRules[normalized.ID] {
			c.emittedRules[normalized.ID] = true
			ruleCopy := normalized
			c.appendOp(domain.OverlayItem{Kind: domain.ItemRuleDef, RuleDef: &ruleCopy})
		}
		c.result.ReviewComments = append(c.result.ReviewComments, PendingOverlayComment{
			AnchorRef: "item:RULE_DEF:" + normalized.ID,
			Body:      fmt.Sprintf("Proposed new ontology rule %q requires human review.", normalized.ID),
		})
		c.result.Stats.ProposedRules++
	}
}

func (c *ingestCompiler) compileObservations() {
	claimTimestamps := make(map[string][]domain.MediaTimestamp)
	for _, claim := range c.ir.Claims {
		claimTimestamps[claim.SourceRef] = append(claimTimestamps[claim.SourceRef], claim.Timestamps...)
	}
	for i := range c.reconciledSources {
		rec := &c.reconciledSources[i]
		src := rec.irSource
		obsID := deterministicIngestID("obs-ing-", c.spec.TaskID, "observation", src.SourceID)
		rec.obsID = obsID
		c.obsBySource[src.SourceID] = obsID
		c.sourceByID[src.SourceID] = src
		c.specSourceByID[src.SourceID] = rec.specSource
		obs := domain.Observation{
			ID:          obsID,
			SpacePath:   c.spec.SpacePath,
			SourceID:    src.SourceID,
			SourceKind:  src.SourceKind,
			Excerpt:     src.Excerpt,
			Author:      c.spec.AuthorPrincipal,
			BlobID:      src.BlobID,
			ExternalURL: src.ExternalURL,
			Timestamps:  mergeMediaTimestamps(src.Timestamps, claimTimestamps[src.SourceID]),
		}
		c.appendOp(domain.OverlayItem{Kind: domain.ItemObservation, Observation: &obs})
	}
}

func (c *ingestCompiler) compileEntitiesAndMentions() error {
	if err := c.buildEntityIndex(); err != nil {
		return err
	}
	return c.compileMentions()
}

func (c *ingestCompiler) buildEntityIndex() error {
	c.seedCatalogEntities()
	for _, ent := range c.ir.Entities {
		switch ent.Action {
		case extractedActionNewEntity:
			if err := c.applyNewEntityAction(ent); err != nil {
				return err
			}
		case extractedActionAppendExisting:
			if err := c.applyAppendExistingAction(ent); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *ingestCompiler) seedCatalogEntities() {
	for entityID, meta := range c.baseCatalog.EntityRegistry {
		owner := normalizedSpaceOwner(meta.OwnerSpacePath)
		archived := meta.Archived || (owner != "" && c.spaceArchived(owner))
		c.entities[entityID] = resolvedEntity{
			entityID: entityID,
			local:    owner == c.spec.SpacePath,
			archived: archived,
			kind:     entityKindFromMeta(meta),
			meta:     meta,
		}
	}
}

func (c *ingestCompiler) applyNewEntityAction(ent ExtractedEntity) error {
	if _, exists := c.baseCatalog.EntityRegistry[ent.EntityID]; exists {
		return fmt.Errorf("%w: NEW_ENTITY %q conflicts with an existing catalog entity", domain.ErrInvalidInput, ent.EntityID)
	}
	if _, exists := c.baseWikis[ent.EntityID]; exists {
		return fmt.Errorf("%w: NEW_ENTITY %q conflicts with an existing base wiki snapshot", domain.ErrInvalidInput, ent.EntityID)
	}
	if c.spaceArchived(c.spec.SpacePath) {
		return fmt.Errorf("%w: overlay space %q is archived", domain.ErrInvalidInput, c.spec.SpacePath)
	}
	meta := domain.EntityMeta{
		EntityID:       ent.EntityID,
		OwnerSpacePath: c.spec.SpacePath,
		Visibility:     c.defaultVisibility,
		ObjectKind:     ent.ObjectKind,
	}
	c.entities[ent.EntityID] = resolvedEntity{
		entityID: ent.EntityID,
		local:    true,
		isNew:    true,
		kind:     objectKindToEntityKind(ent.ObjectKind, ent.EntityID),
		meta:     meta,
	}
	c.scheduleEntityReg(meta)
	wiki := c.ensureWiki(ent.EntityID)
	wiki.explicitNew = true
	wiki.surfaceText = ent.SurfaceText
	return nil
}

func (c *ingestCompiler) applyAppendExistingAction(ent ExtractedEntity) error {
	resolved, ok := c.entities[ent.EntityID]
	if !ok {
		return fmt.Errorf("%w: APPEND_EXISTING entity %q has no live catalog entity", domain.ErrInvalidInput, ent.EntityID)
	}
	if resolved.isNew {
		return fmt.Errorf("%w: APPEND_EXISTING entity %q conflicts with NEW_ENTITY", domain.ErrInvalidInput, ent.EntityID)
	}
	if resolved.archived {
		return fmt.Errorf("%w: APPEND_EXISTING entity %q is archived", domain.ErrInvalidInput, ent.EntityID)
	}
	if !resolved.local {
		return fmt.Errorf("%w: APPEND_EXISTING entity %q belongs to another space", domain.ErrInvalidInput, ent.EntityID)
	}
	snapshot, ok := c.baseWikis[ent.EntityID]
	if !ok {
		return fmt.Errorf("%w: APPEND_EXISTING entity %q has no base wiki snapshot", domain.ErrInvalidInput, ent.EntityID)
	}
	if err := validateBaseWikiSnapshot(ent.EntityID, snapshot); err != nil {
		return err
	}
	if ent.ObjectKind != "" {
		resolved.kind = objectKindToEntityKind(ent.ObjectKind, ent.EntityID)
		c.entities[ent.EntityID] = resolved
	}
	wiki := c.ensureWiki(ent.EntityID)
	wiki.explicitAppend = true
	wiki.base = snapshot
	wiki.hasBase = true
	return nil
}

func (c *ingestCompiler) compileMentions() error {
	for _, ent := range c.ir.Entities {
		if ent.Action != extractedActionAmbiguousMention {
			continue
		}
		obsID, err := c.resolveMentionObsID(ent)
		if err != nil {
			return err
		}
		sortedTargets := slices.Clone(ent.PossiblySameTargets)
		slices.Sort(sortedTargets)
		mentionID := deterministicIngestID("mention:", c.spec.TaskID, "mention", ent.SurfaceText, strings.Join(sortedTargets, "\x1f"), ent.SourceRef, ent.EntityKind)
		if len(sortedTargets) == 0 && ent.EntityKind == "" {
			return fmt.Errorf("%w: ambiguous mention %q has no candidates or entity kind", domain.ErrInvalidInput, ent.SurfaceText)
		}
		entityKind, err := c.resolveMentionEntityKind(ent, sortedTargets, mentionID)
		if err != nil {
			return err
		}
		if c.seenMentionIDs[mentionID] {
			continue
		}
		c.seenMentionIDs[mentionID] = true
		mention := domain.ScopedMention{
			ID:          mentionID,
			ObsID:       obsID,
			EntityKind:  entityKind,
			SurfaceText: ent.SurfaceText,
			SurfaceOnly: true,
		}
		c.appendOp(domain.OverlayItem{Kind: domain.ItemMention, Mention: &mention})
		for _, target := range sortedTargets {
			linkID := deterministicIngestID("mlk-ing-", c.spec.TaskID, "mention_link", mentionID, target)
			link := domain.MentionLink{
				ID:             linkID,
				ObsID:          obsID,
				LeftMentionID:  mentionID,
				RightMentionID: target,
				Kind:           domain.MentionPossiblySame,
				Author:         c.spec.AuthorPrincipal,
			}
			c.appendOp(domain.OverlayItem{Kind: domain.ItemMentionLink, MentionLink: &link})
		}
		c.result.ReviewComments = append(c.result.ReviewComments, PendingOverlayComment{
			AnchorRef: "entity:" + mentionID,
			Body:      fmt.Sprintf("Ambiguous mention %q may match %s; please confirm the canonical entity.", ent.SurfaceText, strings.Join(sortedTargets, ", ")),
		})
		c.result.Stats.AmbiguousMentions++
	}
	return nil
}

func (c *ingestCompiler) resolveMentionObsID(ent ExtractedEntity) (string, error) {
	obsID := ""
	switch {
	case ent.SourceRef != "":
		obsID = c.obsBySource[ent.SourceRef]
	case len(c.reconciledSources) == 1:
		obsID = c.reconciledSources[0].obsID
	default:
		return "", fmt.Errorf("%w: ambiguous mention %q requires source_ref when multiple sources exist", domain.ErrInvalidInput, ent.SurfaceText)
	}
	if obsID == "" {
		return "", fmt.Errorf("%w: ambiguous mention %q could not resolve its observation", domain.ErrInvalidInput, ent.SurfaceText)
	}
	return obsID, nil
}

func (c *ingestCompiler) resolveMentionEntityKind(ent ExtractedEntity, sortedTargets []string, mentionID string) (string, error) {
	derivedKind := ""
	for _, target := range sortedTargets {
		if target == mentionID || target == ent.SurfaceText {
			return "", fmt.Errorf("%w: ambiguous mention %q has self target %q", domain.ErrInvalidInput, ent.SurfaceText, target)
		}
		resolved, ok := c.entities[target]
		if !ok || resolved.isNew {
			return "", fmt.Errorf("%w: ambiguous mention %q target %q is not a live catalog entity", domain.ErrInvalidInput, ent.SurfaceText, target)
		}
		if resolved.archived {
			return "", fmt.Errorf("%w: ambiguous mention %q target %q is archived", domain.ErrInvalidInput, ent.SurfaceText, target)
		}
		if derivedKind == "" {
			derivedKind = resolved.kind
		} else if derivedKind != resolved.kind {
			return "", fmt.Errorf("%w: ambiguous mention %q candidates have conflicting entity kinds", domain.ErrInvalidInput, ent.SurfaceText)
		}
	}
	entityKind := ent.EntityKind
	if entityKind == "" {
		entityKind = derivedKind
	}
	if ent.EntityKind != "" && derivedKind != "" && ent.EntityKind != derivedKind {
		return "", fmt.Errorf("%w: ambiguous mention %q declares entity kind %q but candidates have kind %q", domain.ErrInvalidInput, ent.SurfaceText, ent.EntityKind, derivedKind)
	}
	if err := c.ensureActiveEntityKind(entityKind); err != nil {
		return "", fmt.Errorf("ambiguous mention %q: %w", ent.SurfaceText, err)
	}
	return entityKind, nil
}

type claimBinding struct {
	subject       resolvedEntity
	subjectIndex  int
	argMentionIDs []string
	scalarIndexes []int
	capsuleArgs   []wikiCapsuleArg
}

func (c *ingestCompiler) compileClaims() error {
	for i, claim := range c.ir.Claims {
		if err := c.compileClaim(i, claim); err != nil {
			return err
		}
	}
	return nil
}

func (c *ingestCompiler) compileClaim(index int, claim ExtractedClaim) error {
	polarity, err := irPolarity(claim.Polarity)
	if err != nil {
		return err
	}
	term, err := c.lookupPredicateTerm(claim.Predicate)
	if err != nil {
		return fmt.Errorf("claim %d: %w", index, err)
	}
	if len(term.Roles) != len(claim.Args) {
		return fmt.Errorf("%w: claim %d predicate %q expects arity %d, got %d", domain.ErrInvalidInput, index, claim.Predicate, len(term.Roles), len(claim.Args))
	}
	binding, err := c.bindClaimArgs(index, claim, term)
	if err != nil {
		return err
	}
	claimKey := canonicalClaimKey(claim, polarity)
	if c.seenClaimKeys[claimKey] {
		return nil
	}
	c.seenClaimKeys[claimKey] = true
	claimID := deterministicIngestID("clm-ing-", c.spec.TaskID, "claim", claim.Predicate, claim.SourceRef, string(polarity), canonicalClaimArgs(claim.Args), claim.Excerpt)
	obsID := c.obsBySource[claim.SourceRef]
	if obsID == "" {
		return fmt.Errorf("%w: claim %d references source %q with no observation", domain.ErrInvalidInput, index, claim.SourceRef)
	}
	capsule := formatClaimCapsule(claim.Predicate, binding.capsuleArgs, polarity, claimID, obsID, claim.Excerpt)
	if err := c.verifyClaimCapsule(capsule, claim, claimID, obsID, polarity, binding.subjectIndex); err != nil {
		return fmt.Errorf("claim %d: %w", index, err)
	}
	domainClaim := domain.Claim{
		ID:               claimID,
		ObsID:            obsID,
		Predicate:        claim.Predicate,
		ArgMentionIDs:    binding.argMentionIDs,
		ScalarArgIndexes: binding.scalarIndexes,
		Polarity:         polarity,
		Author:           c.spec.AuthorPrincipal,
	}
	c.appendOp(domain.OverlayItem{Kind: domain.ItemClaim, Claim: &domainClaim})
	c.emittedClaimCount++
	c.recordClaimSubject(claim.SourceRef, binding.subject.entityID)
	c.addCapsule(binding.subject.entityID, claim.SourceRef, capsule)
	return nil
}

func (c *ingestCompiler) bindClaimArgs(index int, claim ExtractedClaim, term domain.TermDef) (claimBinding, error) {
	resolvedArgs := make([]resolvedEntity, len(claim.Args))
	isEntityArg := make([]bool, len(claim.Args))
	subjectIndex := -1
	for j, arg := range claim.Args {
		role := term.Roles[j]
		if isScalarRoleKind(role.EntityKind) {
			if arg.EntityID != "" {
				return claimBinding{}, fmt.Errorf("%w: claim %d predicate %q role %q expects a scalar", domain.ErrInvalidInput, index, claim.Predicate, role.Name)
			}
			continue
		}
		if arg.EntityID == "" {
			return claimBinding{}, fmt.Errorf("%w: claim %d predicate %q role %q expects an entity", domain.ErrInvalidInput, index, claim.Predicate, role.Name)
		}
		if err := c.ensureActiveEntityKind(role.EntityKind); err != nil {
			return claimBinding{}, fmt.Errorf("claim %d: %w", index, err)
		}
		resolved, err := c.resolveEntityRef(arg.EntityID)
		if err != nil {
			return claimBinding{}, fmt.Errorf("claim %d: %w", index, err)
		}
		if resolved.kind != role.EntityKind {
			return claimBinding{}, fmt.Errorf("%w: claim %d predicate %q role %q expects entity kind %q, got %q for %q", domain.ErrInvalidInput, index, claim.Predicate, role.Name, role.EntityKind, resolved.kind, arg.EntityID)
		}
		resolvedArgs[j] = resolved
		isEntityArg[j] = true
		if subjectIndex < 0 {
			subjectIndex = j
		}
	}
	if subjectIndex < 0 {
		return claimBinding{}, fmt.Errorf("%w: claim %d predicate %q must bind at least one entity subject", domain.ErrInvalidInput, index, claim.Predicate)
	}
	subject := resolvedArgs[subjectIndex]
	if !subject.local {
		return claimBinding{}, fmt.Errorf("%w: claim %d subject %q belongs to another space", domain.ErrInvalidInput, index, subject.entityID)
	}
	argMentionIDs := make([]string, len(claim.Args))
	scalarIndexes := make([]int, 0)
	capsuleArgs := make([]wikiCapsuleArg, len(claim.Args))
	for j, arg := range claim.Args {
		if isEntityArg[j] {
			argMentionIDs[j] = arg.EntityID
			if j == subjectIndex {
				capsuleArgs[j] = wikiCapsuleArg{self: true}
			} else {
				capsuleArgs[j] = wikiCapsuleArg{entityID: arg.EntityID}
			}
			continue
		}
		argMentionIDs[j] = arg.Scalar
		scalarIndexes = append(scalarIndexes, j)
		capsuleArgs[j] = wikiCapsuleArg{scalar: arg.Scalar}
	}
	return claimBinding{
		subject:       subject,
		subjectIndex:  subjectIndex,
		argMentionIDs: argMentionIDs,
		scalarIndexes: scalarIndexes,
		capsuleArgs:   capsuleArgs,
	}, nil
}

func (c *ingestCompiler) compileRelations() error {
	for i, rel := range c.ir.Relations {
		if err := c.compileRelation(i, rel); err != nil {
			return err
		}
	}
	return nil
}

func (c *ingestCompiler) compileRelation(index int, rel ExtractedRelation) error {
	polarity, err := irPolarity(rel.Polarity)
	if err != nil {
		return err
	}
	term, err := c.lookupPredicateTerm(rel.Predicate)
	if err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	if err := validateRelationTerm(index, rel.Predicate, term); err != nil {
		return err
	}
	target, targetSpace, err := c.resolveRelationTarget(rel)
	if err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	subject, err := c.resolveRelationSubject(rel)
	if err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	if err := c.validateRelationEndpoints(index, rel, term, subject, target); err != nil {
		return err
	}
	relationKey := canonicalRelationKey(rel, subject.entityID, targetSpace, polarity)
	if c.seenRelationKeys[relationKey] {
		return nil
	}
	c.seenRelationKeys[relationKey] = true
	obsID := c.obsBySource[rel.SourceRef]
	if obsID == "" {
		return fmt.Errorf("%w: relation %d references source %q with no observation", domain.ErrInvalidInput, index, rel.SourceRef)
	}
	return c.emitRelation(index, rel, polarity, subject, targetSpace, obsID)
}

func validateRelationTerm(index int, predicate string, term domain.TermDef) error {
	if len(term.Roles) != 2 {
		return fmt.Errorf("%w: relation %d predicate %q must have two roles", domain.ErrInvalidInput, index, predicate)
	}
	if isScalarRoleKind(term.Roles[0].EntityKind) || isScalarRoleKind(term.Roles[1].EntityKind) {
		return fmt.Errorf("%w: relation %d predicate %q must use entity roles", domain.ErrInvalidInput, index, predicate)
	}
	return nil
}

func (c *ingestCompiler) validateRelationEndpoints(index int, rel ExtractedRelation, term domain.TermDef, subject, target resolvedEntity) error {
	if subject.entityID == target.entityID {
		return fmt.Errorf("%w: relation %d creates a self-loop on %q", domain.ErrInvalidInput, index, subject.entityID)
	}
	left, right := subject, target
	if rel.Dir == irRelationIncoming {
		left, right = target, subject
	}
	if err := c.ensureActiveEntityKind(term.Roles[0].EntityKind); err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	if err := c.ensureActiveEntityKind(term.Roles[1].EntityKind); err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	if left.kind != term.Roles[0].EntityKind || right.kind != term.Roles[1].EntityKind {
		return fmt.Errorf("%w: relation %d predicate %q roles [%q,%q] do not match endpoints [%q,%q]", domain.ErrInvalidInput, index, rel.Predicate, term.Roles[0].EntityKind, term.Roles[1].EntityKind, left.kind, right.kind)
	}
	return nil
}

func (c *ingestCompiler) emitRelation(index int, rel ExtractedRelation, polarity domain.Polarity, subject resolvedEntity, targetSpace, obsID string) error {
	claimID := deterministicIngestID("clm-ing-", c.spec.TaskID, "relation", subject.entityID, rel.Predicate, rel.Dir, string(polarity), targetSpace, rel.TargetEntityID, rel.SourceRef, rel.Excerpt)
	linkID := relationPeerLinkID(c.spec.TaskID, c.spec.SpacePath, rel, polarity, subject.entityID, targetSpace, claimID)
	argIDs := []string{subject.entityID, rel.TargetEntityID}
	if rel.Dir == irRelationIncoming {
		argIDs = []string{rel.TargetEntityID, subject.entityID}
	}
	relationClaim := domain.Claim{
		ID:            claimID,
		ObsID:         obsID,
		Predicate:     rel.Predicate,
		ArgMentionIDs: argIDs,
		Polarity:      polarity,
		Author:        c.spec.AuthorPrincipal,
	}
	c.appendOp(domain.OverlayItem{Kind: domain.ItemClaim, Claim: &relationClaim})
	c.emittedClaimCount++
	c.emittedRelationCount++
	if linkID != "" {
		propose := domain.ProposePeerLinkReq{
			LinkID:              linkID,
			SourceSpacePath:     c.spec.SpacePath,
			SourceEntityID:      subject.entityID,
			TargetSpacePath:     targetSpace,
			TargetEntityID:      rel.TargetEntityID,
			Predicate:           rel.Predicate,
			EvidenceOriginSpace: c.spec.SpacePath,
			EvidenceClaimID:     claimID,
		}
		c.appendOp(domain.OverlayItem{Kind: domain.ItemPeerLinkPropose, PeerLinkPropose: &propose})
	}
	capsule := formatRelationCapsule(rel.Predicate, rel.Dir, rel.TargetEntityID, polarity, claimID, linkID, obsID, rel.Excerpt)
	if err := c.verifyRelationCapsule(capsule, rel, claimID, linkID, obsID, polarity); err != nil {
		return fmt.Errorf("relation %d: %w", index, err)
	}
	c.addCapsule(subject.entityID, rel.SourceRef, capsule)
	return nil
}

func relationPeerLinkID(taskID, spacePath string, rel ExtractedRelation, polarity domain.Polarity, subjectID, targetSpace, claimID string) string {
	crossSpace := targetSpace != "" && targetSpace != spacePath
	if crossSpace && rel.Dir == irRelationOutgoing && polarity == domain.PolarityPositive {
		return deterministicIngestID("lnk-ing-", taskID, "peerlink", subjectID, rel.Predicate, targetSpace, rel.TargetEntityID, claimID)
	}
	return ""
}

func (c *ingestCompiler) resolveRelationTarget(rel ExtractedRelation) (resolvedEntity, string, error) {
	targetSpace := rel.TargetSpacePath
	meta, inCatalog := c.baseCatalog.EntityRegistry[rel.TargetEntityID]
	if inCatalog {
		resolved, ok := c.entities[rel.TargetEntityID]
		if !ok {
			return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q is missing from the catalog index", domain.ErrInvalidInput, rel.TargetEntityID)
		}
		if resolved.archived {
			return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q is archived", domain.ErrInvalidInput, rel.TargetEntityID)
		}
		owner := normalizedSpaceOwner(meta.OwnerSpacePath)
		if targetSpace == "" {
			targetSpace = owner
		}
		if targetSpace == c.spec.SpacePath {
			if owner != c.spec.SpacePath {
				return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q belongs to space %q, not overlay space %q", domain.ErrInvalidInput, rel.TargetEntityID, owner, c.spec.SpacePath)
			}
			return resolved, targetSpace, nil
		}
		if owner != targetSpace {
			return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q belongs to space %q, not requested target space %q", domain.ErrInvalidInput, rel.TargetEntityID, owner, targetSpace)
		}
		spaceNode, ok := c.baseCatalog.Spaces[targetSpace]
		if !ok || spaceNode.Archived {
			return resolvedEntity{}, "", fmt.Errorf("%w: relation target space %q is missing or archived", domain.ErrInvalidInput, targetSpace)
		}
		return resolved, targetSpace, nil
	}
	if targetSpace != "" && targetSpace != c.spec.SpacePath {
		return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q is missing from remote space %q", domain.ErrInvalidInput, rel.TargetEntityID, targetSpace)
	}
	resolved, ok := c.entities[rel.TargetEntityID]
	if !ok || !resolved.isNew {
		return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q is not a live catalog entity or declared NEW_ENTITY", domain.ErrInvalidInput, rel.TargetEntityID)
	}
	if resolved.archived {
		return resolvedEntity{}, "", fmt.Errorf("%w: relation target %q is archived", domain.ErrInvalidInput, rel.TargetEntityID)
	}
	return resolved, c.spec.SpacePath, nil
}

func (c *ingestCompiler) resolveRelationSubject(rel ExtractedRelation) (resolvedEntity, error) {
	if rel.SubjectEntityID != "" {
		return c.resolveLocalEntityRef(rel.SubjectEntityID)
	}
	if subjects := c.claimSubjectsBySource[rel.SourceRef]; len(subjects) == 1 {
		for id := range subjects {
			return c.resolveLocalEntityRef(id)
		}
	} else if len(subjects) > 1 {
		return resolvedEntity{}, fmt.Errorf("%w: relation source %q has multiple claim subjects; set subject_entity_id", domain.ErrInvalidInput, rel.SourceRef)
	}
	candidates := make(map[string]bool)
	for _, ent := range c.ir.Entities {
		if ent.Action == extractedActionNewEntity || ent.Action == extractedActionAppendExisting {
			candidates[ent.EntityID] = true
		}
	}
	if len(candidates) == 0 {
		return resolvedEntity{}, fmt.Errorf("%w: relation for source %q has no resolvable local subject", domain.ErrInvalidInput, rel.SourceRef)
	}
	if len(candidates) > 1 {
		return resolvedEntity{}, fmt.Errorf("%w: relation for source %q has ambiguous local subject; set subject_entity_id", domain.ErrInvalidInput, rel.SourceRef)
	}
	for id := range candidates {
		return c.resolveLocalEntityRef(id)
	}
	return resolvedEntity{}, fmt.Errorf("%w: relation for source %q has no resolvable local subject", domain.ErrInvalidInput, rel.SourceRef)
}

func (c *ingestCompiler) resolveEntityRef(entityID string) (resolvedEntity, error) {
	resolved, ok := c.entities[entityID]
	if !ok {
		return resolvedEntity{}, fmt.Errorf("%w: unresolved entity reference %q", domain.ErrInvalidInput, entityID)
	}
	if resolved.archived {
		return resolvedEntity{}, fmt.Errorf("%w: entity reference %q is archived", domain.ErrInvalidInput, entityID)
	}
	return resolved, nil
}

func (c *ingestCompiler) resolveLocalEntityRef(entityID string) (resolvedEntity, error) {
	resolved, err := c.resolveEntityRef(entityID)
	if err != nil {
		return resolvedEntity{}, err
	}
	if !resolved.local {
		return resolvedEntity{}, fmt.Errorf("%w: entity %q belongs to another space", domain.ErrInvalidInput, entityID)
	}
	return resolved, nil
}

func (c *ingestCompiler) lookupPredicateTerm(name string) (domain.TermDef, error) {
	if term, ok := c.findWorkingTerm(name); ok {
		if term.Kind != domain.TermPredicate || term.Lifecycle != domain.LifecycleActive {
			return domain.TermDef{}, fmt.Errorf("%w: predicate %q is not an active predicate term", domain.ErrInvalidInput, name)
		}
		return term, nil
	}
	normalized := normalizeOntologyName(name)
	names := make([]string, 0, len(c.workingOnto.Terms))
	for termName := range c.workingOnto.Terms {
		names = append(names, termName)
	}
	slices.Sort(names)
	for _, termName := range names {
		term := c.workingOnto.Terms[termName]
		if normalizeOntologyName(termName) == normalized || normalizeOntologyName(term.Name) == normalized {
			return domain.TermDef{}, fmt.Errorf("%w: predicate %q conflicts with existing ontology term %q", domain.ErrInvalidInput, name, termName)
		}
	}
	return domain.TermDef{}, fmt.Errorf("%w: predicate %q is not declared in the effective ontology or proposed terms", domain.ErrInvalidInput, name)
}

func (c *ingestCompiler) findWorkingTerm(name string) (domain.TermDef, bool) {
	if term, ok := c.workingOnto.Terms[name]; ok {
		return term, true
	}
	for _, term := range c.workingOnto.Terms {
		if term.Name == name {
			return term, true
		}
	}
	return domain.TermDef{}, false
}

func (c *ingestCompiler) ensureActiveEntityKind(kind string) error {
	if isScalarRoleKind(kind) {
		return nil
	}
	if term, ok := c.findWorkingTerm(kind); ok && term.Kind == domain.TermEntityKind && term.Lifecycle == domain.LifecycleActive {
		return nil
	}
	return fmt.Errorf("%w: entity kind %q is not active in the ontology", domain.ErrInvalidInput, kind)
}

func (c *ingestCompiler) verifyClaimCapsule(capsule string, claim ExtractedClaim, claimID, obsID string, polarity domain.Polarity, subjectIndex int) error {
	arity := c.predicateArity()
	parsed, diagnostics := collab.ParseWikiMarkdown(capsule, func(predicate string) (int, bool) {
		n, ok := arity[predicate]
		return n, ok
	})
	if len(diagnostics) != 0 || len(parsed) != 1 {
		return fmt.Errorf("%w: formatted claim capsule failed parsing: %+v", domain.ErrInvalidInput, diagnostics)
	}
	primitive := parsed[0]
	if primitive.Kind != collab.PrimitiveClaim || primitive.Predicate != claim.Predicate || primitive.ClaimID != claimID ||
		primitive.ObservationID != obsID || primitive.Negative != (polarity == domain.PolarityNegative) || len(primitive.Args) != len(claim.Args) {
		return fmt.Errorf("%w: formatted claim capsule did not preserve bindings", domain.ErrInvalidInput)
	}
	for j, arg := range claim.Args {
		got := primitive.Args[j]
		if arg.EntityID != "" {
			if j == subjectIndex {
				if got.Kind != collab.PrimitiveArgSelf {
					return fmt.Errorf("%w: claim subject arg %d did not format as self", domain.ErrInvalidInput, j)
				}
				continue
			}
			if got.Kind != collab.PrimitiveArgEntity || got.Value != arg.EntityID {
				return fmt.Errorf("%w: claim entity arg %d did not roundtrip", domain.ErrInvalidInput, j)
			}
			continue
		}
		if got.Kind != collab.PrimitiveArgScalar || got.Value != arg.Scalar {
			return fmt.Errorf("%w: claim scalar arg %d did not roundtrip exactly", domain.ErrInvalidInput, j)
		}
	}
	return nil
}

func (c *ingestCompiler) verifyRelationCapsule(capsule string, rel ExtractedRelation, claimID, linkID, obsID string, polarity domain.Polarity) error {
	arity := c.predicateArity()
	parsed, diagnostics := collab.ParseWikiMarkdown(capsule, func(predicate string) (int, bool) {
		n, ok := arity[predicate]
		return n, ok
	})
	if len(diagnostics) != 0 || len(parsed) != 1 {
		return fmt.Errorf("%w: formatted relation capsule failed parsing: %+v", domain.ErrInvalidInput, diagnostics)
	}
	primitive := parsed[0]
	if primitive.Kind != collab.PrimitiveRelation || primitive.Predicate != rel.Predicate || primitive.ClaimID != claimID ||
		primitive.LinkID != linkID || primitive.ObservationID != obsID || primitive.EntityID != rel.TargetEntityID ||
		primitive.Negative != (polarity == domain.PolarityNegative) || string(primitive.Direction) != rel.Dir {
		return fmt.Errorf("%w: formatted relation capsule did not preserve bindings", domain.ErrInvalidInput)
	}
	return nil
}

func (c *ingestCompiler) scheduleEntityReg(meta domain.EntityMeta) {
	if c.scheduledRegs[meta.EntityID] {
		return
	}
	c.scheduledRegs[meta.EntityID] = true
	c.entityRegMeta[meta.EntityID] = meta
	c.entityRegOrder = append(c.entityRegOrder, meta.EntityID)
}

func (c *ingestCompiler) ensureWiki(entityID string) *compileWikiEntity {
	if wiki, ok := c.wikis[entityID]; ok {
		return wiki
	}
	wiki := &compileWikiEntity{entityID: entityID, capsulesBySource: make(map[string][]string)}
	c.wikis[entityID] = wiki
	return wiki
}

func (c *ingestCompiler) addCapsule(entityID, sourceID, capsule string) {
	wiki := c.ensureWiki(entityID)
	if _, exists := wiki.capsulesBySource[sourceID]; !exists {
		wiki.sourceOrder = append(wiki.sourceOrder, sourceID)
	}
	wiki.capsulesBySource[sourceID] = append(wiki.capsulesBySource[sourceID], capsule)
}

func (c *ingestCompiler) recordClaimSubject(sourceRef, entityID string) {
	subjects := c.claimSubjectsBySource[sourceRef]
	if subjects == nil {
		subjects = make(map[string]bool)
		c.claimSubjectsBySource[sourceRef] = subjects
	}
	subjects[entityID] = true
}

func (c *ingestCompiler) finalizeEntityRegs() {
	for _, entityID := range c.entityRegOrder {
		meta := c.entityRegMeta[entityID]
		metaCopy := meta
		c.appendOp(domain.OverlayItem{Kind: domain.ItemEntityReg, EntityReg: &metaCopy})
	}
}

func (c *ingestCompiler) finalizeWikiDocs() error {
	arity := c.predicateArity()
	entityIDs := make([]string, 0, len(c.wikis))
	for entityID := range c.wikis {
		entityIDs = append(entityIDs, entityID)
	}
	slices.Sort(entityIDs)
	for _, entityID := range entityIDs {
		if err := c.finalizeWikiDoc(entityID, c.wikis[entityID], arity); err != nil {
			return err
		}
	}
	return nil
}

func (c *ingestCompiler) predicateArity() map[string]int {
	arity := make(map[string]int, len(c.workingOnto.Terms))
	for _, term := range c.workingOnto.Terms {
		if term.Kind == domain.TermPredicate {
			arity[term.Name] = len(term.Roles)
		}
	}
	return arity
}

func (c *ingestCompiler) finalizeWikiDoc(entityID string, wiki *compileWikiEntity, arity map[string]int) error {
	baseMarkdown, baseVersion, hasBase, err := c.resolveWikiBase(entityID, wiki, arity)
	if err != nil {
		return err
	}
	baseMarkdown, err = c.appendWikiSupplements(entityID, wiki, baseMarkdown, arity)
	if err != nil {
		return err
	}
	if _, diagnostics := collab.ParseWikiMarkdown(baseMarkdown, wikiArityResolver(arity)); len(diagnostics) != 0 {
		return fmt.Errorf("%w: generated wiki for %q failed markdown validation: %+v", domain.ErrInvalidInput, entityID, diagnostics)
	}
	doc := domain.OverlayWikiDoc{
		EntityID:        entityID,
		BaseVersion:     baseVersion,
		ContentMarkdown: baseMarkdown,
	}
	c.appendOp(domain.OverlayItem{Kind: domain.ItemWikiDoc, WikiDoc: &doc})
	if hasBase {
		c.wikiAppendCount++
	}
	return nil
}

func (c *ingestCompiler) resolveWikiBase(entityID string, wiki *compileWikiEntity, arity map[string]int) (string, uint64, bool, error) {
	resolved, inIndex := c.entities[entityID]
	switch {
	case wiki.explicitNew:
		if inIndex && !resolved.isNew {
			return "", 0, false, fmt.Errorf("%w: NEW_ENTITY %q conflicts with an existing catalog entity", domain.ErrInvalidInput, entityID)
		}
		title := strings.TrimSpace(wiki.surfaceText)
		if title == "" {
			title = entityID
		}
		baseMarkdown := "# " + escapeWikiHeadingText(title) + "\n"
		parsedBase, diagnostics := collab.ParseWikiMarkdown(baseMarkdown, wikiArityResolver(arity))
		if len(diagnostics) != 0 || len(parsedBase) != 0 {
			return "", 0, false, fmt.Errorf("%w: generated wiki title for %q is not plain text: %+v", domain.ErrInvalidInput, entityID, diagnostics)
		}
		return baseMarkdown, 0, false, nil
	case inIndex && !resolved.isNew:
		if resolved.archived {
			return "", 0, false, fmt.Errorf("%w: wiki entity %q is archived", domain.ErrInvalidInput, entityID)
		}
		if !resolved.local {
			return "", 0, false, fmt.Errorf("%w: wiki entity %q belongs to another space", domain.ErrInvalidInput, entityID)
		}
		snapshot, ok := c.baseWikis[entityID]
		if !ok {
			return "", 0, false, fmt.Errorf("%w: existing wiki entity %q requires a matching base wiki snapshot", domain.ErrInvalidInput, entityID)
		}
		if err := validateBaseWikiSnapshot(entityID, snapshot); err != nil {
			return "", 0, false, err
		}
		return snapshot.ContentMarkdown, snapshot.BaseVersion, true, nil
	default:
		return "", 0, false, fmt.Errorf("%w: wiki entity %q has no live catalog entity or NEW_ENTITY declaration", domain.ErrInvalidInput, entityID)
	}
}

func (c *ingestCompiler) appendWikiSupplements(entityID string, wiki *compileWikiEntity, baseMarkdown string, arity map[string]int) (string, error) {
	if len(wiki.sourceOrder) > 0 {
		for _, sourceID := range wiki.sourceOrder {
			updated, err := AppendWikiSupplement(baseMarkdown, WikiSupplement{
				SourceLabel: c.sourceLabel(sourceID),
				Capsules:    wiki.capsulesBySource[sourceID],
			}, arity)
			if err != nil {
				return "", fmt.Errorf("wiki entity %q source %q: %w", entityID, sourceID, err)
			}
			baseMarkdown = updated
		}
		return baseMarkdown, nil
	}
	if wiki.explicitAppend {
		label := strings.TrimSpace(c.spec.BatchTitle)
		if label == "" {
			label = "ingest"
		}
		updated, err := AppendWikiSupplement(baseMarkdown, WikiSupplement{SourceLabel: label}, arity)
		if err != nil {
			return "", fmt.Errorf("wiki entity %q: %w", entityID, err)
		}
		baseMarkdown = updated
	}
	return baseMarkdown, nil
}

func wikiArityResolver(arity map[string]int) func(string) (int, bool) {
	return func(predicate string) (int, bool) {
		n, ok := arity[predicate]
		return n, ok
	}
}

func (c *ingestCompiler) sourceLabel(sourceID string) string {
	if specSrc, ok := c.specSourceByID[sourceID]; ok {
		if strings.TrimSpace(specSrc.Filename) != "" {
			return specSrc.Filename
		}
		if strings.TrimSpace(specSrc.ExternalURL) != "" {
			return specSrc.ExternalURL
		}
	}
	if src, ok := c.sourceByID[sourceID]; ok && strings.TrimSpace(src.ExternalURL) != "" {
		return src.ExternalURL
	}
	return sourceID
}

func (c *ingestCompiler) finalizeStatsAndSummary() {
	c.result.Stats.Entities = len(c.entityRegOrder)
	c.result.Stats.Observations = len(c.reconciledSources)
	c.result.Stats.Claims = c.emittedClaimCount
	c.result.Stats.Relations = c.emittedRelationCount
	c.result.Stats.WikiAppends = c.wikiAppendCount

	var summary strings.Builder
	proposalCount := c.result.Stats.ProposedTerms + c.result.Stats.ProposedRules
	unresolved := len(c.result.ReviewComments)
	if proposalCount > 0 {
		fmt.Fprintf(&summary, "⚠ 本描图含新本体/规则提议，请重点人工复核（未决疑问 %d 条；新本体提议 %d 条，新规则提议 %d 条）。\n\n", unresolved, c.result.Stats.ProposedTerms, c.result.Stats.ProposedRules)
	} else if unresolved > 0 {
		fmt.Fprintf(&summary, "⚠ 本描图含 %d 条未决疑问，请人工复核。\n\n", unresolved)
	}
	fmt.Fprintf(&summary, "抽取编译完成：来源 %d 份，观测 %d 条，实体注册 %d 个，百科追加 %d 篇，声明 %d 条，关系 %d 条，候选消歧 %d 条。\n",
		len(c.reconciledSources), c.result.Stats.Observations, c.result.Stats.Entities, c.result.Stats.WikiAppends,
		c.result.Stats.Claims, c.result.Stats.Relations, c.result.Stats.AmbiguousMentions)
	c.result.SummaryMarkdown = summary.String()
}

func (c *ingestCompiler) appendOp(item domain.OverlayItem) {
	itemCopy := domain.CloneOverlayItem(item)
	c.result.Ops = append(c.result.Ops, domain.OverlayItemOp{
		Kind:    domain.OverlayUpsert,
		ItemKey: itemCopy.ItemKey(),
		Item:    &itemCopy,
	})
}

func (c *ingestCompiler) spaceArchived(path string) bool {
	node, ok := c.baseCatalog.Spaces[path]
	return ok && node.Archived
}

func normalizedSpaceOwner(raw string) string {
	owner := strings.TrimSpace(raw)
	if owner != "" {
		if normalized, err := domain.NormalizeSpacePath(owner); err == nil {
			owner = normalized
		}
	}
	return owner
}

func validateBaseWikiSnapshot(entityID string, snapshot BaseWikiSnapshot) error {
	if snapshot.EntityID != "" && snapshot.EntityID != entityID {
		return fmt.Errorf("%w: base wiki snapshot for %q names entity %q", domain.ErrInvalidInput, entityID, snapshot.EntityID)
	}
	return nil
}

func reconcileSources(spec IngestTaskSpec, ir ExtractionIR) ([]reconciledSource, error) {
	specByID, irByID := indexSourcesByID(spec.Sources, ir.Sources)
	if len(specByID) != len(irByID) {
		return nil, fmt.Errorf("%w: extraction sources (%d) do not match task materials (%d)", domain.ErrInvalidInput, len(irByID), len(specByID))
	}
	blobOwners, urlOwners := sourceResourceOwners(spec.Sources)
	reconciled := make([]reconciledSource, 0, len(spec.Sources))
	for _, specSrc := range spec.Sources {
		irSrc, ok := irByID[specSrc.SourceID]
		if !ok {
			return nil, fmt.Errorf("%w: task material %q is missing from extraction sources", domain.ErrInvalidInput, specSrc.SourceID)
		}
		merged, err := reconcileSourceMetadata(specSrc, irSrc, blobOwners, urlOwners)
		if err != nil {
			return nil, err
		}
		reconciled = append(reconciled, reconciledSource{specSource: specSrc, irSource: merged})
	}
	for id := range irByID {
		if _, ok := specByID[id]; !ok {
			return nil, fmt.Errorf("%w: extraction source %q has no matching task material", domain.ErrInvalidInput, id)
		}
	}
	return reconciled, nil
}

func indexSourcesByID(specSources []IngestSource, irSources []ExtractedSource) (map[string]IngestSource, map[string]ExtractedSource) {
	specByID := make(map[string]IngestSource, len(specSources))
	for _, src := range specSources {
		specByID[src.SourceID] = src
	}
	irByID := make(map[string]ExtractedSource, len(irSources))
	for _, src := range irSources {
		irByID[src.SourceID] = src
	}
	return specByID, irByID
}

func sourceResourceOwners(sources []IngestSource) (map[string]string, map[string]string) {
	blobOwners := make(map[string]string)
	urlOwners := make(map[string]string)
	for _, src := range sources {
		recordUniqueResourceOwner(blobOwners, src.BlobID, src.SourceID)
		recordUniqueResourceOwner(urlOwners, src.ExternalURL, src.SourceID)
	}
	return blobOwners, urlOwners
}

func recordUniqueResourceOwner(owners map[string]string, resourceID, sourceID string) {
	if resourceID == "" {
		return
	}
	if _, exists := owners[resourceID]; !exists {
		owners[resourceID] = sourceID
		return
	}
	owners[resourceID] = ""
}

func reconcileSourceMetadata(specSrc IngestSource, irSrc ExtractedSource, blobOwners, urlOwners map[string]string) (ExtractedSource, error) {
	blobID, err := reconcileSourceResource(specSrc.SourceID, "blob_id", specSrc.BlobID, irSrc.BlobID, blobOwners)
	if err != nil {
		return ExtractedSource{}, err
	}
	externalURL, err := reconcileSourceResource(specSrc.SourceID, "external_url", specSrc.ExternalURL, irSrc.ExternalURL, urlOwners)
	if err != nil {
		return ExtractedSource{}, err
	}
	if blobID != "" && externalURL != "" {
		return ExtractedSource{}, fmt.Errorf("%w: extraction source %q has both blob_id and external_url", domain.ErrInvalidInput, specSrc.SourceID)
	}
	irSrc.BlobID = blobID
	irSrc.ExternalURL = externalURL
	return irSrc, nil
}

func reconcileSourceResource(sourceID, fieldName, specValue, irValue string, owners map[string]string) (string, error) {
	if irValue == "" {
		return specValue, nil
	}
	if specValue != "" && irValue != specValue {
		return "", fmt.Errorf("%w: extraction source %q %s %q conflicts with task material %q", domain.ErrInvalidInput, sourceID, fieldName, irValue, specValue)
	}
	if specValue == "" {
		if owner, known := owners[irValue]; known && owner != sourceID {
			return "", fmt.Errorf("%w: extraction source %q misattributes %s %q", domain.ErrInvalidInput, sourceID, fieldName, irValue)
		}
	}
	return irValue, nil
}

func cloneExtractionIR(ir ExtractionIR) ExtractionIR {
	cloned := ExtractionIR{
		Sources:       make([]ExtractedSource, len(ir.Sources)),
		Entities:      make([]ExtractedEntity, len(ir.Entities)),
		Claims:        make([]ExtractedClaim, len(ir.Claims)),
		Relations:     make([]ExtractedRelation, len(ir.Relations)),
		ProposedTerms: make([]domain.TermDef, len(ir.ProposedTerms)),
		ProposedRules: make([]domain.RuleDef, len(ir.ProposedRules)),
	}
	for i, src := range ir.Sources {
		src.Timestamps = slices.Clone(src.Timestamps)
		cloned.Sources[i] = src
	}
	for i, ent := range ir.Entities {
		ent.PossiblySameTargets = slices.Clone(ent.PossiblySameTargets)
		cloned.Entities[i] = ent
	}
	for i, claim := range ir.Claims {
		claim.Args = slices.Clone(claim.Args)
		claim.Timestamps = slices.Clone(claim.Timestamps)
		cloned.Claims[i] = claim
	}
	copy(cloned.Relations, ir.Relations)
	for i, term := range ir.ProposedTerms {
		cloned.ProposedTerms[i] = cloneTermDef(term)
	}
	copy(cloned.ProposedRules, ir.ProposedRules)
	return cloned
}

func deterministicIngestID(prefix, taskID string, parts ...string) string {
	hash := sha256.New()
	hash.Write([]byte(taskID))
	for _, part := range parts {
		hash.Write([]byte{0})
		hash.Write([]byte(part))
	}
	sum := hash.Sum(nil)
	return prefix + hex.EncodeToString(sum[:6])
}

func canonicalClaimArgs(args []ExtractedArg) string {
	var out strings.Builder
	for i, arg := range args {
		if i > 0 {
			out.WriteByte('\x1e')
		}
		if arg.EntityID != "" {
			out.WriteString("E:")
			out.WriteString(arg.EntityID)
		} else {
			out.WriteString("S:")
			out.WriteString(arg.Scalar)
		}
	}
	return out.String()
}

func canonicalClaimKey(claim ExtractedClaim, polarity domain.Polarity) string {
	return strings.Join([]string{claim.Predicate, claim.SourceRef, string(polarity), canonicalClaimArgs(claim.Args), claim.Excerpt}, "\x1f")
}

func canonicalRelationKey(rel ExtractedRelation, subjectID, targetSpace string, polarity domain.Polarity) string {
	return strings.Join([]string{subjectID, rel.Predicate, rel.Dir, string(polarity), targetSpace, rel.TargetEntityID, rel.SourceRef, rel.Excerpt}, "\x1f")
}

func cloneEffectiveOntology(onto domain.EffectiveOntology) domain.EffectiveOntology {
	cloned := domain.EffectiveOntology{
		Terms:      make(map[string]domain.TermDef, len(onto.Terms)),
		Rules:      make(map[string]domain.RuleDef, len(onto.Rules)),
		Principles: make(map[string]domain.PrincipleCard, len(onto.Principles)),
	}
	for name, term := range onto.Terms {
		cloned.Terms[name] = cloneTermDef(term)
	}
	for id, rule := range onto.Rules {
		cloned.Rules[id] = rule
	}
	for id, principle := range onto.Principles {
		cloned.Principles[id] = principle
	}
	return cloned
}

func cloneTermDef(term domain.TermDef) domain.TermDef {
	cloned := term
	cloned.Roles = slices.Clone(term.Roles)
	return cloned
}

func isScalarRoleKind(kind string) bool {
	return kind == "" || kind == "string"
}

func entityKindFromMeta(meta domain.EntityMeta) string {
	return objectKindToEntityKind(meta.ObjectKind, meta.EntityID)
}

func entityIDPrefix(entityID string) string {
	if idx := strings.IndexByte(entityID, ':'); idx > 0 {
		return entityID[:idx]
	}
	return ""
}

func objectKindToEntityKind(kind domain.ObjectKind, entityID string) string {
	switch kind {
	case domain.ObjectKindType:
		return "type"
	case domain.ObjectKindEvent:
		return "event"
	case domain.ObjectKindProcessDefinition:
		return "process_def"
	case domain.ObjectKindProcessInstance:
		return "process"
	case domain.ObjectKindEntity, "":
		if prefix := entityIDPrefix(entityID); prefix != "" {
			return prefix
		}
		return "entity"
	default:
		return string(kind)
	}
}

func mergeMediaTimestamps(groups ...[]domain.MediaTimestamp) []domain.MediaTimestamp {
	var merged []domain.MediaTimestamp
	for _, group := range groups {
		for _, ts := range group {
			if slices.Contains(merged, ts) {
				continue
			}
			merged = append(merged, ts)
		}
	}
	slices.SortFunc(merged, func(a, b domain.MediaTimestamp) int {
		if a.Label != b.Label {
			if a.Label < b.Label {
				return -1
			}
			return 1
		}
		switch {
		case a.OffsetSec < b.OffsetSec:
			return -1
		case a.OffsetSec > b.OffsetSec:
			return 1
		default:
			return 0
		}
	})
	return merged
}
