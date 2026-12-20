package domain

import (
	"fmt"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type HoistEntityReq struct {
	CanonicalEntityID string   `json:"canonical_entity_id"`
	GlobalAnchorID    string   `json:"global_anchor_id"`
	SelectedClaimIDs  []string `json:"selected_claim_ids,omitempty"`
	Summary           string   `json:"summary"`
}

type HoistResult struct {
	Outcome         ApplyOutcome     `json:"outcome"`
	AncestorPending *PendingRevision `json:"ancestor_pending,omitempty"`
	ExportedFacts   []BaselineFact   `json:"exported_facts,omitempty"`
}

func BuildChildBaselineSnapshot(ancestorOntologies []OntologyLayer, ancestor SpaceState) ([]BaselineFact, error) {
	onto := ResolveEffectiveOntology(ancestorOntologies, ancestor.Ontology, nil, "")
	nativeBaseline := make([]BaselineFact, 0, len(ancestor.InheritedBaseline))
	for _, fact := range ancestor.InheritedBaseline {
		if _, ok := onto.Terms[fact.Predicate]; !ok {
			continue
		}
		nativeBaseline = append(nativeBaseline, withBaselineRoleMetadata(onto, fact))
	}
	snap, err := EvaluateSpace(onto, cloneBaselineFacts(nativeBaseline), ancestor.Ledger, EvalOptions{})
	if err != nil {
		return nil, err
	}
	out, index := make([]BaselineFact, 0), make(map[string]int)
	for _, fact := range nativeBaseline {
		mergeBaselineFact(&out, index, fact)
	}
	anchors := collectHoistedAnchors(ancestor.Ledger)
	for _, fact := range snap.OrderedFacts {
		if fact.Status != StatusSupported || !baselineFactExportable(onto, fact, anchors) {
			continue
		}
		exported := BaselineFact{
			Predicate:   fact.Predicate,
			Args:        slices.Clone(fact.Args),
			RootObsIDs:  slices.Clone(fact.SupportingRootObsIDs),
			OriginSpace: ancestor.SpacePath,
		}
		mergeBaselineFact(&out, index, withBaselineRoleMetadata(onto, exported))
	}
	sortBaselineFacts(out)
	return out, nil
}

func prepareHoistMutation(
	cat CatalogState,
	child SpaceState,
	ancestor SpaceState,
	principal protocol.CallerPrincipal,
	req HoistEntityReq,
) (WriteMutation, []string, error) {
	if err := validateHoistTarget(child.SpacePath, ancestor.SpacePath); err != nil {
		return WriteMutation{}, nil, err
	}
	if err := validateHoistRequest(req); err != nil {
		return WriteMutation{}, nil, err
	}
	if err := checkHoistRestrictedFootprints(cat, req.CanonicalEntityID, principal); err != nil {
		return WriteMutation{}, nil, err
	}
	if err := checkHoistEntryGate(cat, child, principal); err != nil {
		return WriteMutation{}, nil, err
	}
	mentions := ResolveCanonicalMentions(child.Ledger, 0)
	members, canonical, err := resolveHoistCluster(child.Ledger, mentions, req.CanonicalEntityID)
	if err != nil {
		return WriteMutation{}, nil, err
	}
	entityKind, surface, err := hoistMentionIdentity(child.Ledger, req.CanonicalEntityID, members, req.GlobalAnchorID)
	if err != nil {
		return WriteMutation{}, nil, err
	}
	mut, err := buildHoistMutation(
		child, ancestor.SpacePath, ancestor.Ledger, req, members,
		canonical, entityKind, surface, mentions, principal,
	)
	if err != nil {
		return WriteMutation{}, nil, err
	}
	return mut, members, nil
}

// BuildHoistAncestorMutation builds the ancestor-space WriteMutation for a hoist
// after validating the hoist target, request shape, and entry gates.
func BuildHoistAncestorMutation(
	cat CatalogState,
	child SpaceState,
	ancestor SpaceState,
	principal protocol.CallerPrincipal,
	req HoistEntityReq,
) (WriteMutation, error) {
	mut, _, err := prepareHoistMutation(cat, child, ancestor, principal, req)
	return mut, err
}

func PlanAndApplyHoist(
	cat CatalogState,
	ancestorParentOntologies []OntologyLayer,
	child SpaceState,
	ancestor SpaceState,
	principal protocol.CallerPrincipal,
	req HoistEntityReq,
) (SpaceState, SpaceState, HoistResult, error) {
	mut, members, err := prepareHoistMutation(cat, child, ancestor, principal, req)
	if err != nil {
		return child, ancestor, HoistResult{}, err
	}
	nextAncestor, applyRes, err := ApplySpaceMutation(
		cat, ancestorParentOntologies, ancestor, principal, "", req.Summary, mut,
	)
	if err != nil {
		return child, ancestor, HoistResult{}, err
	}
	if applyRes.Outcome == OutcomeQueuedForReview {
		attachHoistPendingOrigin(&nextAncestor, applyRes.Pending, child.SpacePath)
		return child, nextAncestor, HoistResult{
			Outcome:         OutcomeQueuedForReview,
			AncestorPending: applyRes.Pending,
		}, nil
	}
	nextChild := child.Clone()
	applyHoistAnchorToChild(&nextChild, members, req.GlobalAnchorID)
	exported, err := BuildChildBaselineSnapshot(ancestorParentOntologies, nextAncestor)
	if err != nil {
		return child, ancestor, HoistResult{}, err
	}
	nextChild.InheritedBaseline = mergeChildBaseline(
		ancestor.SpacePath, child.SpacePath, exported, child.InheritedBaseline,
	)
	nextAncestor.Adjacency = RebuildSpaceAdjacency(
		ResolveEffectiveOntology(ancestorParentOntologies, nextAncestor.Ontology, nil, ""), nextAncestor,
	)
	childOnto := footprintOntology(nextChild)
	destOnto := ResolveEffectiveOntology(ancestorParentOntologies, nextAncestor.Ontology, nil, "")
	mergeMissingTerms(&destOnto, footprintOntology(nextAncestor))
	mergeMissingTerms(&childOnto, destOnto)
	nextChild.Adjacency = RebuildSpaceAdjacency(childOnto, nextChild)
	return nextChild, nextAncestor, HoistResult{
		Outcome:       applyRes.Outcome,
		ExportedFacts: cloneBaselineFacts(exported),
	}, nil
}

func validateHoistTarget(childPath, ancestorPath string) error {
	if childPath == ancestorPath || IsStrictAncestor(childPath, ancestorPath) {
		return fmt.Errorf("%w: child %q ancestor %q", ErrDemotionForbidden, childPath, ancestorPath)
	}
	if !IsStrictAncestor(ancestorPath, childPath) {
		return fmt.Errorf("%w: child %q ancestor %q", ErrInvalidHoistTarget, childPath, ancestorPath)
	}
	return nil
}

func validateHoistRequest(req HoistEntityReq) error {
	if evidenceIsBlank(req.CanonicalEntityID) || evidenceIsBlank(req.Summary) ||
		!isValidScopedMentionID(req.GlobalAnchorID) {
		return fmt.Errorf("%w: missing or malformed hoist request", ErrInvalidHoistTarget)
	}
	return nil
}

func checkHoistRestrictedFootprints(
	cat CatalogState,
	entityID string,
	principal protocol.CallerPrincipal,
) error {
	for _, footprint := range cat.EntityFootprints[entityID] {
		perm, err := EffectivePermissions(cat, principal, footprint.SpacePath)
		if err != nil || !perm.Has(PermRead) {
			return fmt.Errorf("%w: hoist entity has inaccessible references", ErrPermissionDenied)
		}
	}
	return nil
}

func checkHoistEntryGate(cat CatalogState, child SpaceState, principal protocol.CallerPrincipal) error {
	if err := authorizeHoistSource(cat, child.SpacePath, principal); err != nil {
		return err
	}
	if principal.Kind != protocol.PrincipalAgent {
		return nil
	}
	mode, err := EffectiveAgentMode(cat, child.SpacePath)
	if err != nil {
		return err
	}
	if mode == AgentModeReadOnly {
		return fmt.Errorf("%w: child %q", ErrAgentModeReadOnly, child.SpacePath)
	}
	return nil
}

func attachHoistPendingOrigin(
	nextAncestor *SpaceState,
	pending *PendingRevision,
	fromSpace string,
) {
	if pending == nil {
		return
	}
	pending.FromSpace = fromSpace
	if pending.Hoist == nil {
		pending.Hoist = &PendingHoist{FromSpace: fromSpace}
	}
	pending.Hoist.FromSpace = fromSpace
	for i := range nextAncestor.PendingQueue {
		if nextAncestor.PendingQueue[i].ID != pending.ID {
			continue
		}
		item := nextAncestor.PendingQueue[i]
		item.FromSpace = fromSpace
		if item.Hoist == nil {
			item.Hoist = &PendingHoist{}
		}
		item.Hoist.FromSpace = fromSpace
		nextAncestor.PendingQueue[i] = item
		return
	}
}

// AttachQueuedHoist persists hoist provenance on a queued ancestor pending revision.
func AttachQueuedHoist(state *SpaceState, result *ApplyResult, meta PendingHoist) {
	if state == nil || result == nil || result.Pending == nil {
		return
	}
	pendingID := result.Pending.ID
	updated := clonePendingRevision(*result.Pending)
	updated.FromSpace = meta.FromSpace
	metaCopy := meta
	updated.Hoist = &metaCopy
	*result.Pending = updated
	for i := range state.PendingQueue {
		if state.PendingQueue[i].ID != pendingID {
			continue
		}
		state.PendingQueue[i] = clonePendingRevision(updated)
		return
	}
}

func authorizeHoistSource(cat CatalogState, sourcePath string, principal protocol.CallerPrincipal) error {
	perm, err := EffectivePermissions(cat, principal, sourcePath)
	if err != nil {
		return err
	}
	if !perm.Has(PermRead) || !perm.Has(PermWrite) {
		return fmt.Errorf("%w: %s lacks source read/write permission on %q", ErrPermissionDenied, principal.IdentityID, sourcePath)
	}
	return nil
}

func resolveHoistCluster(
	ledger SpaceLedger,
	mentions MentionResolution,
	entityID string,
) ([]string, string, error) {
	canonical, members, ok := hoistResolveExistingCluster(ledger, mentions, entityID)
	if !ok {
		return nil, "", fmt.Errorf("%w: canonical entity %q not found", ErrInvalidMention, entityID)
	}
	if len(members) == 0 {
		members = []string{entityID}
	}
	if !slices.Contains(members, entityID) {
		members = append(members, entityID)
	}
	slices.Sort(members)
	return slices.Compact(members), canonical, nil
}

func hoistResolveExistingCluster(
	ledger SpaceLedger,
	mentions MentionResolution,
	entityID string,
) (string, []string, bool) {
	if members, ok := mentions.ClusterMembers[entityID]; ok && len(members) > 0 {
		return entityID, slices.Clone(members), true
	}
	if canonical, ok := mentions.CanonicalByMention[entityID]; ok && canonical != "" {
		return canonical, slices.Clone(mentions.ClusterMembers[canonical]), true
	}
	for _, key := range sortedClusterKeys(mentions.ClusterMembers) {
		if slices.Contains(mentions.ClusterMembers[key], entityID) {
			return key, slices.Clone(mentions.ClusterMembers[key]), true
		}
	}
	if _, exists := ledger.Mentions[entityID]; exists {
		return entityID, []string{entityID}, true
	}
	for _, id := range sortedMentionIDs(ledger) {
		if ledger.Mentions[id].HoistedAnchor == entityID {
			return entityID, hoistAnchorMembers(ledger, entityID), true
		}
	}
	return "", nil, false
}

func hoistAnchorMembers(ledger SpaceLedger, anchor string) []string {
	members := make([]string, 0)
	for _, id := range sortedMentionIDs(ledger) {
		if ledger.Mentions[id].HoistedAnchor == anchor {
			members = append(members, id)
		}
	}
	return members
}

func hoistMentionIdentity(
	ledger SpaceLedger,
	entityID string,
	members []string,
	fallback string,
) (string, string, error) {
	if mention, ok := ledger.Mentions[entityID]; ok && !evidenceIsBlank(mention.EntityKind) {
		return mention.EntityKind, hoistSurfaceText(mention, fallback), nil
	}
	for _, id := range members {
		if mention, ok := ledger.Mentions[id]; ok && !evidenceIsBlank(mention.EntityKind) {
			return mention.EntityKind, hoistSurfaceText(mention, fallback), nil
		}
	}
	return "", "", fmt.Errorf("%w: canonical entity %q has no scoped mention", ErrInvalidMention, entityID)
}

func hoistSurfaceText(mention ScopedMention, fallback string) string {
	if evidenceIsBlank(mention.SurfaceText) {
		return fallback
	}
	return mention.SurfaceText
}

func buildHoistMutation(
	child SpaceState,
	ancestorPath string,
	ancestorLedger SpaceLedger,
	req HoistEntityReq,
	members []string,
	canonical, entityKind, surface string,
	mentions MentionResolution,
	principal protocol.CallerPrincipal,
) (WriteMutation, error) {
	obsID := hoistObservationID(req, child.SpacePath)
	obs := Observation{
		ID: obsID, SpacePath: ancestorPath, SourceID: "hoist:" + child.SpacePath,
		SourceKind: SourceDirectRecord, Excerpt: req.Summary, Author: principal,
	}
	mention := ScopedMention{
		ID: req.GlobalAnchorID, ObsID: obsID, EntityKind: entityKind,
		SurfaceText: surface, HoistedAnchor: req.GlobalAnchorID,
	}
	claims, err := buildHoistedClaims(child, req, members, canonical, obsID, mentions, principal)
	if err != nil {
		return WriteMutation{}, err
	}
	return WriteMutation{
		Observations: []Observation{obs},
		Mentions:     newHoistMentions(ancestorLedger, mention),
		Claims:       newHoistClaims(ancestorLedger, claims),
	}, nil
}

func newHoistMentions(ancestorLedger SpaceLedger, mention ScopedMention) []ScopedMention {
	if _, exists := ancestorLedger.Mentions[mention.ID]; exists {
		return nil
	}
	return []ScopedMention{mention}
}

func newHoistClaims(ancestorLedger SpaceLedger, claims []Claim) []Claim {
	out := make([]Claim, 0, len(claims))
	for _, claim := range claims {
		if _, exists := ancestorLedger.Claims[claim.ID]; exists {
			continue
		}
		out = append(out, claim)
	}
	return out
}

// HoistAppliedToState reports positive evidence that an ancestor already
// committed the deterministic hoist anchor for childPath.
func HoistAppliedToState(state SpaceState, req HoistEntityReq, childPath string) bool {
	if _, ok := state.Ledger.Observations[hoistObservationID(req, childPath)]; !ok {
		return false
	}
	_, anchorOccurred := state.Ledger.Mentions[req.GlobalAnchorID]
	return anchorOccurred
}

func hoistObservationID(req HoistEntityReq, childPath string) string {
	ids := slices.Clone(req.SelectedClaimIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	h := uint64(14695981039346656037)
	parts := append([]string{req.GlobalAnchorID, childPath, req.Summary}, ids...)
	for _, part := range parts {
		for i := 0; i < len(part); i++ {
			h ^= uint64(part[i])
			h *= 1099511628211
		}
		h ^= 0xff
		h *= 1099511628211
	}
	return fmt.Sprintf("hoist-obs:%s:%s:%016x", req.GlobalAnchorID, childPath, h)
}

func mergeChildBaseline(
	ancestorPath, childPath string,
	fresh, existing []BaselineFact,
) []BaselineFact {
	out := make([]BaselineFact, 0, len(fresh)+len(existing))
	index := make(map[string]int)
	for _, fact := range fresh {
		mergeBaselineFact(&out, index, fact)
	}
	for _, fact := range existing {
		if !baselineOriginPreserved(ancestorPath, childPath, fact.OriginSpace) {
			continue
		}
		mergeBaselineFact(&out, index, fact)
	}
	sortBaselineFacts(out)
	return out
}

func baselineOriginPreserved(ancestorPath, childPath, origin string) bool {
	if evidenceIsBlank(origin) || !IsStrictAncestor(ancestorPath, origin) {
		return false
	}
	return origin == childPath || IsStrictAncestor(origin, childPath)
}

func buildHoistedClaims(
	child SpaceState,
	req HoistEntityReq,
	members []string,
	canonical, obsID string,
	mentions MentionResolution,
	principal protocol.CallerPrincipal,
) ([]Claim, error) {
	memberSet := make(map[string]bool, len(members))
	for _, id := range members {
		memberSet[id] = true
	}
	claims := make([]Claim, 0, len(req.SelectedClaimIDs))
	seen := make(map[string]bool)
	for _, id := range req.SelectedClaimIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		claim, err := validateHoistClaim(child.Ledger, id)
		if err != nil {
			return nil, err
		}
		claims = append(claims, buildHoistedClaim(claim, req, memberSet, canonical, obsID, mentions, principal))
	}
	return claims, nil
}

func validateHoistClaim(ledger SpaceLedger, claimID string) (Claim, error) {
	claim, ok := ledger.Claims[claimID]
	if !ok || !IsClaimActive(ledger, claimID, 0) {
		return Claim{}, fmt.Errorf("%w: selected claim %q is not active", ErrInvalidClaim, claimID)
	}
	if len(ResolveIndependentRoots(ledger, claim.ObsID, 0)) == 0 {
		return Claim{}, fmt.Errorf("%w: selected claim %q lacks independent root", ErrInvalidClaim, claimID)
	}
	return claim, nil
}

func buildHoistedClaim(
	claim Claim,
	req HoistEntityReq,
	memberSet map[string]bool,
	canonical, obsID string,
	mentions MentionResolution,
	principal protocol.CallerPrincipal,
) Claim {
	args := make([]string, len(claim.ArgMentionIDs))
	for i, raw := range claim.ArgMentionIDs {
		args[i] = hoistClaimArg(claim, i, raw, req, memberSet, canonical, mentions)
	}
	return Claim{
		ID: "hoist-claim:" + req.GlobalAnchorID + ":" + claim.ID, ObsID: obsID,
		Predicate: claim.Predicate, ArgMentionIDs: args,
		ScalarArgIndexes: slices.Clone(claim.ScalarArgIndexes),
		Polarity:         claim.Polarity, Author: principal,
	}
}

func hoistClaimArg(
	claim Claim,
	index int,
	raw string,
	req HoistEntityReq,
	memberSet map[string]bool,
	canonical string,
	mentions MentionResolution,
) string {
	if claimArgIsScalar(claim, index) {
		return raw
	}
	if memberSet[raw] || raw == canonical || raw == req.CanonicalEntityID {
		return req.GlobalAnchorID
	}
	if mapped, ok := mentions.CanonicalByMention[raw]; ok && mapped != "" {
		return mapped
	}
	return raw
}

func applyHoistAnchorToChild(child *SpaceState, members []string, anchor string) {
	for _, id := range members {
		mention, ok := child.Ledger.Mentions[id]
		if !ok {
			continue
		}
		mention.HoistedAnchor = anchor
		child.Ledger.Mentions[id] = mention
	}
}

func collectHoistedAnchors(ledger SpaceLedger) map[string]bool {
	anchors := make(map[string]bool)
	for _, mention := range ledger.Mentions {
		if !evidenceIsBlank(mention.HoistedAnchor) {
			anchors[mention.HoistedAnchor] = true
		}
	}
	return anchors
}

func baselineFactExportable(
	onto EffectiveOntology,
	fact GroundedFact,
	anchors map[string]bool,
) bool {
	if term, ok := findOntologyTerm(onto, fact.Predicate); ok && term.PublicBaseline {
		return true
	}
	for _, arg := range fact.Args {
		if anchors[arg] {
			return true
		}
	}
	return false
}

func mergeBaselineFact(out *[]BaselineFact, index map[string]int, fact BaselineFact) {
	key := CanonicalFactKey(fact.Predicate, fact.Args)
	if idx, ok := index[key]; ok {
		roots := slices.Concat((*out)[idx].RootObsIDs, fact.RootObsIDs)
		slices.Sort(roots)
		(*out)[idx].RootObsIDs = slices.Compact(roots)
		if len((*out)[idx].EntityRoleIndexes) == 0 && len(fact.EntityRoleIndexes) > 0 {
			(*out)[idx].EntityRoleIndexes = slices.Clone(fact.EntityRoleIndexes)
			(*out)[idx].EntityRoleKinds = slices.Clone(fact.EntityRoleKinds)
		}
		return
	}
	index[key] = len(*out)
	cloned := fact
	cloned.Args = slices.Clone(fact.Args)
	cloned.RootObsIDs = slices.Clone(fact.RootObsIDs)
	cloned.EntityRoleIndexes = slices.Clone(fact.EntityRoleIndexes)
	cloned.EntityRoleKinds = slices.Clone(fact.EntityRoleKinds)
	*out = append(*out, cloned)
}

func sortBaselineFacts(facts []BaselineFact) {
	slices.SortFunc(facts, func(a, b BaselineFact) int {
		if a.Predicate != b.Predicate {
			if a.Predicate < b.Predicate {
				return -1
			}
			return 1
		}
		if c := mentionCompareStringSlices(a.Args, b.Args); c != 0 {
			return c
		}
		if a.OriginSpace < b.OriginSpace {
			return -1
		}
		if a.OriginSpace > b.OriginSpace {
			return 1
		}
		return 0
	})
}
